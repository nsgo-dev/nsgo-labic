package server

import (
	"encoding/csv"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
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
	Current      store.Membership
	Workspaces   []store.Membership
	Plan         plans.Plan
	Members      []store.Member
	Invitations  []store.Invitation
	Invited      []store.Invitation
	Repositories []store.WorkspaceRepository
	Events       []store.WorkspaceEvent
	OlderEvents  int64
	Roles        []store.Role
	Hosts        []hostView
	// NewHostToken is shown once, right after a host was added.
	NewHostToken string
	BaseURL      string
	CanManage    bool
	IsOwner      bool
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
	if !ok {
		return user, store.Membership{}, false
	}
	workspace, err := s.currentWorkspace(r, user.ID)
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, http.StatusNotFound, "That workspace does not exist.")
		return user, workspace, false
	}
	if err != nil {
		s.buildFailure(w, r, "Could not load the workspace.", err)
		return user, workspace, false
	}
	if !workspace.Role.AtLeast(min) {
		s.fail(w, r, http.StatusForbidden, "Your role in this workspace does not allow that.")
		return user, workspace, false
	}
	return user, workspace, true
}

// teamUser is workspaceUser for actions that personal workspaces do not have.
func (s *Server) teamUser(w http.ResponseWriter, r *http.Request, min store.Role) (store.User, store.Membership, bool) {
	user, workspace, ok := s.workspaceUser(w, r, min)
	if ok && workspace.Personal() {
		s.fail(w, r, http.StatusConflict, "A personal workspace has no other members. Create a team workspace instead.")
		return user, workspace, false
	}
	return user, workspace, ok
}

func (s *Server) selectWorkspace(w http.ResponseWriter, id int64) {
	s.setCookie(w, workspaceCookie, strconv.FormatInt(id, 10), int((365 * 24 * time.Hour).Seconds()), true)
}

func (s *Server) handleWorkspacePage(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	s.renderWorkspace(w, r, user, workspace, "")
}

func (s *Server) renderWorkspace(w http.ResponseWriter, r *http.Request, user store.User, workspace store.Membership, hostToken string) {
	ctx, now := r.Context(), s.now()
	view := &workspaceView{
		NewHostToken: hostToken, BaseURL: s.cfg.BaseURL,
		Current: workspace, Plan: plans.ForWorkspace(workspace.Workspace),
		CanManage: workspace.Role.AtLeast(store.RoleAdmin), IsOwner: workspace.Role == store.RoleOwner,
		Roles: grantableRoles(workspace.Role),
	}
	var err error
	load := func(step func() error) {
		if err == nil {
			err = step()
		}
	}
	load(func() (e error) { view.Workspaces, e = s.store.WorkspacesByUser(ctx, user.ID); return })
	load(func() (e error) { view.Invited, e = s.store.InvitationsFor(ctx, user.GitHubID, now); return })
	load(func() (e error) { view.Members, e = s.store.WorkspaceMembers(ctx, workspace.ID); return })
	load(func() (e error) { view.Repositories, e = s.store.WorkspaceRepositories(ctx, workspace.ID); return })
	load(func() (e error) { view.Hosts, e = s.workspaceHosts(ctx, workspace.ID); return })
	if view.CanManage {
		before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
		load(func() (e error) { view.Invitations, e = s.store.WorkspaceInvitations(ctx, workspace.ID, now); return })
		load(func() (e error) {
			view.Events, e = s.store.WorkspaceEvents(ctx, workspace.ID, max(before, 0), auditPageSize)
			return
		})
	}
	if err != nil {
		s.buildFailure(w, r, "Could not load the workspace.", err)
		return
	}
	if n := len(view.Events); n == auditPageSize {
		view.OlderEvents = view.Events[n-1].ID
	}
	s.render(w, "workspace", pageData{
		Status: http.StatusOK, User: &user, ActiveNav: "workspace", CSRF: s.ensureCSRF(w, r), WorkspacePage: view,
	})
}

// grantableRoles lists what a member may give to others: only owners make
// owners.
func grantableRoles(role store.Role) []store.Role {
	switch role {
	case store.RoleOwner:
		return store.Roles
	case store.RoleAdmin:
		return store.Roles[1:]
	}
	return nil
}

func (s *Server) handleCreateWorkspace(w http.ResponseWriter, r *http.Request) {
	user, ok := s.buildUser(w, r)
	if !ok {
		return
	}
	name := strings.TrimSpace(r.PostFormValue("name"))
	if !workspaceNamePattern.MatchString(name) {
		s.fail(w, r, http.StatusBadRequest, "A name has up to 60 letters, digits, spaces, dots, dashes and underscores.")
		return
	}
	mine, err := s.store.WorkspacesByUser(r.Context(), user.ID)
	if err != nil {
		s.buildFailure(w, r, "Could not load your workspaces.", err)
		return
	}
	owned := 0
	for _, membership := range mine {
		if membership.Role == store.RoleOwner && !membership.Personal() {
			owned++
		}
	}
	if owned >= maxOwnedWorkspaces {
		s.fail(w, r, http.StatusConflict, "You own the most workspaces allowed.")
		return
	}
	workspace, err := s.store.CreateWorkspace(r.Context(), user.ID, name, s.now())
	if err != nil {
		s.buildFailure(w, r, "Could not create the workspace.", err)
		return
	}
	s.auditWorkspace(r.Context(), workspace.ID, user.Login, "workspace_created", name)
	s.selectWorkspace(w, workspace.ID)
	http.Redirect(w, r, "/workspace", http.StatusSeeOther)
}

