package store

import (
	"context"
	"sort"
	"time"
)

func (m *Memory) RecordIgnoredJob(_ context.Context, job IgnoredJob, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ignoredJobs == nil {
		m.ignoredJobs = map[int64]*IgnoredJob{}
	}
	if existing, ok := m.ignoredJobs[job.GitHubJobID]; ok {
		existing.LastSeenAt = now
		existing.Occurrences++
		existing.JobName = job.JobName
		existing.Labels = job.Labels
		existing.Reason = job.Reason
		if job.UserID != nil {
			existing.UserID = job.UserID
		}
		return nil
	}
	created := job
	created.ID = m.id()
	created.FirstSeenAt = now
	created.LastSeenAt = now
	if created.Occurrences <= 0 {
		created.Occurrences = 1
	}
	m.ignoredJobs[created.GitHubJobID] = &created
	return nil
}

func (m *Memory) IgnoredJobsByUser(_ context.Context, userID int64, limit int) ([]IgnoredJob, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if limit <= 0 {
		limit = 10
	}
	out := []IgnoredJob{}
	for _, job := range m.ignoredJobs {
		if job.UserID == nil || *job.UserID != userID {
			continue
		}
		out = append(out, *job)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].LastSeenAt.Equal(out[j].LastSeenAt) {
			return out[i].LastSeenAt.After(out[j].LastSeenAt)
		}
		return out[i].ID > out[j].ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *Memory) PruneIgnoredJobs(_ context.Context, before time.Time) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var removed int64
	for id, job := range m.ignoredJobs {
		if job.LastSeenAt.Before(before) {
			delete(m.ignoredJobs, id)
			removed++
		}
	}
	return removed, nil
}

func (m *Memory) UserIDByInstallationGitHubID(_ context.Context, githubID int64) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, installation := range m.installations {
		if installation.GitHubID == githubID && installation.UserID != 0 {
			return installation.UserID, nil
		}
	}
	return 0, ErrNotFound
}
