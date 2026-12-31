package store

import (
	"context"
	"slices"
	"time"
)

func (m *Memory) buildQueueLocked(os string, pool BuildPool, workspaceID int64) BuildQueue {
	var queue BuildQueue
	running, waiting := map[int64]int{}, map[int64][]WaitingBuild{}
	for _, b := range m.builds.builds {
		switch {
		case b.Status == BuildLaunching || b.Status == BuildRunning:
			running[b.WorkspaceID]++
			if b.Pool == PoolPlatform && b.HostID != 0 && b.HostOS == os {
				queue.Machines++
			}
		case b.Status == BuildQueued && b.HostOS == os && b.Pool == pool && (workspaceID == 0 || b.WorkspaceID == workspaceID):
			waiting[b.WorkspaceID] = append(waiting[b.WorkspaceID], WaitingBuild{ID: b.ID, MaxMinutes: b.MaxMinutes, NotBefore: b.NotBefore})
		}
	}
	if os == OSLinux {
		for _, machine := range m.builds.machines {
			if machine.DeletedAt == nil {
				queue.Machines++
			}
		}
	}
	for id, builds := range waiting {
		if w := m.liveWorkspaceLocked(id); w != nil {
			queue.Workspaces = append(queue.Workspaces, WaitingWorkspace{Workspace: *w, Running: running[id], LastLaunch: m.builds.lastLaunch[id], Builds: builds})
		}
	}
	slices.SortFunc(queue.Workspaces, func(a, b WaitingWorkspace) int { return int(a.ID - b.ID) })
	return queue
}

func (m *Memory) BuildQueue(_ context.Context, os string, pool BuildPool, workspaceID int64) (BuildQueue, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.buildQueueLocked(os, pool, workspaceID), nil
}

func (m *Memory) launchLocked(workspaceID, hostID int64, os string, pool BuildPool, l Launch, now time.Time) (Build, error) {
	if m.builds.pause.Reason != "" {
		return Build{}, ErrNotFound
	}
	queue := m.buildQueueLocked(os, pool, workspaceID)
	candidates := queue.ready(l, pool, now)
	if hostID == 0 && hasBudget(candidates) {
		candidates = withinBudget(candidates, m.machineUseLocked(now).Reserved, now)
	}
	next, ok := first(candidates)
	if !ok {
		return Build{}, ErrNotFound
	}
	at := slices.IndexFunc(m.builds.builds, func(b *buildRow) bool { return b.ID == next.build.ID })
	b := m.builds.builds[at]
	b.Status, b.launchHash, b.LaunchedAt, b.HostID = BuildLaunching, l.TokenHash, &now, hostID
	b.RunnerID = buildRunnerID(b.ID, l.RunnerSuffix)
	if m.builds.lastLaunch == nil {
		m.builds.lastLaunch = map[int64]time.Time{}
	}
	m.builds.lastLaunch[b.WorkspaceID] = now
	if hostID == 0 {
		m.builds.machines = append(m.builds.machines, &BuildMachine{Name: b.RunnerID, BuildID: b.ID, CreatedAt: now})
	}
	return b.Build, nil
}

func (m *Memory) LaunchNextBuild(_ context.Context, workspaceID int64, l Launch, now time.Time) (Build, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.launchLocked(workspaceID, 0, OSLinux, PoolPlatform, l, now)
}

func (m *Memory) LaunchHostBuild(_ context.Context, workspaceID int64, host BuildHost, l Launch, now time.Time) (Build, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if workspaceID == 0 {
		workspaceID = host.WorkspaceID
	}
	if host.WorkspaceID != 0 && host.WorkspaceID != workspaceID {
		return Build{}, ErrNotFound
	}
	return m.launchLocked(workspaceID, host.ID, host.OS, host.Pool(), l, now)
}