func (s *Server) handleSwitchWorkspace(w http.ResponseWriter, r *http.Request) {
	_, workspace, ok := s.workspaceUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	s.selectWorkspace(w, workspace.ID)
	http.Redirect(w, r, "/builds", http.StatusSeeOther)
}

func (s *Server) handleRenameWorkspace(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.teamUser(w, r, store.RoleOwner)
	if !ok {
		return
	}
	name := strings.TrimSpace(r.PostFormValue("name"))
	if !workspaceNamePattern.MatchString(name) {
		s.fail(w, r, http.StatusBadRequest, "A name has up to 60 letters, digits, spaces, dots, dashes and underscores.")
		return
	}
	if err := s.store.RenameWorkspace(r.Context(), workspace.ID, name); err != nil {
		s.buildFailure(w, r, "Could not rename the workspace.", err)
		return
	}
	s.auditWorkspace(r.Context(), workspace.ID, user.Login, "workspace_renamed", name)
	http.Redirect(w, r, "/workspace", http.StatusSeeOther)
}

// pathMember returns the member in the URL. Only owners may change owners.
func (s *Server) pathMember(w http.ResponseWriter, r *http.Request, workspace store.Membership) (store.Member, bool) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	members, err := s.store.WorkspaceMembers(r.Context(), workspace.ID)
	if err != nil {
		s.buildFailure(w, r, "Could not load the members.", err)
		return store.Member{}, false
	}
	at := slices.IndexFunc(members, func(m store.Member) bool { return m.UserID == id })
	if at < 0 {
		s.fail(w, r, http.StatusNotFound, "That member does not exist.")
		return store.Member{}, false
	}
	if members[at].Role == store.RoleOwner && workspace.Role != store.RoleOwner {
		s.fail(w, r, http.StatusForbidden, "Only an owner can change an owner.")
		return store.Member{}, false
	}
	return members[at], true
}

func (s *Server) handleMemberRole(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.teamUser(w, r, store.RoleAdmin)
	if !ok {
		return
	}
	member, ok := s.pathMember(w, r, workspace)
	if !ok {
		return
	}
	role := store.Role(r.PostFormValue("role"))
	if !slices.Contains(grantableRoles(workspace.Role), role) {
		s.fail(w, r, http.StatusForbidden, "You cannot give that role.")
		return
	}
	err := s.store.SetMemberRole(r.Context(), workspace.ID, member.UserID, role)
	s.finishMemberChange(w, r, err, func() {
		s.auditWorkspace(r.Context(), workspace.ID, user.Login, "member_role_changed", member.Login+" "+string(role))
	})
}

// handleRemoveMember also lets a member leave.
func (s *Server) handleRemoveMember(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.teamUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	member, ok := s.pathMember(w, r, workspace)
	if !ok {
		return
	}
	if member.UserID != user.ID && !workspace.Role.AtLeast(store.RoleAdmin) {
		s.fail(w, r, http.StatusForbidden, "Your role in this workspace does not allow that.")
		return
	}
	err := s.store.RemoveMember(r.Context(), workspace.ID, member.UserID)
	s.finishMemberChange(w, r, err, func() {
		s.auditWorkspace(r.Context(), workspace.ID, user.Login, "member_removed", member.Login)
	})
}

func (s *Server) finishMemberChange(w http.ResponseWriter, r *http.Request, err error, done func()) {
	switch {
	case errors.Is(err, store.ErrLastOwner):
		s.fail(w, r, http.StatusConflict, "A workspace needs an owner. Make someone else an owner first.")
	case errors.Is(err, store.ErrNotFound):
		s.fail(w, r, http.StatusNotFound, "That member does not exist.")
	case err != nil:
		s.buildFailure(w, r, "Could not change the member.", err)
	default:
		done()
		http.Redirect(w, r, "/workspace#members", http.StatusSeeOther)
	}
}

