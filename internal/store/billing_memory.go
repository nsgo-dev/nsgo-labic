package store

import (
	"context"
	"time"
)

func (m *Memory) Balance(_ context.Context, userID int64) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.balances[userID], nil
}

// ReservedPlatformCredits returns one minute of credits for each in-flight
// (accepted or running) platform job owned by the user. Jobs whose agent no
// longer exists are ignored.
func (m *Memory) ReservedPlatformCredits(_ context.Context, userID int64, rateForOS func(string) (int64, bool)) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var reserved int64
	for _, job := range m.jobs {
		if job.UserID != userID || job.AgentID == nil {
			continue
		}
		if job.State != JobAccepted && job.State != JobRunning {
			continue
		}
		row, ok := m.agents[*job.AgentID]
		if !ok || row.agent.Source != "platform" {
			continue
		}
		reserved += reservationRate(rateForOS, row.agent.OS)
	}
	return reserved, nil
}

func (m *Memory) AddCredits(_ context.Context, userID int64, deltaCredits int64, os string, minutes, creditsPerMinute int64, reason string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.balances[userID] += deltaCredits
	m.ledger = append(m.ledger, LedgerEntry{
		ID:               m.id(),
		UserID:           userID,
		DeltaCredits:     deltaCredits,
		OS:               os,
		Minutes:          minutes,
		CreditsPerMinute: creditsPerMinute,
		Reason:           reason,
		CreatedAt:        time.Now(),
	})
	return nil
}

// ChargeJobUsage records one meter of platform job time. It is idempotent per
// job: a second call does nothing and returns false.
func (m *Memory) ChargeJobUsage(_ context.Context, jobID, userID, deltaCredits, minutes, creditsPerMinute int64, osName string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[jobID]
	if !ok || job.UserID != userID || job.BilledMinutes != 0 || !job.State.Terminal() {
		return false, nil
	}
	job.BilledMinutes = minutes
	job.BilledCredits = deltaCredits
	m.balances[userID] += deltaCredits
	id := jobID
	m.ledger = append(m.ledger, LedgerEntry{
		ID:               m.id(),
		UserID:           userID,
		DeltaCredits:     deltaCredits,
		OS:               osName,
		Minutes:          minutes,
		CreditsPerMinute: creditsPerMinute,
		Reason:           "job time",
		JobID:            &id,
		CreatedAt:        time.Now(),
	})
	return true, nil
}

func (m *Memory) Ledger(_ context.Context, userID int64, limit int) ([]LedgerEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []LedgerEntry{}
	for i := len(m.ledger) - 1; i >= 0 && len(out) < limit; i-- {
		if m.ledger[i].UserID == userID {
			out = append(out, m.ledger[i])
		}
	}
	return out, nil
}

func (m *Memory) UserByLogin(_ context.Context, login string) (User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, user := range m.users {
		if user.Login == login && m.userLivesLocked(user.ID) {
			return *user, nil
		}
	}
	return User{}, ErrNotFound
}
