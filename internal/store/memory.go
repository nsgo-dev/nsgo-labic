package store

import (
	"context"
	"slices"
	"sync"
	"time"
)

// choice is whether a person turned a repository on, or has yet to choose.
type choice struct{ active, waiting bool }

// Memory is an in-process Store for tests and local demos.
type Memory struct {
	mu                sync.Mutex
	nextID            int64
	users             map[int64]*User
	usersByGitHub     map[int64]int64
	sessions          map[string]*Session
	installations     map[int64]*Installation
	repos             map[int64]*Repository
	userRepos         map[int64]map[int64]choice // user id to repository id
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
	machines          map[int64]*Machine
	builds            memoryBuilds
	events            memoryEvents
	mail              memoryMail
	workspaces        memoryWorkspaces
	access            map[int64]AccessGrant
	apiTokens         memoryTokens
	deviceMessages    []*memoryDeviceMessage
	apiRequests       []APIRequest
	exit              memoryExit
}

func NewMemory() *Memory {
	return &Memory{
		users:             map[int64]*User{},
		usersByGitHub:     map[int64]int64{},
		sessions:          map[string]*Session{},
		installations:     map[int64]*Installation{},
		repos:             map[int64]*Repository{},
		userRepos:         map[int64]map[int64]choice{},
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
		machines:          map[int64]*Machine{},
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
	if u, ok := m.users[userID]; ok && m.userLivesLocked(userID) {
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
	if !m.userLivesLocked(userID) {
		return Session{}, ErrNotFound
	}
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
	if u, ok := m.users[s.UserID]; ok && m.access[u.GitHubID].RevokedAt != nil {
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
	if inst := m.installationLocked(githubID); inst != nil {
		if inst.UserID == 0 {
			inst.UserID = userID
		}
		inst.AccountLogin = accountLogin
		return *inst, nil
	}
	inst := &Installation{ID: m.id(), UserID: userID, GitHubID: githubID, AccountLogin: accountLogin, CreatedAt: time.Now()}
	m.installations[inst.ID] = inst
	return *inst, nil
}

func (m *Memory) installationLocked(githubID int64) *Installation {
	for _, inst := range m.installations {
		if inst.GitHubID == githubID {
			return inst
		}
	}
	return nil
}

func (m *Memory) InstallationsByUser(_ context.Context, userID int64) ([]Installation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	visible := map[int64]bool{}
	for id := range m.userRepos[userID] {
		visible[m.repos[id].InstallationID] = true
	}
	out := []Installation{}
	for _, inst := range m.installations {
		if inst.UserID == userID || visible[inst.ID] {
			out = append(out, *inst)
		}
	}
	return out, nil
}

func (m *Memory) ReplaceRepositories(_ context.Context, userID, installationID int64, repos []Repository) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.installations[installationID] == nil {
		return ErrNotFound
	}
	if m.userRepos[userID] == nil {
		m.userRepos[userID] = map[int64]choice{}
	}
	keep := map[int64]bool{}
	for _, repo := range repos {
		existing := m.repoLocked(repo.GitHubID)
		if existing == nil {
			existing = &Repository{ID: m.id(), GitHubID: repo.GitHubID}
			m.repos[existing.ID] = existing
		}
		existing.InstallationID, existing.FullName, existing.Private, existing.DefaultBranch = installationID, repo.FullName, repo.Private, repo.DefaultBranch
		if chosen, ok := m.userRepos[userID][existing.ID]; (!ok || chosen.waiting && !repo.Waiting) && m.userLivesLocked(userID) {
			m.userRepos[userID][existing.ID] = choice{active: !repo.Waiting, waiting: repo.Waiting}
		}
		keep[existing.ID] = true
	}
	for id := range m.userRepos[userID] {
		if m.repos[id].InstallationID == installationID && !keep[id] {
			delete(m.userRepos[userID], id)
		}
	}
	return nil
}

func (m *Memory) repoLocked(githubID int64) *Repository {
	for _, repo := range m.repos {
		if repo.GitHubID == githubID {
			return repo
		}
	}
	return nil
}

// seenLocked returns the repository as the user sees it, or false when the user
// does not.
func (m *Memory) seenLocked(userID int64, repo *Repository) (Repository, bool) {
	seen := *repo
	chosen, ok := m.userRepos[userID][repo.ID]
	seen.Active, seen.Waiting = chosen.active, chosen.waiting
	return seen, ok
}

func (m *Memory) KeepInstallations(_ context.Context, userID int64, installationGitHubIDs []int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id := range m.userRepos[userID] {
		if inst := m.installations[m.repos[id].InstallationID]; !slices.Contains(installationGitHubIDs, inst.GitHubID) {
			delete(m.userRepos[userID], id)
		}
	}
	return nil
}

func (m *Memory) RemoveInstallation(_ context.Context, installationGitHubID int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	inst := m.installationLocked(installationGitHubID)
	if inst == nil {
		return nil
	}
	for _, repo := range m.repos {
		if repo.InstallationID == inst.ID {
			m.detachLocked(repo)
		}
	}
	delete(m.installations, inst.ID)
	return nil
}

func (m *Memory) RemoveRepositories(_ context.Context, installationGitHubID int64, githubIDs []int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	inst := m.installationLocked(installationGitHubID)
	for _, repo := range m.repos {
		if inst != nil && repo.InstallationID == inst.ID && slices.Contains(githubIDs, repo.GitHubID) {
			m.detachLocked(repo)
		}
	}
	return nil
}

// detachLocked hides a repository from everyone and keeps it for its jobs.
func (m *Memory) detachLocked(repo *Repository) {
	repo.InstallationID = 0
	for _, visible := range m.userRepos {
		delete(visible, repo.ID)
	}
}

func (m *Memory) UpdateRepository(_ context.Context, githubID int64, fullName string, private bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if repo := m.repoLocked(githubID); repo != nil {
		repo.FullName, repo.Private = fullName, private
	}
	for i := range m.workspaces.repos {
		if repo := &m.workspaces.repos[i]; repo.GitHubID == githubID {
			repo.FullName, repo.Private = fullName, private
		}
	}
	for i := range m.workspaces.sources {
		if source := &m.workspaces.sources[i]; source.GitHubID == githubID {
			source.FullName = fullName
		}
	}
	return nil
}

func (m *Memory) RepositoriesByUser(_ context.Context, userID int64) ([]Repository, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Repository{}
	for id := range m.userRepos[userID] {
		repo, _ := m.seenLocked(userID, m.repos[id])
		out = append(out, repo)
	}
	return out, nil
}

func (m *Memory) RepositoryByGitHubID(_ context.Context, userID, githubID int64) (Repository, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if repo := m.repoLocked(githubID); repo != nil {
		if seen, ok := m.seenLocked(userID, repo); ok {
			return seen, nil
		}
	}
	return Repository{}, ErrNotFound
}

func (m *Memory) SetRepositoryActive(_ context.Context, userID, githubID int64, active bool) (Repository, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if repo := m.repoLocked(githubID); repo != nil {
		if _, ok := m.seenLocked(userID, repo); ok {
			m.userRepos[userID][repo.ID] = choice{active: active}
			seen, _ := m.seenLocked(userID, repo)
			return seen, nil
		}
	}
	return Repository{}, ErrNotFound
}

func (m *Memory) SaveGitHubToken(_ context.Context, userID int64, ciphertext []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.userLivesLocked(userID) {
		return ErrNotFound
	}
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

func (m *Memory) UpdateGitHubToken(_ context.Context, userID int64, update func(ciphertext []byte) ([]byte, error)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	token, ok := m.tokens[userID]
	if !ok {
		return ErrNotFound
	}
	updated, err := update(token)
	if err == nil {
		m.tokens[userID] = updated
	}
	return err
}

func (m *Memory) AddAudit(_ context.Context, userID int64, action, subject string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, deleted := m.exit.accounts[userID]; deleted {
		return nil
	}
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
