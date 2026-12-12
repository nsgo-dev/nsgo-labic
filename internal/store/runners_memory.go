package store

import (
	"context"
	"time"
)

func (m *Memory) runnerOut(r *runnerRow) Runner {
	out := Runner{
		ID:           r.runner.ID,
		UserID:       r.runner.UserID,
		RepositoryID: r.runner.RepositoryID,
		Label:        r.runner.Label,
		State:        r.runner.State,
		CreatedAt:    r.runner.CreatedAt,
		ExpiresAt:    r.runner.ExpiresAt,
		EnrolledAt:   r.runner.EnrolledAt,
		LastSeenAt:   r.runner.LastSeenAt,
		FinishedAt:   r.runner.FinishedAt,
		RevokedAt:    r.runner.RevokedAt,
		MachineID:    r.runner.MachineID,

		ComputeSource:    r.runner.ComputeSource,
		OS:               r.runner.OS,
		CreditsPerMinute: r.runner.CreditsPerMinute,
		BilledMinutes:    r.runner.BilledMinutes,
		BilledCredits:    r.runner.BilledCredits,
	}
	if r.runner.MachineID != nil {
		if machine, ok := m.machines[*r.runner.MachineID]; ok {
			out.MachineName = machine.Name
		}
	}
	if repo, ok := m.repos[r.runner.RepositoryID]; ok {
		out.RepositoryFullName = repo.FullName
		if inst, ok := m.installations[repo.InstallationID]; ok {
			out.InstallationGitHubID = inst.GitHubID
		}
	}
	return out
}

func (m *Memory) CreateRunner(_ context.Context, userID, repositoryID int64, machineID *int64, tokenHash, label string, expiresAt time.Time, computeSource, os string, creditsPerMinute int64) (Runner, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row := &runnerRow{runner: Runner{
		ID:               m.id(),
		UserID:           userID,
		RepositoryID:     repositoryID,
		MachineID:        machineID,
		Label:            label,
		State:            RunnerPending,
		ComputeSource:    computeSource,
		OS:               os,
		CreditsPerMinute: creditsPerMinute,
		CreatedAt:        time.Now(),
		ExpiresAt:        expiresAt,
	}, tokenHash: tokenHash}
	m.runners[row.runner.ID] = row
	m.runnersByToken[tokenHash] = row.runner.ID
	return m.runnerOut(row), nil
}

func (m *Memory) RunnerByTokenHash(_ context.Context, tokenHash string) (Runner, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.runnersByToken[tokenHash]
	if !ok {
		return Runner{}, ErrNotFound
	}
	return m.runnerOut(m.runners[id]), nil
}

func (m *Memory) EnrollRunner(_ context.Context, tokenHash, agentTokenHash string, now time.Time) (Runner, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.runnersByToken[tokenHash]
	if !ok {
		return Runner{}, ErrNotFound
	}
	row := m.runners[id]
	if row.runner.State != RunnerPending || !row.runner.ExpiresAt.After(now) {
		return Runner{}, ErrNotFound
	}
	row.runner.State = RunnerEnrolled
	row.runner.EnrolledAt = &now
	row.runner.LastSeenAt = &now
	row.agentTokenHash = agentTokenHash
	m.runnersByAgent[agentTokenHash] = id
	return m.runnerOut(row), nil
}

func (m *Memory) RunnerByID(_ context.Context, userID, id int64) (Runner, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.runners[id]
	if !ok || row.runner.UserID != userID {
		return Runner{}, ErrNotFound
	}
	return m.runnerOut(row), nil
}

func (m *Memory) RunnersByUser(_ context.Context, userID int64) ([]Runner, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Runner{}
	for _, row := range m.runners {
		if row.runner.UserID == userID {
			out = append(out, m.runnerOut(row))
		}
	}
	return out, nil
}

func (m *Memory) Heartbeat(_ context.Context, runnerID int64, agentTokenHash string, next RunnerState, now time.Time) (Runner, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.runners[runnerID]
	if !ok || row.agentTokenHash != agentTokenHash {
		return Runner{}, false, ErrNotFound
	}
	if !CanTransition(row.runner.State, next) {
		return Runner{}, false, ErrNotFound
	}
	changed := row.runner.State != next
	row.runner.State = next
	row.runner.LastSeenAt = &now
	if next == RunnerCompleted || next == RunnerFailed {
		row.runner.FinishedAt = &now
	}
	return m.runnerOut(row), changed, nil
}

func (m *Memory) RevokeRunner(_ context.Context, userID, id int64, now time.Time) (Runner, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.runners[id]
	if !ok || row.runner.UserID != userID || !row.runner.IsOpen() {
		return Runner{}, ErrNotFound
	}
	row.runner.State = RunnerRevoked
	row.runner.RevokedAt = &now
	return m.runnerOut(row), nil
}

func (m *Memory) ReleaseRunner(_ context.Context, id int64, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.runners[id]
	if !ok || row.runner.State != RunnerEnrolled {
		return nil
	}
	if row.agentTokenHash != "" {
		delete(m.runnersByAgent, row.agentTokenHash)
	}
	row.agentTokenHash = ""
	row.runner.State = RunnerPending
	row.runner.EnrolledAt = nil
	row.runner.LastSeenAt = nil
	return nil
}

func (m *Memory) ExpireRunners(_ context.Context, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, row := range m.runners {
		if row.runner.State == RunnerPending && !row.runner.ExpiresAt.After(now) {
			row.runner.State = RunnerExpired
		}
	}
	return nil
}

func (m *Memory) ActiveRunnerCount(_ context.Context, userID int64) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	count := 0
	for _, row := range m.runners {
		if row.runner.UserID == userID && row.runner.IsOpen() {
			count++
		}
	}
	return count, nil
}

func (m *Memory) RecordRunnerBilling(_ context.Context, runnerID, minutes, credits int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.runners[runnerID]
	if !ok {
		return ErrNotFound
	}
	row.runner.BilledMinutes = minutes
	row.runner.BilledCredits = credits
	return nil
}
