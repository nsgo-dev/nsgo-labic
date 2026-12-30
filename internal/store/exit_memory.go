package store

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"time"
)

type memoryExit struct {
	// purged holds the deleted workspaces of which only the payments are left.
	purged map[int64]bool
	// accounts holds the deleted accounts, and finished those of which nothing is left to delete.
	accounts map[int64]DeletedAccount
	finished map[int64]bool
	holds    map[string]time.Time
	terms    []TermsAcceptance
	// machines are the ones of deleted builds, for the budget.
	machines []*BuildMachine
}

func (m *Memory) userLivesLocked(userID int64) bool {
	_, known := m.users[userID]
	_, deleted := m.exit.accounts[userID]
	return known && !deleted
}

func (m *Memory) holdFreeBuildsLocked(workspaceID int64, periodStart time.Time, hold FreeBuildHold) {
	if m.buildUsageLocked(workspaceID, periodStart).Builds == 0 {
		return
	}
	if m.exit.holds == nil {
		m.exit.holds = map[string]time.Time{}
	}
	if hold.EndsAt.After(m.exit.holds[hold.Key]) {
		m.exit.holds[hold.Key] = hold.EndsAt
	}
}

// clearWorkspaceLocked deletes what gives access to a workspace.
func (m *Memory) clearWorkspaceLocked(id int64) {
	w := &m.workspaces
	w.members = slices.DeleteFunc(w.members, func(x *memoryMember) bool { return x.WorkspaceID == id })
	w.invitations = slices.DeleteFunc(w.invitations, func(x Invitation) bool { return x.WorkspaceID == id })
	w.repos = slices.DeleteFunc(w.repos, func(x WorkspaceRepository) bool { return x.WorkspaceID == id })
	w.sources = slices.DeleteFunc(w.sources, func(x SourceRepository) bool { return x.WorkspaceID == id })
	w.rules = slices.DeleteFunc(w.rules, func(x memorySigningRule) bool { return x.workspaceID == id })
	m.builds.secrets = slices.DeleteFunc(m.builds.secrets, func(x BuildSecret) bool { return x.WorkspaceID == id })
	m.builds.triggers = slices.DeleteFunc(m.builds.triggers, func(x BuildTrigger) bool { return x.WorkspaceID == id })
	m.events.runs = slices.DeleteFunc(m.events.runs, func(x *memoryRun) bool { return x.workspaceID == id })
	m.mail.notifications = slices.DeleteFunc(m.mail.notifications, func(x *memoryNotification) bool { return x.WorkspaceID == id })
}

func (m *Memory) closeWorkspaceLocked(w *Workspace, now time.Time) {
	*w = Workspace{ID: w.ID, StripeCustomer: w.StripeCustomer, StripeLive: w.StripeLive, CreatedAt: w.CreatedAt, DeletedAt: &now}
	m.clearWorkspaceLocked(w.ID)
	for _, h := range m.builds.hosts {
		if h.WorkspaceID == w.ID && h.RevokedAt == nil {
			h.RevokedAt = &now
		}
	}
}

func (m *Memory) DeleteWorkspace(_ context.Context, id, ownerID int64, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	w := m.liveWorkspaceLocked(id)
	if w == nil {
		return ErrNotFound
	}
	if member := m.workspaces.member(id, ownerID); ownerID != 0 && (member == nil || member.Role != RoleOwner) {
		return ErrNotFound
	}
	m.closeWorkspaceLocked(w, now)
	return nil
}

func (m *Memory) DeletedWorkspaces(context.Context) ([]Workspace, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Workspace{}
	for _, w := range m.workspaces.byID {
		if w.DeletedAt != nil && !m.exit.purged[w.ID] {
			out = append(out, *w)
		}
	}
	slices.SortFunc(out, func(a, b Workspace) int { return cmp.Or(a.DeletedAt.Compare(*b.DeletedAt), cmp.Compare(a.ID, b.ID)) })
	return out, nil
}

func (m *Memory) deletedWorkspaceLocked(id int64) bool {
	w := m.workspaces.byID[id]
	return w != nil && w.DeletedAt != nil
}

func (m *Memory) DeletableBuilds(_ context.Context, workspaceID int64, endedBefore time.Time, limit int) ([]int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []int64{}
	for _, b := range m.builds.builds {
		if b.WorkspaceID != workspaceID || !m.deletedWorkspaceLocked(workspaceID) || b.FinishedAt == nil || !b.FinishedAt.Before(endedBefore) || len(out) == limit {
			continue
		}
		machine := slices.ContainsFunc(m.builds.machines, func(x *BuildMachine) bool { return x.BuildID == b.ID && x.DeletedAt == nil })
		if !machine && (b.RunnerID == "" || b.RunnerReleased) {
			out = append(out, b.ID)
		}
	}
	return out, nil
}

func (m *Memory) StoredArtifacts(_ context.Context, buildID int64) ([]BuildArtifact, error) {
	return m.selectArtifacts(func(a BuildArtifact) bool { return a.BuildID == buildID }), nil
}

