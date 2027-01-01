package store

import (
	"cmp"
	"context"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

type memoryMember struct {
	WorkspaceID int64
	UserID      int64
	Role        Role
}

type memorySigningRule struct {
	workspaceID int64
	SigningRule
}

type memoryWorkspaces struct {
	byID        map[int64]*Workspace
	members     []*memoryMember
	invitations []Invitation
	repos       []WorkspaceRepository
	rules       []memorySigningRule
	sources     []SourceRepository
	events      []WorkspaceEvent
}

func (w *memoryWorkspaces) member(workspaceID, userID int64) *memoryMember {
	for _, m := range w.members {
		if m.WorkspaceID == workspaceID && m.UserID == userID {
			return m
		}
	}
	return nil
}

func (m *Memory) addWorkspaceLocked(w Workspace, ownerID int64) Workspace {
	if m.workspaces.byID == nil {
		m.workspaces.byID = map[int64]*Workspace{}
	}
	w.ID = m.id()
	m.workspaces.byID[w.ID] = &w
	m.workspaces.members = append(m.workspaces.members, &memoryMember{WorkspaceID: w.ID, UserID: ownerID, Role: RoleOwner})
	return w
}

func (m *Memory) PersonalWorkspace(_ context.Context, userID int64) (Workspace, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, w := range m.workspaces.byID {
		if w.PersonalUserID == userID {
			return *w, nil
		}
	}
	if !m.userLivesLocked(userID) {
		return Workspace{}, ErrNotFound
	}
	return m.addWorkspaceLocked(Workspace{Name: m.users[userID].Login, PersonalUserID: userID, CreatedAt: time.Now()}, userID), nil
}

func (m *Memory) CreateWorkspace(_ context.Context, userID int64, name string, now time.Time) (Workspace, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.userLivesLocked(userID) {
		return Workspace{}, ErrNotFound
	}
	return m.addWorkspaceLocked(Workspace{Name: name, CreatedAt: now}, userID), nil
}

func (m *Memory) WorkspaceByID(_ context.Context, id int64) (Workspace, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if w := m.liveWorkspaceLocked(id); w != nil {
		return *w, nil
	}
	return Workspace{}, ErrNotFound
}

// liveWorkspaceLocked returns nil for a workspace that is missing or deleted.
func (m *Memory) liveWorkspaceLocked(id int64) *Workspace {
	if w := m.workspaces.byID[id]; w != nil && w.DeletedAt == nil {
		return w
	}
	return nil
}

func (m *Memory) WorkspaceByStripeCustomer(_ context.Context, customerID string) (Workspace, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, w := range m.workspaces.byID {
		if customerID != "" && w.StripeCustomer == customerID {
			return *w, nil
		}
	}
	return Workspace{}, ErrNotFound
}

func (m *Memory) WorkspaceMember(_ context.Context, workspaceID, userID int64) (Membership, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	member := m.workspaces.member(workspaceID, userID)
	if member == nil {
		return Membership{}, ErrNotFound
	}
	return Membership{Workspace: *m.workspaces.byID[workspaceID], Role: member.Role}, nil
}

func (m *Memory) WorkspacesByUser(_ context.Context, userID int64) ([]Membership, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Membership{}
	for _, member := range m.workspaces.members {
		if member.UserID == userID {
			out = append(out, Membership{Workspace: *m.workspaces.byID[member.WorkspaceID], Role: member.Role})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Personal() != out[j].Personal() {
			return out[i].Personal()
		}
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (m *Memory) editWorkspace(id int64, edit func(*Workspace)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	w := m.liveWorkspaceLocked(id)
	if w == nil {
		return ErrNotFound
	}
	edit(w)
	return nil
}

func (m *Memory) RenameWorkspace(_ context.Context, id int64, name string) error {
	return m.editWorkspace(id, func(w *Workspace) { w.Name = name })
}

func (m *Memory) SetWorkspacePlan(_ context.Context, id int64, plan string) error {
	return m.editWorkspace(id, func(w *Workspace) { w.Plan, w.PlanPastDue, w.PlanEndsAt, w.PlanFromStripe = plan, false, nil, false })
}

func (m *Memory) SetSubscriptionPlan(_ context.Context, id int64, plan string, pastDue bool, endsAt *time.Time) error {
	return m.editWorkspace(id, func(w *Workspace) {
		w.Plan, w.PlanPastDue, w.PlanEndsAt, w.PlanFromStripe = plan, pastDue, endsAt, true
	})
}

func (m *Memory) SuspendWorkspace(_ context.Context, id int64, reason string) error {
	return m.editWorkspace(id, func(w *Workspace) { w.Suspended = reason })
}

func (m *Memory) SetSigningPause(_ context.Context, id int64, paused bool, now time.Time) error {
	return m.editWorkspace(id, func(w *Workspace) {
		w.SigningPaused, w.SigningChangedAt = paused, &now
		for _, b := range m.builds.builds {
			if !paused && b.WorkspaceID == id && b.Status == BuildQueued {
				b.NotBefore = nil
			}
		}
	})
}

func (m *Memory) SetStripeCustomer(_ context.Context, id int64, customerID string, live bool) error {
	return m.editWorkspace(id, func(w *Workspace) { w.StripeCustomer, w.StripeLive = customerID, live })
}

func (m *Memory) WorkspaceMembers(_ context.Context, id int64) ([]Member, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Member{}
	for _, member := range m.workspaces.members {
		if member.WorkspaceID == id {
			out = append(out, Member{UserID: member.UserID, Login: m.users[member.UserID].Login, Role: member.Role})
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Login) < strings.ToLower(out[j].Login) })
	return out, nil
}

// lastOwnerLocked reports whether the member is the only owner.
func (m *Memory) lastOwnerLocked(member *memoryMember) bool {
	if member.Role != RoleOwner {
		return false
	}
	for _, other := range m.workspaces.members {
		if other != member && other.WorkspaceID == member.WorkspaceID && other.Role == RoleOwner {
			return false
		}
	}
	return true
}

func (m *Memory) SetMemberRole(_ context.Context, id, userID int64, role Role) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	member := m.workspaces.member(id, userID)
	if member == nil {
		return ErrNotFound
	}
	if role != RoleOwner && m.lastOwnerLocked(member) {
		return ErrLastOwner
	}
	member.Role = role
	return nil
}

func (m *Memory) RemoveMember(_ context.Context, id, userID int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, member := range m.workspaces.members {
		if member.WorkspaceID != id || member.UserID != userID {
			continue
		}
		if m.lastOwnerLocked(member) {
			return ErrLastOwner
		}
		m.workspaces.members = append(m.workspaces.members[:i], m.workspaces.members[i+1:]...)
		return nil
	}
	return ErrNotFound
}

func (m *Memory) Invite(_ context.Context, invitation Invitation) (Invitation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.liveWorkspaceLocked(invitation.WorkspaceID) == nil {
		return Invitation{}, ErrNotFound
	}
	for i, other := range m.workspaces.invitations {
		if other.WorkspaceID == invitation.WorkspaceID && other.GitHubID == invitation.GitHubID {
			invitation.ID = other.ID
			m.workspaces.invitations[i] = invitation
			return invitation, nil
		}
	}
	invitation.ID = m.id()
	m.workspaces.invitations = append(m.workspaces.invitations, invitation)
	return invitation, nil
}

func (m *Memory) selectInvitations(now time.Time, match func(Invitation) bool) []Invitation {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Invitation{}
	for _, i := range m.workspaces.invitations {
		if match(i) && i.ExpiresAt.After(now) {
			i.Workspace = m.workspaces.byID[i.WorkspaceID].Name
			out = append(out, i)
		}
	}
	return out
}

func (m *Memory) WorkspaceInvitations(_ context.Context, id int64, now time.Time) ([]Invitation, error) {
	return m.selectInvitations(now, func(i Invitation) bool { return i.WorkspaceID == id }), nil
}

func (m *Memory) InvitationsFor(_ context.Context, githubID int64, now time.Time) ([]Invitation, error) {
	return m.selectInvitations(now, func(i Invitation) bool { return i.GitHubID == githubID }), nil
}

// takeInvitationLocked removes and returns the first matching invitation.
func (m *Memory) takeInvitationLocked(match func(Invitation) bool) (Invitation, error) {
	for i, invitation := range m.workspaces.invitations {
		if match(invitation) {
			m.workspaces.invitations = append(m.workspaces.invitations[:i], m.workspaces.invitations[i+1:]...)
			return invitation, nil
		}
	}
	return Invitation{}, ErrNotFound
}

func (m *Memory) AcceptInvitation(_ context.Context, invitationID int64, user User, maxMembers int, now time.Time) (Membership, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.userLivesLocked(user.ID) {
		return Membership{}, ErrNotFound
	}
	for _, i := range m.workspaces.invitations {
		if i.ID != invitationID || i.GitHubID != user.GitHubID || !i.ExpiresAt.After(now) {
			continue
		}
		member := m.workspaces.member(i.WorkspaceID, user.ID)
		if member == nil {
			members := 0
			for _, other := range m.workspaces.members {
				if other.WorkspaceID == i.WorkspaceID {
					members++
				}
			}
			if maxMembers >= 0 && members >= maxMembers {
				return Membership{}, &QuotaError{Code: cloudapi.CodePlanRequired, Reason: "The workspace has as many members as its plan allows."}
			}
			member = &memoryMember{WorkspaceID: i.WorkspaceID, UserID: user.ID, Role: i.Role}
			m.workspaces.members = append(m.workspaces.members, member)
		}
		m.takeInvitationLocked(func(other Invitation) bool { return other.ID == invitationID })
		return Membership{Workspace: *m.workspaces.byID[i.WorkspaceID], Role: member.Role}, nil
	}
	return Membership{}, ErrNotFound
}

func (m *Memory) DeclineInvitation(_ context.Context, invitationID, githubID int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, err := m.takeInvitationLocked(func(i Invitation) bool { return i.ID == invitationID && i.GitHubID == githubID })
	return err
}

func (m *Memory) DeleteInvitation(_ context.Context, workspaceID, invitationID int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, err := m.takeInvitationLocked(func(i Invitation) bool { return i.ID == invitationID && i.WorkspaceID == workspaceID })
	return err
}

func (m *Memory) SaveWorkspaceRepository(_ context.Context, repo WorkspaceRepository) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.liveWorkspaceLocked(repo.WorkspaceID) == nil {
		return ErrNotFound
	}
	for i, other := range m.workspaces.repos {
		if other.WorkspaceID == repo.WorkspaceID && other.GitHubID == repo.GitHubID {
			repo.DefaultBranch, repo.CommitStatuses, repo.SigningApproval = cmp.Or(repo.DefaultBranch, other.DefaultBranch), other.CommitStatuses, other.SigningApproval
			m.workspaces.repos[i] = repo
			return nil
		}
	}
	repo.CommitStatuses, repo.SigningApproval = false, false
	m.workspaces.repos = append(m.workspaces.repos, repo)
	return nil
}

func (m *Memory) SetSigningApproval(_ context.Context, workspaceID, githubID int64, required bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, repo := range m.workspaces.repos {
		if repo.WorkspaceID == workspaceID && repo.GitHubID == githubID {
			m.workspaces.repos[i].SigningApproval = required
			return nil
		}
	}
	return ErrNotFound
}

func (m *Memory) SigningApproval(_ context.Context, workspaceID, githubID int64) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.ContainsFunc(m.workspaces.repos, func(r WorkspaceRepository) bool {
		return r.WorkspaceID == workspaceID && r.GitHubID == githubID && r.SigningApproval
	}), nil
}

