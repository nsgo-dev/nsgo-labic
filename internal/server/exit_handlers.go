package server

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// exitTime covers the questions to Stripe before a deletion.
const exitTime = 20 * time.Second

type accountView struct {
	Accepted []store.TermsAcceptance
	// Needs are the teams that the person has to hand over or delete first.
	Needs []cloudapi.WorkspaceRef
	// FreeAgain is when the person can have free builds again after coming back.
	FreeAgain time.Time
	Balance   int64
	// Email is nil when the deployment sends no mail.
	Email *store.UserEmail
	// CodeWait is the seconds until the person can have another code.
	CodeWait int
	Form     formState
}

type workspaceExitView struct {
	Current cloudapi.Workspace
	Form    formState
}

func (s *Server) handleAccountPage(w http.ResponseWriter, r *http.Request) {
	if user, ok := s.signedInUser(w, r); ok {
		s.renderAccount(w, r, user, formState{})
	}
}

func (s *Server) renderAccount(w http.ResponseWriter, r *http.Request, user store.User, form formState) {
	ctx, view := r.Context(), &accountView{FreeAgain: buildPeriodStart(s.now()).AddDate(0, 1, 0), Form: form}
	fail := func(err error) { s.buildFailure(w, r, "Could not load your account.", err) }
	var err error
	if view.Accepted, err = s.store.TermsAcceptances(ctx, user.ID); err != nil {
		fail(err)
		return
	}
	memberships, err := s.store.WorkspacesByUser(ctx, user.ID)
	if err != nil {
		fail(err)
		return
	}
	for _, membership := range memberships {
		if membership.Personal() {
			usage, err := s.store.BuildUsage(ctx, membership.ID, buildPeriodStart(s.now()))
			if err != nil {
				fail(err)
				return
			}
			view.Balance = usage.Balance
			continue
		}
		if membership.Role != store.RoleOwner {
			continue
		}
		members, err := s.store.WorkspaceMembers(ctx, membership.ID)
		if err != nil {
			fail(err)
			return
		}
		owners := 0
		for _, member := range members {
			if member.Role == store.RoleOwner {
				owners++
			}
		}
		if owners == 1 {
			view.Needs = append(view.Needs, workspaceRef(membership))
		}
	}
	if s.mailer != nil {
		email, err := s.store.UserEmail(ctx, user.ID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			fail(err)
			return
		}
		view.Email, view.CodeWait = &email, s.codeWaits.seconds(user.ID, s.now())
	}
	s.render(w, r, "account", pageData{Status: form.status(), User: &user, ActiveNav: "account", CSRF: s.ensureCSRF(w, r), AccountPage: view})
}

func (s *Server) handleDeleteAccount(w http.ResponseWriter, r *http.Request) {
	user, ok := s.signedInUser(w, r)
	if !ok {
		return
	}
	ctx, cancel := contextWithTimeout(r, exitTime)
	defer cancel()
	if err := s.deleteAccount(ctx, user, strings.TrimSpace(r.PostFormValue("login"))); err != nil {
		if form, refused := s.refusedForm(r, "delete", "delete", store.RoleOwner, err); refused {
			s.renderAccount(w, r, user, form)
			return
		}
		s.buildFailure(w, r, "Could not delete the account. Nothing was deleted. Try again.", err)
		return
	}
	for _, name := range []string{sessionCookie, workspaceCookie, csrfCookie} {
		s.clearCookie(w, name)
	}
	s.render(w, r, "farewell", pageData{Status: http.StatusOK})
}

func (s *Server) handleDeleteWorkspacePage(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.leavingUser(w, r, store.RoleOwner)
	if !ok {
		return
	}
	if workspace.Personal() {
		http.Redirect(w, r, "/account", http.StatusSeeOther)
		return
	}
	s.renderDeleteWorkspace(w, r, user, workspace, formState{})
}

func (s *Server) renderDeleteWorkspace(w http.ResponseWriter, r *http.Request, user store.User, workspace store.Membership, form formState) {
	current, err := s.workspaceDetail(r.Context(), workspace)
	if err != nil {
		s.buildFailure(w, r, "Could not load the workspace.", err)
		return
	}
	s.render(w, r, "workspace-delete", pageData{
		Status: form.status(), User: &user, ActiveNav: "workspace", CSRF: s.ensureCSRF(w, r), WorkspaceExit: &workspaceExitView{Current: current, Form: form},
	})
}

func (s *Server) handleDeleteWorkspace(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.leavingUser(w, r, store.RoleOwner)
	if !ok {
		return
	}
	ctx, cancel := contextWithTimeout(r, exitTime)
	defer cancel()
	if err := s.deleteWorkspace(ctx, user, workspace, strings.TrimSpace(r.PostFormValue("name"))); err != nil {
		if form, refused := s.refusedForm(r, "delete", "delete", workspace.Role, err); refused {
			s.renderDeleteWorkspace(w, r, user, workspace, form)
			return
		}
		s.buildFailure(w, r, "Could not delete the workspace. Nothing was deleted. Try again.", err)
		return
	}
	s.clearCookie(w, workspaceCookie)
	http.Redirect(w, r, "/workspace", http.StatusSeeOther)
}

func (s *Server) handleConvertWorkspace(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleOwner)
	if !ok {
		return
	}
	team, err := s.convertWorkspace(r.Context(), user, workspace, strings.TrimSpace(r.PostFormValue("name")))
	if err != nil {
		s.refuseOnWorkspace(w, r, user, workspace, "team", "team", "Could not convert the workspace.", err)
		return
	}
	s.selectWorkspace(w, team.ID)
	http.Redirect(w, r, "/workspace#members", http.StatusSeeOther)
}
