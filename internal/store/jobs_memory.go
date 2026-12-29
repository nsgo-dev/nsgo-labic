package store

import (
	"context"
	"sort"
	"time"
)

func (m *Memory) jobOut(job *Job) Job {
	out := *job
	if repo, ok := m.repos[job.RepositoryID]; ok {
		out.RepositoryFullName = repo.FullName
	}
	if job.AgentID != nil {
		if agent, ok := m.agents[*job.AgentID]; ok {
			out.AgentName = agent.agent.Name
		}
	}
	for _, entry := range m.jobLedger {
		if entry.JobID == job.ID {
			out.LedgerCount++
			out.LastLedger = entry.Event
		}
	}
	return out
}

func (m *Memory) RepositoryOwner(_ context.Context, fullName string, installationGitHubID int64) (Repository, int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, repo := range m.repos {
		if repo.FullName != fullName {
			continue
		}
		inst, ok := m.installations[repo.InstallationID]
		if !ok || inst.GitHubID != installationGitHubID {
			continue
		}
		if seen, ok := m.seenLocked(inst.UserID, repo); ok {
			return seen, inst.UserID, nil
		}
	}
	return Repository{}, 0, ErrNotFound
}

func (m *Memory) RepositoryForUser(_ context.Context, userID int64, fullName string) (Repository, int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, repo := range m.repos {
		if repo.FullName != fullName {
			continue
		}
		inst, ok := m.installations[repo.InstallationID]
		if !ok || inst.UserID != userID {
			continue
		}
		if seen, ok := m.seenLocked(userID, repo); ok {
			return seen, inst.GitHubID, nil
		}
	}
	return Repository{}, 0, ErrNotFound
}

func (m *Memory) RepositoryDispatch(_ context.Context, fullName string) (Repository, int64, int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var found Repository
	var installation *Installation
	for _, repo := range m.repos {
		inst, ok := m.installations[repo.InstallationID]
		if !ok || repo.FullName != fullName {
			continue
		}
		seen, ok := m.seenLocked(inst.UserID, repo)
		if ok || installation == nil {
			found, installation = seen, inst
		}
		if ok {
			break
		}
	}
	if installation == nil {
		return Repository{}, 0, 0, ErrNotFound
	}
	return found, installation.UserID, installation.GitHubID, nil
}

