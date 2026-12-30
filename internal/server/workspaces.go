package server

import (
	"encoding/csv"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	invitationTTL      = 7 * 24 * time.Hour
	maxOwnedWorkspaces = 10
	maxInvitations     = 50
	auditPageSize      = 50
	auditExportRows    = 50000
)

var (
	workspaceNamePattern = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N} ._-]{0,59}$`)
	githubLoginPattern   = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)
)

type workspaceView struct {
	Current      cloudapi.Workspace
	Workspaces   []cloudapi.WorkspaceRef
	Plan         plans.Plan
	Members      []cloudapi.Member
	Invitations  []cloudapi.Invitation
	Invited      []cloudapi.Invitation
	Repositories []workspaceRepository
	Events       cloudapi.Page[cloudapi.Event]
	Roles        []store.Role
	Hosts        []cloudapi.Host
	Sources      sourcesView
	// Email is nil when the deployment sends no mail.
	Email *store.UserEmail
	// NewHostToken is shown once, right after a host was added.
	NewHostToken string
	BaseURL      string
	// UserID is the signed-in member.
	UserID    string
	CanManage bool
	IsOwner   bool
	Form      formState
}

type workspaceRepository struct {
	cloudapi.Repository
	CommitStatuses bool
}

// currentWorkspace returns the workspace a request is about. A form names its
// workspace, so a page opened before switching cannot change another one.
// Other requests use the selected workspace, or the personal one.
func (s *Server) currentWorkspace(r *http.Request, userID int64) (store.Membership, error) {
	if r.Method == http.MethodPost {
		if value := r.PostFormValue("workspace"); value != "" {
			id, _ := strconv.ParseInt(value, 10, 64)
			return s.store.WorkspaceMember(r.Context(), id, userID)
		}
	}
	if cookie, err := r.Cookie(workspaceCookie); err == nil {
		id, _ := strconv.ParseInt(cookie.Value, 10, 64)
		membership, err := s.store.WorkspaceMember(r.Context(), id, userID)
		if !errors.Is(err, store.ErrNotFound) {
			return membership, err
		}
	}
	personal, err := s.store.PersonalWorkspace(r.Context(), userID)
	if err != nil {
		return store.Membership{}, err
	}
	return s.store.WorkspaceMember(r.Context(), personal.ID, userID)
}

// workspaceUser authenticates a request and checks the role in its workspace.
func (s *Server) workspaceUser(w http.ResponseWriter, r *http.Request, min store.Role) (store.User, store.Membership, bool) {
	user, ok := s.buildUser(w, r)
	return s.memberOf(w, r, user, ok, min)
}

// leavingUser is workspaceUser for everything that a person needs to end a subscription, hand a team over, take the data along or delete a workspace. Those who do not accept new terms can do that too.
func (s *Server) leavingUser(w http.ResponseWriter, r *http.Request, min store.Role) (store.User, store.Membership, bool) {
	user, ok := s.signedInUser(w, r)
	return s.memberOf(w, r, user, ok, min)
}

func (s *Server) memberOf(w http.ResponseWriter, r *http.Request, user store.User, ok bool, min store.Role) (store.User, store.Membership, bool) {
	if !ok {
		return user, store.Membership{}, false
	}
	workspace, err := s.currentWorkspace(r, user.ID)
	if errors.Is(err, store.ErrNotFound) {
		err = refuse(cloudapi.CodeNotFound, "That workspace does not exist.")
	}
	if err == nil {
		err = requireRole(workspace.Role, min)
	}
	if err != nil {
		s.buildFailure(w, r, "Could not load the workspace.", err)
		return user, workspace, false
	}
	return user, workspace, true
}

func (s *Server) selectWorkspace(w http.ResponseWriter, id string) {
	s.setCookie(w, workspaceCookie, id, int((365 * 24 * time.Hour).Seconds()), true)
}

func (s *Server) handleWorkspacePage(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.leavingUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	s.renderWorkspace(w, r, user, workspace, formState{}, "")
}

// refuseOnWorkspace shows a refused form of the workspace page again.
func (s *Server) refuseOnWorkspace(w http.ResponseWriter, r *http.Request, user store.User, workspace store.Membership, section, id, message string, err error) {
	if form, ok := s.refusedForm(r, section, id, workspace.Role, err); ok {
		s.renderWorkspace(w, r, user, workspace, form, "")
		return
	}
	s.buildFailure(w, r, message, err)
}

func (s *Server) renderWorkspace(w http.ResponseWriter, r *http.Request, user store.User, workspace store.Membership, form formState, hostToken string) {
	ctx := r.Context()
	view := &workspaceView{
		NewHostToken: hostToken, BaseURL: s.cfg.BaseURL, UserID: apiID(user.ID), Form: form, Plan: plans.ForWorkspace(workspace.Workspace),
		CanManage: workspace.Role.AtLeast(store.RoleAdmin), IsOwner: workspace.Role == store.RoleOwner,
		Roles: grantableRoles(workspace.Role),
	}
	var err error
	load := func(step func() error) {
		if err == nil {
			err = step()
		}
	}
	load(func() (e error) { view.Current, e = s.workspaceDetail(ctx, workspace); return })
	load(func() (e error) { view.Workspaces, e = s.workspaceRefs(ctx, user); return })
	load(func() (e error) { view.Invited, e = s.receivedInvitations(ctx, user); return })
	load(func() (e error) { view.Members, e = s.workspaceMembers(ctx, workspace); return })
	load(func() error {
		joined, e := s.store.WorkspaceRepositories(ctx, workspace.ID)
		view.Repositories = apiAll(joined, func(r store.WorkspaceRepository) workspaceRepository {
			return workspaceRepository{apiRepository(r), r.CommitStatuses}
		})
		return e
	})
	if s.mailer != nil {
		load(func() error {
			email, e := s.store.UserEmail(ctx, user.ID)
			view.Email = &email
			if errors.Is(e, store.ErrNotFound) {
				return nil
			}
			return e
		})
	}
	load(func() (e error) { view.Hosts, e = s.workspaceHosts(ctx, workspace); return })
	if view.CanManage {
		load(func() (e error) { view.Invitations, e = s.sentInvitations(ctx, workspace); return })
		load(func() (e error) { view.Sources, e = s.sourcesOf(ctx, user, workspace); return })
		load(func() (e error) {
			view.Events, e = s.workspaceEvents(ctx, workspace, r.URL.Query().Get("before"))
			return
		})
	}
	if err != nil {
		s.buildFailure(w, r, "Could not load the workspace.", err)
		return
	}
	s.allowGitHubRedirect(w)
	s.render(w, "workspace", pageData{
		Status: form.status(), User: &user, ActiveNav: "workspace", CSRF: s.ensureCSRF(w, r), WorkspacePage: view,
	})
}

func (s *Server) handleCreateWorkspace(w http.ResponseWriter, r *http.Request) {
	user, selected, ok := s.workspaceUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	created, err := s.createWorkspace(r.Context(), user, strings.TrimSpace(r.PostFormValue("name")))
	if err != nil {
		s.refuseOnWorkspace(w, r, user, selected, "workspaces", "workspace", "Could not create the workspace.", err)
		return
	}
	s.selectWorkspace(w, created.ID)
	http.Redirect(w, r, "/workspace", http.StatusSeeOther)
}

func (s *Server) handleSwitchWorkspace(w http.ResponseWriter, r *http.Request) {
	_, workspace, ok := s.leavingUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	s.selectWorkspace(w, apiID(workspace.ID))
	page := "/builds"
	if r.PostFormValue("next") == "workspace" {
		page = "/workspace"
	}
	http.Redirect(w, r, page, http.StatusSeeOther)
}

func (s *Server) handleRenameWorkspace(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	if err := s.renameWorkspace(r.Context(), user, workspace, strings.TrimSpace(r.PostFormValue("name"))); err != nil {
		s.refuseOnWorkspace(w, r, user, workspace, "name", "name", "Could not rename the workspace.", err)
		return
	}
	http.Redirect(w, r, "/workspace", http.StatusSeeOther)
}

func (s *Server) handleMemberRole(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.leavingUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	if _, err := s.setMemberRole(r.Context(), user, workspace, r.PathValue("id"), cloudapi.Role(r.PostFormValue("role"))); err != nil {
		s.refuseOnWorkspace(w, r, user, workspace, "members", "role", "Could not change the member.", err)
		return
	}
	http.Redirect(w, r, "/workspace#members", http.StatusSeeOther)
}

func (s *Server) handleRemoveMember(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.leavingUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	if err := s.removeMember(r.Context(), user, workspace, r.PathValue("id")); err != nil {
		s.refuseOnWorkspace(w, r, user, workspace, "members", "remove", "Could not change the member.", err)
		return
	}
	http.Redirect(w, r, "/workspace#members", http.StatusSeeOther)
}

func (s *Server) handleInvite(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	ctx, cancel := contextWithTimeout(r, 20*time.Second)
	defer cancel()
	invite := cloudapi.Invite{Login: strings.TrimPrefix(strings.TrimSpace(r.PostFormValue("login")), "@"), Role: cloudapi.Role(r.PostFormValue("role"))}
	if _, err := s.invite(ctx, user, workspace, invite); err != nil {
		s.refuseOnWorkspace(w, r, user, workspace, "members", "invite", "Could not save the invitation.", err)
		return
	}
	http.Redirect(w, r, "/workspace#members", http.StatusSeeOther)
}

func (s *Server) handleDeleteInvitation(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	if err := s.withdrawInvitation(r.Context(), user, workspace, r.PathValue("id")); err != nil {
		s.refuseOnWorkspace(w, r, user, workspace, "members", "withdraw", "Could not change the invitation.", err)
		return
	}
	http.Redirect(w, r, "/workspace#members", http.StatusSeeOther)
}

func (s *Server) handleAcceptInvitation(w http.ResponseWriter, r *http.Request) {
	user, ok := s.buildUser(w, r)
	if !ok {
		return
	}
	joined, err := s.acceptInvitation(r.Context(), user, r.PathValue("id"))
	if err != nil {
		s.buildFailure(w, r, "Could not change the invitation.", err)
		return
	}
	s.selectWorkspace(w, joined.ID)
	http.Redirect(w, r, "/builds", http.StatusSeeOther)
}

func (s *Server) handleDeclineInvitation(w http.ResponseWriter, r *http.Request) {
	user, ok := s.buildUser(w, r)
	if !ok {
		return
	}
	if err := s.declineInvitation(r.Context(), user, r.PathValue("id")); err != nil {
		s.buildFailure(w, r, "Could not change the invitation.", err)
		return
	}
	http.Redirect(w, r, "/workspace", http.StatusSeeOther)
}

func (s *Server) handleDeleteWorkspaceRepository(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	if err := s.removeRepository(r.Context(), user, workspace, r.PathValue("id")); err != nil {
		s.refuseOnWorkspace(w, r, user, workspace, "repositories", "remove", "Could not remove the repository.", err)
		return
	}
	http.Redirect(w, r, "/workspace#repositories", http.StatusSeeOther)
}

// csvCell stops spreadsheets from reading a value as a formula.
func csvCell(value string) string {
	if value != "" && strings.ContainsRune("=+-@\t\r", rune(value[0])) {
		return "'" + value
	}
	return value
}

func (s *Server) handleWorkspaceAuditCSV(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleAdmin)
	if !ok {
		return
	}
	events := []store.WorkspaceEvent{}
	before := int64(0)
	for len(events) < auditExportRows {
		page, err := s.store.WorkspaceEvents(r.Context(), workspace.ID, before, 1000)
		if err != nil {
			s.buildFailure(w, r, "Could not load the audit log.", err)
			return
		}
		events = append(events, page...)
		if len(page) < 1000 {
			break
		}
		before = page[len(page)-1].ID
	}
	s.auditWorkspace(r.Context(), workspace.ID, user.Login, "audit_exported", "")
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="audit.csv"`)
	w.Header().Set("Cache-Control", "private, no-store")
	out := csv.NewWriter(w)
	out.Write([]string{"id", "time", "actor", "action", "subject"})
	for _, e := range events {
		out.Write([]string{strconv.FormatInt(e.ID, 10), e.CreatedAt.UTC().Format(time.RFC3339), csvCell(e.Actor), csvCell(e.Action), csvCell(e.Subject)})
	}
	out.Flush()
}