func (s *Server) handleInvite(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.teamUser(w, r, store.RoleAdmin)
	if !ok {
		return
	}
	login, role := strings.TrimPrefix(strings.TrimSpace(r.PostFormValue("login")), "@"), store.Role(r.PostFormValue("role"))
	if !githubLoginPattern.MatchString(login) {
		s.fail(w, r, http.StatusBadRequest, "Enter a GitHub user name.")
		return
	}
	if !slices.Contains(grantableRoles(workspace.Role), role) {
		s.fail(w, r, http.StatusForbidden, "You cannot give that role.")
		return
	}
	ctx, cancel := contextWithTimeout(r, 20*time.Second)
	defer cancel()
	members, err := s.store.WorkspaceMembers(ctx, workspace.ID)
	if err != nil {
		s.buildFailure(w, r, "Could not load the members.", err)
		return
	}
	open, err := s.store.WorkspaceInvitations(ctx, workspace.ID, s.now())
	if err != nil {
		s.buildFailure(w, r, "Could not load the invitations.", err)
		return
	}
	limit := plans.ForWorkspace(workspace.Workspace).Members
	if limit >= 0 && len(members) >= limit {
		s.fail(w, r, http.StatusPaymentRequired, "The workspace has as many members as its plan allows.")
		return
	}
	if len(open) >= maxInvitations {
		s.fail(w, r, http.StatusConflict, "Too many open invitations.")
		return
	}
	token, err := s.userGitHubToken(ctx, user.ID)
	if err != nil {
		s.buildFailure(w, r, "Could not read your GitHub authorization.", err)
		return
	}
	invited, err := s.github.LookupUser(ctx, token, login)
	if errors.Is(err, githubclient.ErrUserNotFound) {
		s.fail(w, r, http.StatusBadRequest, "GitHub has no account with that name.")
		return
	}
	if err != nil {
		slog.Warn("look up invited user failed", "error", err)
		s.fail(w, r, http.StatusBadGateway, "GitHub did not answer. Sign out, sign in and try again.")
		return
	}
	if slices.ContainsFunc(members, func(m store.Member) bool { return strings.EqualFold(m.Login, invited.Login) }) {
		s.fail(w, r, http.StatusConflict, "That person is already a member.")
		return
	}
	if err := s.store.Invite(ctx, store.Invitation{
		WorkspaceID: workspace.ID, GitHubID: invited.ID, Login: invited.Login, Role: role,
		InvitedBy: user.Login, ExpiresAt: s.now().Add(invitationTTL),
	}); err != nil {
		s.buildFailure(w, r, "Could not save the invitation.", err)
		return
	}
	s.auditWorkspace(ctx, workspace.ID, user.Login, "member_invited", invited.Login+" "+string(role))
	http.Redirect(w, r, "/workspace#members", http.StatusSeeOther)
}

func (s *Server) handleDeleteInvitation(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.teamUser(w, r, store.RoleAdmin)
	if !ok {
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := s.store.DeleteInvitation(r.Context(), workspace.ID, id); err != nil {
		s.failInvitation(w, r, err)
		return
	}
	s.auditWorkspace(r.Context(), workspace.ID, user.Login, "invitation_deleted", strconv.FormatInt(id, 10))
	http.Redirect(w, r, "/workspace#members", http.StatusSeeOther)
}

func (s *Server) failInvitation(w http.ResponseWriter, r *http.Request, err error) {
	var quota *store.QuotaError
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.fail(w, r, http.StatusNotFound, "That invitation does not exist or has expired.")
	case errors.As(err, &quota):
		s.fail(w, r, http.StatusPaymentRequired, quota.Reason)
	default:
		s.buildFailure(w, r, "Could not change the invitation.", err)
	}
}

func (s *Server) handleAcceptInvitation(w http.ResponseWriter, r *http.Request) {
	user, ok := s.buildUser(w, r)
	if !ok {
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	invitations, err := s.store.InvitationsFor(r.Context(), user.GitHubID, s.now())
	if err != nil {
		s.failInvitation(w, r, err)
		return
	}
	at := slices.IndexFunc(invitations, func(i store.Invitation) bool { return i.ID == id })
	if at < 0 {
		s.failInvitation(w, r, store.ErrNotFound)
		return
	}
	plan, err := s.workspacePlan(r.Context(), invitations[at].WorkspaceID)
	if err != nil {
		s.failInvitation(w, r, err)
		return
	}
	membership, err := s.store.AcceptInvitation(r.Context(), id, user, plan.Members, s.now())
	if err != nil {
		s.failInvitation(w, r, err)
		return
	}
	s.auditWorkspace(r.Context(), membership.ID, user.Login, "member_joined", string(membership.Role))
	s.selectWorkspace(w, membership.ID)
	http.Redirect(w, r, "/builds", http.StatusSeeOther)
}

func (s *Server) handleDeclineInvitation(w http.ResponseWriter, r *http.Request) {
	user, ok := s.buildUser(w, r)
	if !ok {
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := s.store.DeclineInvitation(r.Context(), id, user.GitHubID); err != nil {
		s.failInvitation(w, r, err)
		return
	}
	http.Redirect(w, r, "/workspace", http.StatusSeeOther)
}

func (s *Server) handleDeleteWorkspaceRepository(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleAdmin)
	if !ok {
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	err := s.store.DeleteWorkspaceRepository(r.Context(), workspace.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, http.StatusNotFound, "That repository is not in this workspace.")
		return
	}
	if err != nil {
		s.buildFailure(w, r, "Could not remove the repository.", err)
		return
	}
	s.auditWorkspace(r.Context(), workspace.ID, user.Login, "repository_removed", strconv.FormatInt(id, 10))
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
