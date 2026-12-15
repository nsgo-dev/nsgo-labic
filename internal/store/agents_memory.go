package store

import (
	"context"
	"sort"
	"strings"
	"time"
)

type agentRow struct {
	agent     Agent
	tokenHash string
}

type agentEnrollRow struct {
	token     AgentEnrollToken
	tokenHash string
}

func (m *Memory) CreateAgentEnrollToken(_ context.Context, userID int64, tokenHash string, expiresAt time.Time, source string) (AgentEnrollToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if source == "" {
		source = "user"
	}
	token := &agentEnrollRow{token: AgentEnrollToken{
		ID:        m.id(),
		UserID:    userID,
		ExpiresAt: expiresAt,
		CreatedAt: time.Now(),
		Source:    source,
	}, tokenHash: tokenHash}
	m.agentEnroll[token.token.ID] = token
	m.agentEnrollByHash[tokenHash] = token.token.ID
	return token.token, nil
}

func (m *Memory) CreateCloudEnrollToken(_ context.Context, userID, cloudAccountID int64, instanceName, tokenHash string, expiresAt time.Time) (AgentEnrollToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	accountID := cloudAccountID
	token := &agentEnrollRow{token: AgentEnrollToken{
		ID:             m.id(),
		UserID:         userID,
		ExpiresAt:      expiresAt,
		CreatedAt:      time.Now(),
		Source:         "cloud",
		CloudAccountID: &accountID,
		InstanceName:   instanceName,
	}, tokenHash: tokenHash}
	m.agentEnroll[token.token.ID] = token
	m.agentEnrollByHash[tokenHash] = token.token.ID
	return token.token, nil
}

func (m *Memory) CreateCloudAgentPlaceholder(_ context.Context, userID, cloudAccountID int64, instanceName, labels string, maxJobs int) (Agent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	accountID := cloudAccountID
	if maxJobs <= 0 {
		maxJobs = 1
	}
	agent := Agent{
		ID:             m.id(),
		UserID:         userID,
		Name:           instanceName,
		Labels:         labels,
		MaxJobs:        maxJobs,
		Source:         "cloud",
		CloudAccountID: &accountID,
		InstanceName:   instanceName,
		CreatedAt:      time.Now(),
	}
	m.agents[agent.ID] = &agentRow{agent: agent}
	return agent, nil
}

func (m *Memory) ClaimCloudAgent(_ context.Context, cloudAccountID int64, instanceName string, agent Agent, tokenHash string) (Agent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, row := range m.agents {
		if row.agent.Source != "cloud" || row.agent.CloudAccountID == nil ||
			*row.agent.CloudAccountID != cloudAccountID || row.agent.InstanceName != instanceName ||
			row.tokenHash != "" || !row.agent.IsOpen() {
			continue
		}
		id := row.agent.ID
		if agent.MaxJobs <= 0 {
			agent.MaxJobs = row.agent.MaxJobs
		}
		accountID := cloudAccountID
		agent.ID = id
		agent.UserID = row.agent.UserID
		agent.Source = "cloud"
		agent.CloudAccountID = &accountID
		agent.InstanceName = instanceName
		agent.ProvisionError = ""
		agent.CreatedAt = row.agent.CreatedAt
		row.agent = agent
		row.tokenHash = tokenHash
		m.agentsByToken[tokenHash] = id
		return agent, nil
	}
	return Agent{}, ErrNotFound
}

