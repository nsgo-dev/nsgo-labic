package store

import (
	"context"
	"slices"
	"time"
)

type downloadKey struct {
	workspaceID int64
	month       time.Time
}

func (m *Memory) packageUsageLocked(workspaceID int64, periodStart time.Time) PackageUsage {
	u := m.builds.downloads[downloadKey{workspaceID, periodStart}]
	for _, b := range m.builds.builds {
		if b.WorkspaceID != workspaceID {
			continue
		}
		for _, a := range m.builds.artifacts {
			if a.BuildID == b.ID && (!a.Pending || b.Status == BuildRunning) {
				u.Stored += a.Size
			}
		}
	}
	return u
}

func (m *Memory) PackageUsage(_ context.Context, workspaceID int64, periodStart time.Time) (PackageUsage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.packageUsageLocked(workspaceID, periodStart), nil
}

func (m *Memory) AddPackageDownload(_ context.Context, workspaceID int64, periodStart time.Time, served, linked int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.builds.downloads == nil {
		m.builds.downloads = map[downloadKey]PackageUsage{}
	}
	key := downloadKey{workspaceID, periodStart}
	u := m.builds.downloads[key]
	u.Served += served
	u.Linked += linked
	m.builds.downloads[key] = u
	return nil
}

func (m *Memory) machineUseLocked(now time.Time) MachineUse {
	var use MachineUse
	day, month := dayStart(now), MonthStart(now)
	for _, machine := range slices.Concat(m.builds.machines, m.exit.machines) {
		if machine.LaunchedAt == nil && machine.DeletedAt != nil {
			continue
		}
		used, reserved := now, now
		if machine.DeletedAt != nil {
			used, reserved = *machine.DeletedAt, *machine.DeletedAt
		} else {
			for _, b := range m.builds.builds {
				if b.ID == machine.BuildID {
					reserved = later(now, machine.CreatedAt.Add(time.Duration(b.MaxMinutes)*time.Minute+MachineGrace))
				}
			}
		}
		use.Used.Day += overlap(machine.CreatedAt, used, day, day.AddDate(0, 0, 1))
		use.Used.Month += overlap(machine.CreatedAt, used, month, month.AddDate(0, 1, 0))
		use.Reserved.Day += overlap(machine.CreatedAt, reserved, day, day.AddDate(0, 0, 1))
		use.Reserved.Month += overlap(machine.CreatedAt, reserved, month, month.AddDate(0, 1, 0))
	}
	return use
}

// overlap returns how much of the time from start to end is in the period.
func overlap(start, end, periodStart, periodEnd time.Time) time.Duration {
	if end.After(periodEnd) {
		end = periodEnd
	}
	return max(end.Sub(later(start, periodStart)), 0)
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func (m *Memory) MachineUse(_ context.Context, now time.Time) (MachineUse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.machineUseLocked(now), nil
}

func (m *Memory) SetBuildSent(_ context.Context, buildID, bytes int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if b := m.runningLocked(buildID); b != nil {
		b.SentBytes = bytes
	}
	return nil
}
