package store

import (
	"context"
	"fmt"
	"sort"
	"time"
)

func jobLogKey(agentID int64, runnerName, logFile string, startOffset int64, lineNo int) string {
	return fmt.Sprintf("%d|%s|%s|%d|%d", agentID, runnerName, logFile, startOffset, lineNo)
}

func (m *Memory) AppendJobLogs(_ context.Context, jobID, agentID int64, runnerName, logFile string, startOffset int64, lines []string, now time.Time) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	inserted := 0
	for i, text := range lines {
		key := jobLogKey(agentID, runnerName, logFile, startOffset, i)
		if m.jobLogKeys[key] {
			continue
		}
		m.jobLogKeys[key] = true
		m.jobLogs = append(m.jobLogs, JobLogLine{
			ID: m.id(), JobID: jobID, AgentID: agentID, RunnerName: runnerName,
			LogFile: logFile, StartOffset: startOffset, LineNo: i, Text: text, CreatedAt: now,
		})
		inserted++
	}
	return inserted, nil
}

func (m *Memory) LatestJobByRunnerName(_ context.Context, agentID int64, runnerName string) (Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var selected *Job
	for _, job := range m.jobs {
		if job.AgentID == nil || *job.AgentID != agentID || job.RunnerName != runnerName {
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

func (m *Memory) jobLogsFor(jobID int64) []JobLogLine {
	out := []JobLogLine{}
	for _, line := range m.jobLogs {
		if line.JobID == jobID {
			out = append(out, line)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (m *Memory) JobLogTail(_ context.Context, jobID int64, limit int) ([]JobLogLine, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if limit <= 0 {
		limit = 200
	}
	all := m.jobLogsFor(jobID)
	if len(all) > limit {
		all = all[len(all)-limit:]
	}
	return all, nil
}

func (m *Memory) JobLogsAfter(_ context.Context, jobID, afterID int64, limit int) ([]JobLogLine, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if limit <= 0 {
		limit = 500
	}
	out := []JobLogLine{}
	for _, line := range m.jobLogsFor(jobID) {
		if line.ID <= afterID {
			continue
		}
		out = append(out, line)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (m *Memory) TrimJobLogs(_ context.Context, jobID int64, maxLines int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if maxLines <= 0 {
		return nil
	}
	all := m.jobLogsFor(jobID)
	if len(all) <= maxLines {
		return nil
	}
	keep := map[int64]bool{}
	for _, line := range all[len(all)-maxLines:] {
		keep[line.ID] = true
	}
	filtered := m.jobLogs[:0]
	for _, line := range m.jobLogs {
		if line.JobID == jobID && !keep[line.ID] {
			continue
		}
		filtered = append(filtered, line)
	}
	m.jobLogs = filtered
	return nil
}

func (m *Memory) PruneJobLogs(_ context.Context, before time.Time) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	filtered := m.jobLogs[:0]
	var removed int64
	for _, line := range m.jobLogs {
		if line.CreatedAt.Before(before) {
			removed++
			continue
		}
		filtered = append(filtered, line)
	}
	m.jobLogs = filtered
	return removed, nil
}
