package server

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func workspaceRef(m store.Membership) cloudapi.WorkspaceRef {
	return cloudapi.WorkspaceRef{ID: apiID(m.ID), Name: m.Name, Personal: m.Personal(), Role: cloudapi.Role(m.Role)}
}

func apiInvitation(i store.Invitation) cloudapi.Invitation {
	return cloudapi.Invitation{
		ID: apiID(i.ID), Workspace: i.Workspace, Login: i.Login, Role: cloudapi.Role(i.Role), InvitedBy: i.InvitedBy, ExpiresAt: i.ExpiresAt.UTC(),
	}
}

func apiMember(m store.Member) cloudapi.Member {
	return cloudapi.Member{ID: apiID(m.UserID), Login: m.Login, Role: cloudapi.Role(m.Role)}
}

func apiEvent(e store.WorkspaceEvent) cloudapi.Event {
	return cloudapi.Event{ID: apiID(e.ID), Actor: e.Actor, Action: e.Action, Subject: e.Subject, CreatedAt: e.CreatedAt.UTC()}
}

// apiAll converts the rows of a list.
func apiAll[Row, T any](rows []Row, convert func(Row) T) []T {
	out := make([]T, 0, len(rows))
	for _, row := range rows {
		out = append(out, convert(row))
	}
	return out
}

// limitOf returns null for a limit that a plan does not apply.
func limitOf(limit int64) *int64 {
	if limit < 0 {
		return nil
	}
	return &limit
}

func (s *Server) workspaceRefs(ctx context.Context, user store.User) ([]cloudapi.WorkspaceRef, error) {
	memberships, err := s.store.WorkspacesByUser(ctx, user.ID)
	return apiAll(memberships, workspaceRef), err
}

// receivedInvitations are the open invitations of a person to join workspaces.
func (s *Server) receivedInvitations(ctx context.Context, user store.User) ([]cloudapi.Invitation, error) {
	invitations, err := s.store.InvitationsFor(ctx, user.GitHubID, s.now())
	return apiAll(invitations, apiInvitation), err
}

// workspaceDetail returns the workspace with its plan and what it used this month.
func (s *Server) workspaceDetail(ctx context.Context, workspace store.Membership) (cloudapi.Workspace, error) {
	period, plan := buildPeriodStart(s.now()), plans.ForWorkspace(workspace.Workspace)
	usage, err := s.store.BuildUsage(ctx, workspace.ID, period)
	manage := workspace.Role.AtLeast(store.RoleAdmin)
	return cloudapi.Workspace{
		WorkspaceRef: workspaceRef(workspace), Plan: cloudapi.Plan{ID: plan.ID, Name: plan.Name}, Suspended: workspace.Suspended,
		SigningPaused: workspace.SigningPaused,
		Usage: cloudapi.Usage{
			Builds: usage.Builds, IncludedBuilds: limitOf(plan.Builds), Credits: usage.Credits, IncludedCredits: limitOf(plan.Credits),
			Reserved: usage.Reserved, Balance: usage.Balance, ResetsAt: period.AddDate(0, 1, 0),
		},
		Rights: cloudapi.WorkspaceRights{Build: workspace.Role.AtLeast(store.RoleDeveloper), Approve: manage, Manage: manage},
	}, err
}

func checkWorkspaceName(name string) error {
	if !workspaceNamePattern.MatchString(name) {
		return refuseField(cloudapi.CodeInvalidField, "name", "A name has up to 60 letters, digits, spaces, dots, dashes and underscores.")
	}
	return nil
}

func (s *Server) mayOwnAnother(ctx context.Context, user store.User) error {
	mine, err := s.store.WorkspacesByUser(ctx, user.ID)
	if err != nil {
		return err
	}
	owned := 0
	for _, membership := range mine {
		if membership.Role == store.RoleOwner && !membership.Personal() {
			owned++
		}
	}
	if owned >= maxOwnedWorkspaces {
		return refuse(cloudapi.CodeLimitReached, "You own the most workspaces allowed.")
	}
	return nil
}

func (s *Server) createWorkspace(ctx context.Context, user store.User, name string) (cloudapi.WorkspaceRef, error) {
	if err := checkWorkspaceName(name); err != nil {
		return cloudapi.WorkspaceRef{}, err
	}
	if err := s.mayOwnAnother(ctx, user); err != nil {
		return cloudapi.WorkspaceRef{}, err
	}
	workspace, err := s.store.CreateWorkspace(ctx, user.ID, name, s.now())
	if err != nil {
		return cloudapi.WorkspaceRef{}, err
	}
	s.auditWorkspace(ctx, workspace.ID, user.Login, "workspace_created", name)
	return workspaceRef(store.Membership{Workspace: workspace, Role: store.RoleOwner}), nil
}

func (s *Server) renameWorkspace(ctx context.Context, user store.User, workspace store.Membership, name string) error {
	if err := requireTeam(workspace, store.RoleOwner); err != nil {
		return err
	}
	if err := checkWorkspaceName(name); err != nil {
		return err
	}
	if err := s.store.RenameWorkspace(ctx, workspace.ID, name); err != nil {
		return err
	}
	s.auditWorkspace(ctx, workspace.ID, user.Login, "workspace_renamed", name)
	return nil
}