func (m *Memory) DeleteBuild(_ context.Context, workspaceID, id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	at := slices.IndexFunc(m.builds.builds, func(b *buildRow) bool { return b.ID == id && b.WorkspaceID == workspaceID })
	if at < 0 || !m.deletedWorkspaceLocked(workspaceID) {
		return ErrNotFound
	}
	if slices.ContainsFunc(m.builds.artifacts, func(a BuildArtifact) bool { return a.BuildID == id }) {
		return ErrConflict
	}
	m.builds.builds = slices.Delete(m.builds.builds, at, at+1)
	delete(m.builds.logs, id)
	m.builds.machines = slices.DeleteFunc(m.builds.machines, func(x *BuildMachine) bool {
		if x.BuildID == id {
			m.exit.machines = append(m.exit.machines, x)
		}
		return x.BuildID == id
	})
	m.apiRequests = slices.DeleteFunc(m.apiRequests, func(r APIRequest) bool { return r.BuildID == id })
	m.events.statuses = slices.DeleteFunc(m.events.statuses, func(x *memoryStatus) bool { return x.BuildID == id })
	return nil
}

func (m *Memory) FinishWorkspaceDeletion(_ context.Context, id int64, _ time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.deletedWorkspaceLocked(id) {
		return false, ErrNotFound
	}
	if slices.ContainsFunc(m.builds.builds, func(b *buildRow) bool { return b.WorkspaceID == id }) {
		return false, nil
	}
	m.clearWorkspaceLocked(id)
	m.events.statuses = slices.DeleteFunc(m.events.statuses, func(x *memoryStatus) bool { return x.workspaceID == id })
	m.builds.hosts = slices.DeleteFunc(m.builds.hosts, func(h *memoryHost) bool { return h.WorkspaceID == id })
	m.workspaces.events = slices.DeleteFunc(m.workspaces.events, func(e WorkspaceEvent) bool { return e.WorkspaceID == id })
	maps.DeleteFunc(m.builds.downloads, func(k downloadKey, _ PackageUsage) bool { return k.workspaceID == id })
	payments := m.workspaces.byID[id].StripeCustomer != ""
	for i := range m.builds.credits {
		if e := &m.builds.credits[i]; e.WorkspaceID == id {
			e.Description, payments = "", true
		}
	}
	if !payments {
		delete(m.workspaces.byID, id)
		m.exit.terms = slices.DeleteFunc(m.exit.terms, func(a TermsAcceptance) bool { return a.WorkspaceID == id })
		return true, nil
	}
	if m.exit.purged == nil {
		m.exit.purged = map[int64]bool{}
	}
	m.exit.purged[id] = true
	return true, nil
}

func (m *Memory) ConvertWorkspace(_ context.Context, c Conversion) (Workspace, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	w := m.liveWorkspaceLocked(c.WorkspaceID)
	if w == nil || w.PersonalUserID != c.UserID {
		return Workspace{}, ErrNotFound
	}
	if !c.Paid && m.buildUsageLocked(w.ID, c.PeriodStart).Builds > 0 {
		return Workspace{}, ErrFreeBuildsUsed
	}
	m.holdFreeBuildsLocked(w.ID, c.PeriodStart, c.Hold)
	w.Name, w.PersonalUserID = c.Name, 0
	return *w, nil
}

func (m *Memory) DeleteAccount(_ context.Context, d AccountDeletion, now time.Time) (AccountExit, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.userLivesLocked(d.UserID) {
		return AccountExit{}, ErrNotFound
	}
	exit, needed := AccountExit{}, &SoleOwnerError{}
	for _, member := range m.workspaces.members {
		if member.UserID != d.UserID {
			continue
		}
		w := m.workspaces.byID[member.WorkspaceID]
		if w.PersonalUserID == d.UserID {
			exit.PersonalID = w.ID
			continue
		}
		if m.lastOwnerLocked(member) {
			needed.Workspaces = append(needed.Workspaces, *w)
		}
		exit.Teams = append(exit.Teams, w.ID)
	}
	if len(needed.Workspaces) > 0 {
		return AccountExit{}, needed
	}
	if w := m.workspaces.byID[exit.PersonalID]; w != nil {
		m.holdFreeBuildsLocked(w.ID, d.PeriodStart, d.Hold)
		m.closeWorkspaceLocked(w, now)
	}
	user := m.users[d.UserID]
	m.workspaces.invitations = slices.DeleteFunc(m.workspaces.invitations, func(i Invitation) bool { return i.GitHubID == user.GitHubID })
	m.deleteUserRowsLocked(d.UserID)
	if grant, ok := m.access[user.GitHubID]; ok && grant.RevokedAt == nil {
		delete(m.access, user.GitHubID)
	}
	delete(m.usersByGitHub, user.GitHubID)
	*user = User{ID: user.ID, GitHubID: -user.ID, Login: deletedLogin, CreatedAt: user.CreatedAt}
	if m.exit.accounts == nil {
		m.exit.accounts = map[int64]DeletedAccount{}
	}
	m.exit.accounts[d.UserID] = DeletedAccount{UserID: d.UserID, DeletedAt: now}
	return exit, nil
}