func (m *Memory) PendingJobUserIDs(_ context.Context) ([]int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	seen := map[int64]bool{}
	out := []int64{}
	for _, job := range m.jobs {
		if job.State == JobPending && !seen[job.UserID] {
			seen[job.UserID] = true
			out = append(out, job.UserID)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}

func (m *Memory) JobRecord(_ context.Context, id int64) (Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[id]
	if !ok {
		return Job{}, ErrNotFound
	}
	return m.jobOut(job), nil
}

func (m *Memory) JobByRunnerName(_ context.Context, runnerName string) (Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var selected *Job
	for _, job := range m.jobs {
		if job.RunnerName != runnerName || (job.State != JobAccepted && job.State != JobRunning) {
			continue
		}
		if selected == nil || job.ID > selected.ID {
			selected = job
		}
	}
	if selected == nil {
		return Job{}, ErrNotFound
	}
	return m.jobOut(selected), nil
}

func (m *Memory) UpsertJob(_ context.Context, job Job, now time.Time) (Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if id, ok := m.jobsByGitHub[job.GitHubJobID]; ok {
		existing := m.jobs[id]
		existing.RunID = job.RunID
		existing.WorkflowName = job.WorkflowName
		existing.JobName = job.JobName
		existing.Labels = job.Labels
		existing.RunnerClass = job.RunnerClass
		existing.UpdatedAt = now
		return m.jobOut(existing), nil
	}
	created := &Job{
		ID:                   m.id(),
		GitHubJobID:          job.GitHubJobID,
		RunID:                job.RunID,
		UserID:               job.UserID,
		RepositoryID:         job.RepositoryID,
		InstallationGitHubID: job.InstallationGitHubID,
		WorkflowName:         job.WorkflowName,
		JobName:              job.JobName,
		Labels:               job.Labels,
		RunnerClass:          job.RunnerClass,
		State:                JobPending,
		CreatedAt:            now,
		UpdatedAt:            now,
	}
	m.jobs[created.ID] = created
	m.jobsByGitHub[created.GitHubJobID] = created.ID
	return m.jobOut(created), nil
}

func (m *Memory) JobByGitHubID(_ context.Context, githubJobID int64) (Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.jobsByGitHub[githubJobID]
	if !ok {
		return Job{}, ErrNotFound
	}
	return m.jobOut(m.jobs[id]), nil
}

func (m *Memory) JobByID(_ context.Context, userID, id int64) (Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[id]
	if !ok || job.UserID != userID {
		return Job{}, ErrNotFound
	}
	return m.jobOut(job), nil
}

func (m *Memory) JobsByUser(_ context.Context, userID int64, limit int) ([]Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if limit <= 0 {
		limit = 50
	}
	ids := make([]int64, 0, len(m.jobs))
	for id, job := range m.jobs {
		if job.UserID == userID {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] > ids[j] })
	out := []Job{}
	for _, id := range ids {
		if len(out) >= limit {
			break
		}
		out = append(out, m.jobOut(m.jobs[id]))
	}
	return out, nil
}

func (m *Memory) PendingJobs(_ context.Context, userID int64) ([]Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ids := make([]int64, 0, len(m.jobs))
	for id, job := range m.jobs {
		if job.UserID == userID && job.State == JobPending {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	out := []Job{}
	for _, id := range ids {
		out = append(out, m.jobOut(m.jobs[id]))
	}
	return out, nil
}

func (m *Memory) AcceptJob(_ context.Context, id, agentID int64, now time.Time) (Job, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[id]
	if !ok || job.State != JobPending || job.AgentID != nil {
		return Job{}, false, nil
	}
	job.State = JobAccepted
	job.AgentID = &agentID
	job.AcceptedAt = &now
	job.UpdatedAt = now
	return m.jobOut(job), true, nil
}

func (m *Memory) ReleaseJobIfAccepted(_ context.Context, id int64, now time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[id]
	if !ok || job.State != JobAccepted {
		return false, nil
	}
	job.State = JobPending
	job.AgentID = nil
	job.AcceptedAt = nil
	job.RunnerName = ""
	job.UpdatedAt = now
	return true, nil
}

func (m *Memory) SetJobAgent(_ context.Context, id, agentID int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[id]
	if !ok {
		return ErrNotFound
	}
	if job.AgentID == nil {
		job.AgentID = &agentID
		job.UpdatedAt = time.Now()
	}
	return nil
}

func (m *Memory) SetJobRunner(_ context.Context, id int64, runnerName string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[id]
	if !ok {
		return ErrNotFound
	}
	job.RunnerName = runnerName
	job.UpdatedAt = time.Now()
	return nil
}

func (m *Memory) StartJob(_ context.Context, githubJobID int64, runnerName string, now time.Time) (Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.jobsByGitHub[githubJobID]
	if !ok {
		return Job{}, ErrNotFound
	}
	job := m.jobs[id]
	if job.State.Terminal() {
		return Job{}, ErrNotFound
	}
	job.State = JobRunning
	if runnerName != "" {
		job.RunnerName = runnerName
	}
	if job.StartedAt == nil {
		job.StartedAt = &now
	}
	job.UpdatedAt = now
	return m.jobOut(job), nil
}

func (m *Memory) FinishJob(_ context.Context, githubJobID int64, state JobState, conclusion string, now time.Time) (Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.jobsByGitHub[githubJobID]
	if !ok {
		return Job{}, ErrNotFound
	}
	job := m.jobs[id]
	job.State = state
	job.Conclusion = conclusion
	if job.FinishedAt == nil {
		job.FinishedAt = &now
	}
	job.UpdatedAt = now
	return m.jobOut(job), nil
}

func (m *Memory) StaleJobs(_ context.Context, before time.Time, limit int) ([]Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if limit <= 0 {
		limit = 100
	}
	ids := []int64{}
	for id, job := range m.jobs {
		if job.RunnerClass != "" || job.State != JobAccepted && job.State != JobRunning {
			continue
		}
		start := job.StartedAt
		if start == nil {
			start = job.AcceptedAt
		}
		if start == nil || !start.Before(before) {
			continue
		}
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	if len(ids) > limit {
		ids = ids[:limit]
	}
	out := make([]Job, 0, len(ids))
	for _, id := range ids {
		out = append(out, m.jobOut(m.jobs[id]))
	}
	return out, nil
}

func (m *Memory) FailAgentJobs(_ context.Context, agentID int64, now time.Time) ([]int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ids := []int64{}
	for id, job := range m.jobs {
		if job.AgentID == nil || *job.AgentID != agentID {
			continue
		}
		if job.State == JobAccepted || job.State == JobRunning {
			job.State = JobFailed
			job.Conclusion = "agent_revoked"
			job.FinishedAt = &now
			job.UpdatedAt = now
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func (m *Memory) AddJobLedger(_ context.Context, entry JobLedgerEntry) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if entry.EventKey != "" {
		for _, existing := range m.jobLedger {
			if existing.AgentID == entry.AgentID && existing.EventKey == entry.EventKey {
				return false, nil
			}
		}
	}
	entry.ID = m.id()
	entry.CreatedAt = time.Now()
	m.jobLedger = append(m.jobLedger, entry)
	return true, nil
}

func (m *Memory) JobLedger(_ context.Context, jobID int64) ([]JobLedgerEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []JobLedgerEntry{}
	for _, entry := range m.jobLedger {
		if entry.JobID == jobID {
			out = append(out, entry)
		}
	}
	return out, nil
}

func (m *Memory) HasWebhookDelivery(_ context.Context, deliveryID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.webhookDeliveries[deliveryID]
	return ok, nil
}

func (m *Memory) InsertWebhookDelivery(_ context.Context, deliveryID, _ string, now time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.webhookDeliveries[deliveryID]; ok {
		return false, nil
	}
	m.webhookDeliveries[deliveryID] = now
	return true, nil
}

func (m *Memory) PruneWebhookDeliveries(_ context.Context, before time.Time) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var removed int64
	for id, received := range m.webhookDeliveries {
		if received.Before(before) {
			delete(m.webhookDeliveries, id)
			removed++
		}
	}
	return removed, nil
}
