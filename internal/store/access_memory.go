package store

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"time"
)

func (m *Memory) GrantAccess(_ context.Context, grant AccessGrant) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.access == nil {
		m.access = map[int64]AccessGrant{}
	}
	grant.RevokedAt = nil
	if grant.Note == "" {
		grant.Note = m.access[grant.GitHubID].Note
	}
	m.access[grant.GitHubID] = grant
	return nil
}

func (m *Memory) RevokeAccess(_ context.Context, githubID int64, login string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.access == nil {
		m.access = map[int64]AccessGrant{}
	}
	grant, ok := m.access[githubID]
	if !ok {
		grant = AccessGrant{GitHubID: githubID, CreatedAt: now}
	}
	grant.Login, grant.RevokedAt = login, &now
	m.access[githubID] = grant
	theirs := func(userID int64) bool {
		user, ok := m.users[userID]
		return ok && user.GitHubID == githubID
	}
	for hash, session := range m.sessions {
		if theirs(session.UserID) {
			delete(m.sessions, hash)
		}
	}
	m.dropAPITokensLocked(func(t APIToken) bool { return theirs(t.UserID) })
	maps.DeleteFunc(m.apiTokens.codes, func(_ string, code APICode) bool { return theirs(code.UserID) })
	return nil
}

func (m *Memory) AccessGrant(_ context.Context, githubID int64) (AccessGrant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if grant, ok := m.access[githubID]; ok {
		return grant, nil
	}
	return AccessGrant{}, ErrNotFound
}

func (m *Memory) AccessGrants(context.Context) ([]AccessGrant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	grants := []AccessGrant{}
	for _, grant := range m.access {
		grants = append(grants, grant)
	}
	slices.SortFunc(grants, func(a, b AccessGrant) int {
		return cmp.Or(cmp.Compare(a.Login, b.Login), cmp.Compare(a.GitHubID, b.GitHubID))
	})
	return grants, nil
}

func (m *Memory) SharesTeam(_ context.Context, githubID int64) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, own := range m.workspaces.members {
		if user, ok := m.users[own.UserID]; !ok || user.GitHubID != githubID {
			continue
		}
		if w, ok := m.workspaces.byID[own.WorkspaceID]; !ok || w.Personal() {
			continue
		}
		if slices.ContainsFunc(m.workspaces.members, func(other *memoryMember) bool {
			return other.WorkspaceID == own.WorkspaceID && other.UserID != own.UserID
		}) {
			return true, nil
		}
	}
	return false, nil
}