func (m *Memory) SetSigningRules(_ context.Context, workspaceID, githubID int64, rules []SigningRule) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !slices.ContainsFunc(m.workspaces.repos, func(r WorkspaceRepository) bool { return r.WorkspaceID == workspaceID && r.GitHubID == githubID }) {
		return ErrNotFound
	}
	m.deleteSigningRulesLocked(workspaceID, githubID)
	for _, rule := range rules {
		rule.RepositoryGitHubID = githubID
		m.workspaces.rules = append(m.workspaces.rules, memorySigningRule{workspaceID: workspaceID, SigningRule: rule})
	}
	return nil
}

func (m *Memory) deleteSigningRulesLocked(workspaceID, githubID int64) {
	m.workspaces.rules = slices.DeleteFunc(m.workspaces.rules, func(r memorySigningRule) bool {
		return r.workspaceID == workspaceID && r.RepositoryGitHubID == githubID
	})
}

func (m *Memory) SigningRules(_ context.Context, workspaceID int64) ([]SigningRule, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []SigningRule{}
	for _, rule := range m.workspaces.rules {
		if rule.workspaceID == workspaceID {
			out = append(out, rule.SigningRule)
		}
	}
	slices.SortFunc(out, func(a, b SigningRule) int {
		return cmp.Or(cmp.Compare(a.RepositoryGitHubID, b.RepositoryGitHubID), cmp.Compare(a.RefKind, b.RefKind), cmp.Compare(a.Pattern, b.Pattern))
	})
	return out, nil
}

