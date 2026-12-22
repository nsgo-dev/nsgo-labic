package store

import (
	"context"
	"sync"
	"time"
)

// Memory is an in-process Store for tests and local demos.
type Memory struct {
	mu                sync.Mutex
	nextID            int64
	users             map[int64]*User
	usersByGitHub     map[int64]int64
	sessions          map[string]*Session
	installations     map[int64]*Installation
	repos             map[int64]*Repository
	tokens            map[int64][]byte
	audit             []AuditEvent
	cloudAccounts     map[int64]*CloudAccount
	cloudSecrets      map[int64][]byte
	balances          map[int64]int64
	ledger            []LedgerEntry
	agents            map[int64]*agentRow
	agentsByToken     map[string]int64
	agentGroups       map[int64]*AgentGroup
	poolGroups        map[int64]*PoolGroup
	agentEnroll       map[int64]*agentEnrollRow
	agentEnrollByHash map[string]int64
	jobs              map[int64]*Job
	jobsByGitHub      map[int64]int64
	jobLedger         []JobLedgerEntry
	jobLogs           []JobLogLine
	jobLogKeys        map[string]bool
	agentRunners      map[string]*AgentRunner
	runnerEvents      []RunnerEvent
	webhookDeliveries map[string]time.Time
	ignoredJobs       map[int64]*IgnoredJob
	builds            memoryBuilds
	workspaces        memoryWorkspaces
}

func NewMemory() *Memory {
	return &Memory{
		users:             map[int64]*User{},
		usersByGitHub:     map[int64]int64{},
		sessions:          map[string]*Session{},
		installations:     map[int64]*Installation{},
		repos:             map[int64]*Repository{},
		tokens:            map[int64][]byte{},
		cloudAccounts:     map[int64]*CloudAccount{},
		cloudSecrets:      map[int64][]byte{},
		balances:          map[int64]int64{},
		agents:            map[int64]*agentRow{},
		agentsByToken:     map[string]int64{},
		agentGroups:       map[int64]*AgentGroup{},
		poolGroups:        map[int64]*PoolGroup{},
		agentEnroll:       map[int64]*agentEnrollRow{},
		agentEnrollByHash: map[string]int64{},
		jobs:              map[int64]*Job{},
		jobsByGitHub:      map[int64]int64{},
		jobLogKeys:        map[string]bool{},
		agentRunners:      map[string]*AgentRunner{},
		webhookDeliveries: map[string]time.Time{},
		ignoredJobs:       map[int64]*IgnoredJob{},
	}
}

func (m *Memory) id() int64 {
	m.nextID++
	return m.nextID
}

func (m *Memory) UpsertUser(_ context.Context, githubID int64, login, name, avatarURL string) (User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if id, ok := m.usersByGitHub[githubID]; ok {
		u := m.users[id]
		u.Login, u.Name, u.AvatarURL = login, name, avatarURL
		return *u, nil
	}
	user := &User{ID: m.id(), GitHubID: githubID, Login: login, Name: name, AvatarURL: avatarURL, CreatedAt: time.Now()}
	m.users[user.ID] = user
	m.usersByGitHub[githubID] = user.ID
	return *user, nil
}

func (m *Memory) SetGitHubCreatedAt(_ context.Context, userID int64, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if u, ok := m.users[userID]; ok {
		u.GitHubCreatedAt = &at
	}
	return nil
}

func (m *Memory) UserByID(_ context.Context, id int64) (User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[id]
	if !ok {
		return User{}, ErrNotFound
	}
	return *u, nil
}

func (m *Memory) CreateSession(_ context.Context, userID int64, tokenHash string, expiresAt time.Time) (Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := &Session{ID: m.id(), UserID: userID, TokenHash: tokenHash, ExpiresAt: expiresAt, CreatedAt: time.Now()}
	m.sessions[tokenHash] = s
	return *s, nil
}

func (m *Memory) SessionByHash(_ context.Context, tokenHash string) (Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[tokenHash]
	if !ok {
		return Session{}, ErrNotFound
	}
	return *s, nil
}