func (s *Server) workspaceMembers(ctx context.Context, workspace store.Membership) ([]cloudapi.Member, error) {
	members, err := s.store.WorkspaceMembers(ctx, workspace.ID)
	return apiAll(members, apiMember), err
}

func noMember() error { return refuse(cloudapi.CodeNotFound, "That member does not exist.") }

// memberToChange returns a member. Only owners may change owners.
func (s *Server) memberToChange(ctx context.Context, workspace store.Membership, id string) (store.Member, error) {
	members, err := s.store.WorkspaceMembers(ctx, workspace.ID)
	if err != nil {
		return store.Member{}, err
	}
	at := slices.IndexFunc(members, func(m store.Member) bool { return m.UserID == idOf(id) })
	if at < 0 {
		return store.Member{}, noMember()
	}
	if members[at].Role == store.RoleOwner && workspace.Role != store.RoleOwner {
		return store.Member{}, refuse(cloudapi.CodeForbiddenRole, "Only an owner can change an owner.")
	}
	return members[at], nil
}

// memberChange gives the errors of the store their codes.
func memberChange(err error) error {
	switch {
	case errors.Is(err, store.ErrLastOwner):
		return refuse(cloudapi.CodeLastOwner, "A workspace needs an owner. Make someone else an owner first.")
	case errors.Is(err, store.ErrNotFound):
		return noMember()
	}
	return err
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

func requireGrant(workspace store.Membership, role cloudapi.Role) error {
	if !slices.Contains(grantableRoles(workspace.Role), store.Role(role)) {
		return refuse(cloudapi.CodeForbiddenRole, "You cannot give that role.")
	}
	return nil
}

func (s *Server) setMemberRole(ctx context.Context, user store.User, workspace store.Membership, id string, role cloudapi.Role) (cloudapi.Member, error) {
	if err := requireTeam(workspace, store.RoleAdmin); err != nil {
		return cloudapi.Member{}, err
	}
	member, err := s.memberToChange(ctx, workspace, id)
	if err != nil {
		return cloudapi.Member{}, err
	}
	if err := requireGrant(workspace, role); err != nil {
		return cloudapi.Member{}, err
	}
	member.Role = store.Role(role)
	if err := s.store.SetMemberRole(ctx, workspace.ID, member.UserID, member.Role); err != nil {
		return cloudapi.Member{}, memberChange(err)
	}
	s.auditWorkspace(ctx, workspace.ID, user.Login, "member_role_changed", member.Login+" "+string(role))
	return apiMember(member), nil
}

// removeMember also lets a member leave.
func (s *Server) removeMember(ctx context.Context, user store.User, workspace store.Membership, id string) error {
	min := store.RoleAdmin
	if idOf(id) == user.ID {
		min = store.RoleViewer
	}
	if err := requireTeam(workspace, min); err != nil {
		return err
	}
	member, err := s.memberToChange(ctx, workspace, id)
	if err != nil {
		return err
	}
	if err := s.store.RemoveMember(ctx, workspace.ID, member.UserID); err != nil {
		return memberChange(err)
	}
	s.auditWorkspace(ctx, workspace.ID, user.Login, "member_removed", member.Login)
	return nil
}

// invite asks a GitHub account to join.
func (s *Server) invite(ctx context.Context, user store.User, workspace store.Membership, in cloudapi.Invite) (cloudapi.Invitation, error) {
	refused := func(err error) (cloudapi.Invitation, error) { return cloudapi.Invitation{}, err }
	if err := requireTeam(workspace, store.RoleAdmin); err != nil {
		return refused(err)
	}
	if !githubLoginPattern.MatchString(in.Login) {
		return refused(refuseField(cloudapi.CodeInvalidField, "login", "Enter a GitHub user name."))
	}
	if err := requireGrant(workspace, in.Role); err != nil {
		return refused(err)
	}
	members, err := s.store.WorkspaceMembers(ctx, workspace.ID)
	if err != nil {
		return refused(err)
	}
	open, err := s.store.WorkspaceInvitations(ctx, workspace.ID, s.now())
	if err != nil {
		return refused(err)
	}
	limit := plans.ForWorkspace(workspace.Workspace).Members
	if limit >= 0 && len(members) >= limit {
		return refused(refuse(cloudapi.CodePlanRequired, "The workspace has as many members as its plan allows."))
	}
	if len(open) >= maxInvitations {
		return refused(refuse(cloudapi.CodeLimitReached, "Too many open invitations."))
	}
	token, err := s.userGitHubToken(ctx, user.ID)
	if err != nil {
		return refused(unconfirmed("Could not read your GitHub authorization. Try again.", err))
	}
	invited, err := s.github.LookupUser(ctx, token, in.Login)
	if errors.Is(err, githubclient.ErrUserNotFound) {
		return refused(refuseField(cloudapi.CodeInvalidField, "login", "GitHub has no account with that name."))
	}
	if err != nil {
		return refused(unconfirmed("GitHub did not answer. Try again.", err))
	}
	if slices.ContainsFunc(members, func(m store.Member) bool { return strings.EqualFold(m.Login, invited.Login) }) {
		return refused(refuse(cloudapi.CodeAlreadyExists, "That person is already a member."))
	}
	invitation, err := s.store.Invite(ctx, store.Invitation{
		WorkspaceID: workspace.ID, Workspace: workspace.Name, GitHubID: invited.ID, Login: invited.Login, Role: store.Role(in.Role),
		InvitedBy: user.Login, ExpiresAt: s.now().Add(invitationTTL),
	})
	if err != nil {
		return refused(err)
	}
	s.auditWorkspace(ctx, workspace.ID, user.Login, "member_invited", invited.Login+" "+string(in.Role))
	return apiInvitation(invitation), nil
}

func noInvitation() error {
	return refuse(cloudapi.CodeNotFound, "That invitation does not exist or has expired.")
}

// invitationChange gives the errors of the store their codes.
func invitationChange(err error) error {
	var quota *store.QuotaError
	switch {
	case errors.Is(err, store.ErrNotFound):
		return noInvitation()
	case errors.As(err, &quota):
		return refuse(quota.Code, quota.Reason)
	}
	return err
}

func (s *Server) sentInvitations(ctx context.Context, workspace store.Membership) ([]cloudapi.Invitation, error) {
	if err := requireRole(workspace.Role, store.RoleAdmin); err != nil {
		return nil, err
	}
	invitations, err := s.store.WorkspaceInvitations(ctx, workspace.ID, s.now())
	return apiAll(invitations, apiInvitation), err
}

func (s *Server) withdrawInvitation(ctx context.Context, user store.User, workspace store.Membership, id string) error {
	if err := requireTeam(workspace, store.RoleAdmin); err != nil {
		return err
	}
	if err := s.store.DeleteInvitation(ctx, workspace.ID, idOf(id)); err != nil {
		return invitationChange(err)
	}
	s.auditWorkspace(ctx, workspace.ID, user.Login, "invitation_deleted", apiID(idOf(id)))
	return nil
}

func (s *Server) acceptInvitation(ctx context.Context, user store.User, id string) (cloudapi.WorkspaceRef, error) {
	invitations, err := s.store.InvitationsFor(ctx, user.GitHubID, s.now())
	if err != nil {
		return cloudapi.WorkspaceRef{}, err
	}
	at := slices.IndexFunc(invitations, func(i store.Invitation) bool { return i.ID == idOf(id) })
	if at < 0 {
		return cloudapi.WorkspaceRef{}, noInvitation()
	}
	plan, err := s.workspacePlan(ctx, invitations[at].WorkspaceID)
	if err != nil {
		return cloudapi.WorkspaceRef{}, invitationChange(err)
	}
	membership, err := s.store.AcceptInvitation(ctx, invitations[at].ID, user, plan.Members, s.now())
	if err != nil {
		return cloudapi.WorkspaceRef{}, invitationChange(err)
	}
	s.auditWorkspace(ctx, membership.ID, user.Login, "member_joined", string(membership.Role))
	return workspaceRef(membership), nil
}

func (s *Server) declineInvitation(ctx context.Context, user store.User, id string) error {
	return invitationChange(s.store.DeclineInvitation(ctx, idOf(id), user.GitHubID))
}

func (s *Server) removeRepository(ctx context.Context, user store.User, workspace store.Membership, id string) error {
	if err := requireRole(workspace.Role, store.RoleAdmin); err != nil {
		return err
	}
	err := s.store.DeleteWorkspaceRepository(ctx, workspace.ID, idOf(id))
	if errors.Is(err, store.ErrNotFound) {
		return refuse(cloudapi.CodeNotFound, "That repository is not in this workspace.")
	}
	if err != nil {
		return err
	}
	s.auditWorkspace(ctx, workspace.ID, user.Login, "repository_removed", apiID(idOf(id)))
	return nil
}

// workspaceEvents returns a page of the audit log as long as the web pages show it.
func (s *Server) workspaceEvents(ctx context.Context, workspace store.Membership, before string) (cloudapi.Page[cloudapi.Event], error) {
	return s.eventPage(ctx, workspace, before, auditPageSize)
}

// eventPage returns a page of the audit log.
func (s *Server) eventPage(ctx context.Context, workspace store.Membership, before string, limit int) (cloudapi.Page[cloudapi.Event], error) {
	page := cloudapi.Page[cloudapi.Event]{Items: []cloudapi.Event{}}
	if err := requireRole(workspace.Role, store.RoleAdmin); err != nil {
		return page, err
	}
	cursor, err := cursorOf(before)
	if err != nil {
		return page, err
	}
	events, err := s.store.WorkspaceEvents(ctx, workspace.ID, cursor, limit+1)
	if err != nil {
		return page, err
	}
	if len(events) > limit {
		events = events[:limit]
		page.Next = apiID(events[limit-1].ID)
	}
	page.Items = apiAll(events, apiEvent)
	return page, nil
}