func (m *Memory) UnenrolledCloudAgents(_ context.Context, before time.Time) ([]Agent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Agent{}
	for _, row := range m.agents {
		if row.agent.Source != "cloud" || row.tokenHash != "" || !row.agent.IsOpen() ||
			row.agent.ProvisionError != "" || !row.agent.CreatedAt.Before(before) {
			continue
		}
		out = append(out, row.agent)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (m *Memory) SetAgentProvisionError(_ context.Context, id int64, message string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.agents[id]
	if !ok {
		return ErrNotFound
	}
	row.agent.ProvisionError = message
	return nil
}

func (m *Memory) SetAgentCleanupFailed(_ context.Context, id int64, failed bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.agents[id]
	if !ok {
		return ErrNotFound
	}
	row.agent.CleanupFailed = failed
	return nil
}

func (m *Memory) CloudAgentsByAccount(_ context.Context, cloudAccountID int64) ([]Agent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Agent{}
	for _, row := range m.agents {
		if row.agent.Source != "cloud" || row.agent.CloudAccountID == nil ||
			*row.agent.CloudAccountID != cloudAccountID || !row.agent.IsOpen() {
			continue
		}
		out = append(out, row.agent)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (m *Memory) CleanupAgentsByUser(_ context.Context, userID int64) ([]Agent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Agent{}
	for _, row := range m.agents {
		if row.agent.UserID == userID && row.agent.CleanupFailed {
			out = append(out, row.agent)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (m *Memory) ConsumeAgentEnrollToken(_ context.Context, tokenHash string, now time.Time) (AgentEnrollToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.agentEnrollByHash[tokenHash]
	if !ok {
		return AgentEnrollToken{}, ErrNotFound
	}
	token := m.agentEnroll[id]
	if token.token.UsedAt != nil {
		return AgentEnrollToken{}, ErrUsed
	}
	if !token.token.ExpiresAt.After(now) {
		return AgentEnrollToken{}, ErrExpired
	}
	usedAt := now
	token.token.UsedAt = &usedAt
	m.agentEnrollByHash[tokenHash] = id
	return token.token, nil
}

func (m *Memory) CreateAgent(_ context.Context, agent Agent, tokenHash string) (Agent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	agent.ID = m.id()
	agent.CreatedAt = time.Now()
	if agent.Source == "" {
		agent.Source = "user"
	}
	if agent.MaxJobs <= 0 {
		agent.MaxJobs = 1
	}
	if agent.GroupID != nil {
		group, ok := m.agentGroups[*agent.GroupID]
		if !ok || group.UserID != agent.UserID {
			return Agent{}, ErrNotFound
		}
		agent.GroupName = group.Name
	}
	row := &agentRow{agent: agent, tokenHash: tokenHash}
	m.agents[agent.ID] = row
	m.agentsByToken[tokenHash] = agent.ID
	return agent, nil
}

func (m *Memory) AgentByTokenHash(_ context.Context, tokenHash string) (Agent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.agentsByToken[tokenHash]
	if !ok {
		return Agent{}, ErrNotFound
	}
	row := m.agents[id]
	if !row.agent.IsOpen() {
		return Agent{}, ErrNotFound
	}
	return row.agent, nil
}

func (m *Memory) PlatformAgents(_ context.Context) ([]Agent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Agent{}
	for _, row := range m.agents {
		if row.agent.Source != "platform" || !row.agent.IsOpen() {
			continue
		}
		out = append(out, row.agent)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (m *Memory) AgentRecord(_ context.Context, id int64) (Agent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.agents[id]
	if !ok {
		return Agent{}, ErrNotFound
	}
	return row.agent, nil
}

func (m *Memory) AgentByID(_ context.Context, userID, id int64) (Agent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.agents[id]
	if !ok || row.agent.UserID != userID || !row.agent.IsOpen() {
		return Agent{}, ErrNotFound
	}
	return row.agent, nil
}

func (m *Memory) AgentsByUser(_ context.Context, userID int64) ([]Agent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Agent{}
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
		out = append(out, agent)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

func (m *Memory) RevokeAgent(_ context.Context, userID, id int64, now time.Time) (Agent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.agents[id]
	if !ok || row.agent.UserID != userID || !row.agent.IsOpen() {
		return Agent{}, ErrNotFound
	}
	row.agent.RevokedAt = &now
	return row.agent, nil
}

func (m *Memory) RecordAgentMetrics(_ context.Context, id int64, metrics AgentMetrics, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.agents[id]
	if !ok || !row.agent.IsOpen() {
		return ErrNotFound
	}
	row.agent.CPUPercent = metrics.CPUPercent
	row.agent.Load1 = metrics.Load1
	row.agent.MemoryUsedBytes = metrics.MemoryUsedBytes
	row.agent.DiskUsedBytes = metrics.DiskUsedBytes
	metricsAt := now
	lastSeen := now
	row.agent.MetricsAt = &metricsAt
	row.agent.LastSeenAt = &lastSeen
	return nil
}

func (m *Memory) UpdateAgentCapabilities(_ context.Context, id int64, labels string, maxJobs int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.agents[id]
	if !ok || !row.agent.IsOpen() {
		return ErrNotFound
	}
	row.agent.Labels = labels
	row.agent.MaxJobs = maxJobs
	return nil
}

func (m *Memory) UpsertAgentRunner(_ context.Context, agentID int64, runnerName, repository, labels, state string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.agents[agentID]
	if !ok || !row.agent.IsOpen() {
		return ErrNotFound
	}
	if m.agentRunners == nil {
		m.agentRunners = map[string]*AgentRunner{}
	}
	m.agentRunners[runnerName] = &AgentRunner{
		AgentID: agentID, AgentName: row.agent.Name, RunnerName: runnerName,
		Repository: repository, Labels: labels, State: state, UpdatedAt: time.Now(),
	}
	return nil
}

func (m *Memory) AgentRunnersByAgent(_ context.Context, agentID int64) ([]AgentRunner, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []AgentRunner{}
	for _, runner := range m.agentRunners {
		if runner.AgentID != agentID {
			continue
		}
		copied := *runner
		if agent, ok := m.agents[runner.AgentID]; ok {
			copied.AgentName = agent.agent.Name
		}
		out = append(out, copied)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RunnerName < out[j].RunnerName })
	return out, nil
}

func (m *Memory) AgentRunner(_ context.Context, agentID int64, runnerName string) (AgentRunner, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	runner, ok := m.agentRunners[runnerName]
	if !ok || runner.AgentID != agentID {
		return AgentRunner{}, ErrNotFound
	}
	copied := *runner
	if agent, ok := m.agents[runner.AgentID]; ok {
		copied.AgentName = agent.agent.Name
	}
	return copied, nil
}

func (m *Memory) SetAgentRunnerRemoval(_ context.Context, agentID int64, runnerName, state, errMsg string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	runner, ok := m.agentRunners[runnerName]
	if !ok || runner.AgentID != agentID {
		return ErrNotFound
	}
	runner.RemovalState = state
	runner.RemovalError = errMsg
	if state == "removed" {
		t := now
		runner.RemovedAt = &t
	}
	runner.UpdatedAt = now
	return nil
}

func (m *Memory) AgentRunnersPendingRemovalByUser(_ context.Context, userID int64) ([]AgentRunner, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []AgentRunner{}
	for _, runner := range m.agentRunners {
		if runner.RemovalState == "" || runner.RemovalState == "removed" {
			continue
		}
		agent, ok := m.agents[runner.AgentID]
		if !ok || agent.agent.UserID != userID {
			continue
		}
		copied := *runner
		copied.AgentName = agent.agent.Name
		out = append(out, copied)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RunnerName < out[j].RunnerName })
	return out, nil
}

func (m *Memory) AgentRunnersByUser(_ context.Context, userID int64) ([]AgentRunner, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []AgentRunner{}
	for _, runner := range m.agentRunners {
		agent, ok := m.agents[runner.AgentID]
		if !ok || agent.agent.UserID != userID || !agent.agent.IsOpen() {
			continue
		}
		out = append(out, *runner)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RunnerName < out[j].RunnerName })
	return out, nil
}

func (m *Memory) AgentIDByRunnerName(_ context.Context, runnerName string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	runner, ok := m.agentRunners[runnerName]
	if !ok {
		return 0, ErrNotFound
	}
	agent, ok := m.agents[runner.AgentID]
	if !ok || !agent.agent.IsOpen() {
		return 0, ErrNotFound
	}
	return runner.AgentID, nil
}

func (m *Memory) RecordRunnerEvent(_ context.Context, event RunnerEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	event.ID = m.id()
	event.CreatedAt = time.Now()
	m.runnerEvents = append(m.runnerEvents, event)
	return nil
}

func (m *Memory) RunnerEventsByUser(_ context.Context, userID int64, limit int) ([]RunnerEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if limit <= 0 {
		limit = 50
	}
	out := []RunnerEvent{}
	for i := len(m.runnerEvents) - 1; i >= 0 && len(out) < limit; i-- {
		if m.runnerEvents[i].UserID == userID {
			out = append(out, m.runnerEvents[i])
		}
	}
	return out, nil
}

func (m *Memory) AgentActiveJobs(_ context.Context, agentID int64) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	count := 0
	for _, job := range m.jobs {
		if job.AgentID != nil && *job.AgentID == agentID &&
			(job.State == JobAccepted || job.State == JobRunning) {
			count++
		}
	}
	return count, nil
}

func (m *Memory) AssignAgentGroup(_ context.Context, userID, id int64, groupID *int64) (Agent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row, ok := m.agents[id]
	if !ok || row.agent.UserID != userID || !row.agent.IsOpen() {
		return Agent{}, ErrNotFound
	}
	groupName := ""
	if groupID != nil {
		group, ok := m.agentGroups[*groupID]
		if !ok || group.UserID != userID {
			return Agent{}, ErrNotFound
		}
		groupCopy := group.ID
		row.agent.GroupID = &groupCopy
		groupName = group.Name
	} else {
		row.agent.GroupID = nil
	}
	row.agent.GroupName = groupName
	return row.agent, nil
}

func (m *Memory) CreateAgentGroup(_ context.Context, userID int64, name string) (AgentGroup, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, group := range m.agentGroups {
		if group.UserID == userID && strings.EqualFold(group.Name, name) {
			return AgentGroup{}, ErrConflict
		}
	}
	group := &AgentGroup{ID: m.id(), UserID: userID, Name: name, CreatedAt: time.Now()}
	m.agentGroups[group.ID] = group
	return *group, nil
}

func (m *Memory) AgentGroupsByUser(_ context.Context, userID int64) ([]AgentGroup, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []AgentGroup{}
	for _, group := range m.agentGroups {
		if group.UserID == userID {
			out = append(out, *group)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