func (m *Memory) DeleteSession(_ context.Context, tokenHash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, tokenHash)
	return nil
}

func (m *Memory) DeleteExpiredSessions(_ context.Context, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for hash, s := range m.sessions {
		if !s.ExpiresAt.After(now) {
			delete(m.sessions, hash)
		}
	}
	return nil
}

func (m *Memory) UpsertInstallation(_ context.Context, userID, githubID int64, accountLogin string) (Installation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, inst := range m.installations {
		if inst.GitHubID == githubID {
			inst.UserID, inst.AccountLogin = userID, accountLogin
			return *inst, nil
		}
	}
	inst := &Installation{ID: m.id(), UserID: userID, GitHubID: githubID, AccountLogin: accountLogin, CreatedAt: time.Now()}
	m.installations[inst.ID] = inst
	return *inst, nil
}

func (m *Memory) InstallationsByUser(_ context.Context, userID int64) ([]Installation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Installation{}
	for _, inst := range m.installations {
		if inst.UserID == userID {
			out = append(out, *inst)
		}
	}
	return out, nil
}

func (m *Memory) ReplaceRepositories(_ context.Context, installationID int64, repos []Repository) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	keep := map[int64]bool{}
	for _, repo := range repos {
		keep[repo.GitHubID] = true
		var existing *Repository
		for _, candidate := range m.repos {
			if candidate.GitHubID == repo.GitHubID {
				existing = candidate
			}
		}
		if existing != nil {
			existing.InstallationID = installationID
			existing.FullName = repo.FullName
			existing.Private = repo.Private
			continue
		}
		created := &Repository{ID: m.id(), InstallationID: installationID, GitHubID: repo.GitHubID, FullName: repo.FullName, Private: repo.Private, Active: true}
		m.repos[created.ID] = created
	}
	for id, repo := range m.repos {
		if repo.InstallationID == installationID && !keep[repo.GitHubID] {
			delete(m.repos, id)
		}
	}
	return nil
}

func (m *Memory) RepositoriesByUser(_ context.Context, userID int64) ([]Repository, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Repository{}
	for _, repo := range m.repos {
		if inst, ok := m.installations[repo.InstallationID]; ok && inst.UserID == userID {
			out = append(out, *repo)
		}
	}
	return out, nil
}

func (m *Memory) RepositoryByGitHubID(_ context.Context, userID, githubID int64) (Repository, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, repo := range m.repos {
		if repo.GitHubID != githubID {
			continue
		}
		if inst, ok := m.installations[repo.InstallationID]; ok && inst.UserID == userID {
			return *repo, nil
		}
	}
	return Repository{}, ErrNotFound
}

func (m *Memory) SetRepositoryActive(_ context.Context, userID, githubID int64, active bool) (Repository, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, repo := range m.repos {
		if repo.GitHubID != githubID {
			continue
		}
		if inst, ok := m.installations[repo.InstallationID]; ok && inst.UserID == userID {
			repo.Active = active
			return *repo, nil
		}
	}
	return Repository{}, ErrNotFound
}

func (m *Memory) SaveGitHubToken(_ context.Context, userID int64, ciphertext []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tokens[userID] = append([]byte(nil), ciphertext...)
	return nil
}

func (m *Memory) GitHubToken(_ context.Context, userID int64) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	token, ok := m.tokens[userID]
	if !ok {
		return nil, ErrNotFound
	}
	return append([]byte(nil), token...), nil
}

func (m *Memory) AddAudit(_ context.Context, userID int64, action, subject string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.audit = append(m.audit, AuditEvent{ID: m.id(), UserID: userID, Action: action, Subject: subject, CreatedAt: time.Now()})
	return nil
}

func (m *Memory) AuditByUser(_ context.Context, userID int64, limit int) ([]AuditEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []AuditEvent{}
	for i := len(m.audit) - 1; i >= 0 && len(out) < limit; i-- {
		if m.audit[i].UserID == userID {
			out = append(out, m.audit[i])
		}
	}
	return out, nil
}

func (m *Memory) Ping(context.Context) error { return nil }

func (m *Memory) Close() {}