func (m *Memory) WorkspaceRepositories(_ context.Context, workspaceID int64) ([]WorkspaceRepository, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []WorkspaceRepository{}
	for _, repo := range m.workspaces.repos {
		if repo.WorkspaceID == workspaceID {
			out = append(out, repo)
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].FullName) < strings.ToLower(out[j].FullName) })
	return out, nil
}

func (m *Memory) DeleteWorkspaceRepository(_ context.Context, workspaceID, githubID int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, repo := range m.workspaces.repos {
		if repo.WorkspaceID != workspaceID || repo.GitHubID != githubID {
			continue
		}
		m.workspaces.repos = append(m.workspaces.repos[:i], m.workspaces.repos[i+1:]...)
		secrets := []BuildSecret{}
		for _, secret := range m.builds.secrets {
			if secret.WorkspaceID != workspaceID || secret.RepositoryGitHubID != githubID {
				secrets = append(secrets, secret)
			}
		}
		m.builds.secrets = secrets
		m.deleteSigningRulesLocked(workspaceID, githubID)
		m.workspaces.sources = slices.DeleteFunc(m.workspaces.sources, func(s SourceRepository) bool {
			return s.WorkspaceID == workspaceID && s.RepositoryGitHubID == githubID
		})
		m.builds.triggers = slices.DeleteFunc(m.builds.triggers, func(t BuildTrigger) bool {
			return t.WorkspaceID == workspaceID && t.RepositoryGitHubID == githubID
		})
		return nil
	}
	return ErrNotFound
}

func (m *Memory) AddWorkspaceEvent(_ context.Context, event WorkspaceEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.liveWorkspaceLocked(event.WorkspaceID) == nil {
		return nil
	}
	event.ID = m.id()
	m.workspaces.events = append(m.workspaces.events, event)
	return nil
}

func (m *Memory) WorkspaceEvents(_ context.Context, workspaceID, beforeID int64, limit int) ([]WorkspaceEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []WorkspaceEvent{}
	for i := len(m.workspaces.events) - 1; i >= 0 && len(out) < limit; i-- {
		event := m.workspaces.events[i]
		if event.WorkspaceID == workspaceID && (beforeID == 0 || event.ID < beforeID) {
			out = append(out, event)
		}
	}
	return out, nil
}
