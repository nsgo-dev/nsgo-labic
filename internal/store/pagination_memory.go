package store

import (
	"context"
	"sort"
)

func pageSlice[T any](items []T, limit, offset int) ([]T, int, error) {
	total := len(items)
	if limit <= 0 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	if offset >= total {
		return []T{}, total, nil
	}
	end := offset + limit
	if end > total {
		end = total
	}
	out := make([]T, end-offset)
	copy(out, items[offset:end])
	return out, total, nil
}

func (m *Memory) AgentsPageByUser(_ context.Context, userID int64, limit, offset int) ([]Agent, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	all := []Agent{}
	for _, row := range m.agents {
		if row.agent.UserID != userID || !row.agent.IsOpen() {
			continue
		}
		agent := row.agent
		if agent.GroupID != nil {
			if group, ok := m.agentGroups[*agent.GroupID]; ok {
				agent.GroupName = group.Name
			}
		}
		all = append(all, agent)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].ID > all[j].ID })
	return pageSlice(all, limit, offset)
}

func (m *Memory) JobsPageByUser(_ context.Context, userID int64, limit, offset int) ([]Job, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ids := make([]int64, 0, len(m.jobs))
	for id, job := range m.jobs {
		if job.UserID == userID {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] > ids[j] })
	all := make([]Job, 0, len(ids))
	for _, id := range ids {
		all = append(all, m.jobOut(m.jobs[id]))
	}
	return pageSlice(all, limit, offset)
}

func (m *Memory) ActiveJobsByUser(_ context.Context, userID int64) ([]Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	all := []Job{}
	for id, job := range m.jobs {
		if job.UserID != userID {
			continue
		}
		if job.State == JobAccepted || job.State == JobRunning {
			all = append(all, m.jobOut(m.jobs[id]))
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].ID < all[j].ID })
	return all, nil
}

func (m *Memory) AuditPageByUser(_ context.Context, userID int64, limit, offset int) ([]AuditEvent, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	all := []AuditEvent{}
	for i := len(m.audit) - 1; i >= 0; i-- {
		if m.audit[i].UserID == userID {
			all = append(all, m.audit[i])
		}
	}
	return pageSlice(all, limit, offset)
}

func (m *Memory) JobLedgerPage(_ context.Context, jobID int64, limit, offset int) ([]JobLedgerEntry, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	all := []JobLedgerEntry{}
	for _, entry := range m.jobLedger {
		if entry.JobID == jobID {
			all = append(all, entry)
		}
	}
	return pageSlice(all, limit, offset)
}
