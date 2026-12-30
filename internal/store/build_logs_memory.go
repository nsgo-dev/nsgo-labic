package store

import (
	"context"
	"slices"
	"time"
)

// memoryFailure is the part of a build's log that shows why it failed.
type memoryFailure struct{ from, to int64 }

func (m *Memory) BuildLogState(_ context.Context, buildID, afterID int64) (BuildStatus, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	at := slices.IndexFunc(m.builds.builds, func(b *buildRow) bool { return b.ID == buildID })
	if at < 0 {
		return "", false, ErrNotFound
	}
	more := slices.ContainsFunc(m.builds.logs[buildID], func(line BuildLogLine) bool { return line.ID > afterID })
	return m.builds.builds[at].Status, more, nil
}

func (m *Memory) logLines(buildID int64, match func(BuildLogLine) bool) []BuildLogLine {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []BuildLogLine{}
	for _, line := range m.builds.logs[buildID] {
		if match(line) {
			out = append(out, line)
		}
	}
	return out
}

func (m *Memory) BuildLogsBefore(_ context.Context, buildID, beforeID int64, limit int) ([]BuildLogLine, error) {
	lines := m.logLines(buildID, func(line BuildLogLine) bool { return beforeID == 0 || line.ID < beforeID })
	return lines[max(len(lines)-limit, 0):], nil
}

func (m *Memory) SetBuildFailure(_ context.Context, buildID, fromID, toID int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.builds.failures == nil {
		m.builds.failures = map[int64]memoryFailure{}
	}
	m.builds.failures[buildID] = memoryFailure{fromID, toID}
	return nil
}

func (m *Memory) BuildFailureLines(_ context.Context, buildID int64) ([]BuildLogLine, error) {
	return m.logLines(buildID, func(line BuildLogLine) bool {
		part := m.builds.failures[buildID]
		return line.ID >= part.from && line.ID <= part.to
	}), nil
}

func (m *Memory) BuildMinutesSince(_ context.Context, since time.Time) (int64, error) {
	minutes := int64(0)
	for _, b := range m.selectBuilds(func(b Build) bool { return !b.CreatedAt.Before(since) }) {
		minutes += b.BilledMinutes
	}
	return minutes, nil
}