func (m *Memory) deleteUserRowsLocked(userID int64) {
	maps.DeleteFunc(m.sessions, func(_ string, s *Session) bool { return s.UserID == userID })
	maps.DeleteFunc(m.apiTokens.codes, func(_ string, c APICode) bool { return c.UserID == userID })
	m.dropAPITokensLocked(func(t APIToken) bool { return t.UserID == userID })
	m.apiRequests = slices.DeleteFunc(m.apiRequests, func(r APIRequest) bool { return r.UserID == userID })
	m.workspaces.members = slices.DeleteFunc(m.workspaces.members, func(x *memoryMember) bool { return x.UserID == userID })
	m.builds.triggers = slices.DeleteFunc(m.builds.triggers, func(t BuildTrigger) bool { return t.UserID == userID })
	m.workspaces.sources = slices.DeleteFunc(m.workspaces.sources, func(x SourceRepository) bool { return x.UserID == userID })
	delete(m.userRepos, userID)
	delete(m.mail.addresses, userID)
	m.mail.notifications = slices.DeleteFunc(m.mail.notifications, func(n *memoryNotification) bool { return n.UserID == userID })
	m.audit = slices.DeleteFunc(m.audit, func(e AuditEvent) bool { return e.UserID == userID })
	m.exit.terms = slices.DeleteFunc(m.exit.terms, func(a TermsAcceptance) bool { return a.UserID == userID && a.Place == TermsAtSignIn })
	m.runnerEvents = slices.DeleteFunc(m.runnerEvents, func(e RunnerEvent) bool { return e.UserID == userID })
	maps.DeleteFunc(m.ignoredJobs, func(_ int64, j *IgnoredJob) bool { return j.UserID != nil && *j.UserID == userID })
	maps.DeleteFunc(m.jobs, func(_ int64, j *Job) bool { return j.UserID == userID })
	maps.DeleteFunc(m.machines, func(_ int64, x *Machine) bool { return x.UserID == userID })
	maps.DeleteFunc(m.agents, func(_ int64, a *agentRow) bool { return a.agent.UserID == userID })
	maps.DeleteFunc(m.agentEnroll, func(_ int64, x *agentEnrollRow) bool { return x.token.UserID == userID })
	maps.DeleteFunc(m.agentGroups, func(_ int64, x *AgentGroup) bool { return x.UserID == userID })
	maps.DeleteFunc(m.poolGroups, func(_ int64, x *PoolGroup) bool { return x.UserID == userID })
	maps.DeleteFunc(m.cloudAccounts, func(id int64, x *CloudAccount) bool {
		if x.UserID == userID {
			delete(m.cloudSecrets, id)
		}
		return x.UserID == userID
	})
	for _, i := range m.installations {
		if i.UserID == userID {
			i.UserID = 0
		}
	}
}

func (m *Memory) DeletedAccounts(context.Context) ([]DeletedAccount, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []DeletedAccount{}
	for id, account := range m.exit.accounts {
		if !m.exit.finished[id] {
			out = append(out, account)
		}
	}
	slices.SortFunc(out, func(a, b DeletedAccount) int {
		return cmp.Or(a.DeletedAt.Compare(b.DeletedAt), cmp.Compare(a.UserID, b.UserID))
	})
	return out, nil
}

func (m *Memory) FinishAccountDeletion(_ context.Context, userID int64, settled bool, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.exit.accounts[userID]; !ok {
		return ErrNotFound
	}
	delete(m.tokens, userID)
	m.deleteUserRowsLocked(userID)
	if !settled {
		return nil
	}
	if m.exit.finished == nil {
		m.exit.finished = map[int64]bool{}
	}
	m.exit.finished[userID] = true
	return nil
}

func (m *Memory) PruneFreeBuildHolds(_ context.Context, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	maps.DeleteFunc(m.exit.holds, func(_ string, ends time.Time) bool { return !ends.After(now) })
	return nil
}

func (m *Memory) AcceptTerms(_ context.Context, a TermsAcceptance) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	repeated := slices.ContainsFunc(m.exit.terms, func(b TermsAcceptance) bool {
		return a.Place == TermsAtSignIn && b.Place == a.Place && b.UserID == a.UserID && b.Version == a.Version
	})
	if m.userLivesLocked(a.UserID) && !repeated {
		m.exit.terms = append(m.exit.terms, a)
	}
	return nil
}

func (m *Memory) TermsAcceptances(_ context.Context, userID int64) ([]TermsAcceptance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []TermsAcceptance{}
	for _, a := range slices.Backward(m.exit.terms) {
		if a.UserID == userID {
			out = append(out, a)
		}
	}
	return out, nil
}
