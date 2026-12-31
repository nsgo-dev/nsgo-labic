package store

import (
	"context"
	"time"
)

// buildMachineLocked returns nil for an unknown name.
func (m *Memory) buildMachineLocked(name string) *BuildMachine {
	for _, machine := range m.builds.machines {
		if machine.Name == name {
			return machine
		}
	}
	return nil
}

func (m *Memory) withNeedLocked(machine BuildMachine) BuildMachine {
	for _, b := range m.builds.builds {
		if b.ID == machine.BuildID {
			machine.Needed = (b.Status == BuildLaunching || b.Status == BuildRunning) && b.RunnerID == machine.Name
			machine.BuildEndedAt = b.FinishedAt
		}
	}
	return machine
}

func (m *Memory) BuildMachine(_ context.Context, name string) (BuildMachine, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	machine := m.buildMachineLocked(name)
	if machine == nil {
		return BuildMachine{}, ErrNotFound
	}
	return m.withNeedLocked(*machine), nil
}

func (m *Memory) UnneededBuildMachines(context.Context) ([]BuildMachine, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []BuildMachine{}
	for _, machine := range m.builds.machines {
		if current := m.withNeedLocked(*machine); current.DeletedAt == nil && !current.Needed {
			out = append(out, current)
		}
	}
	return out, nil
}

func (m *Memory) PlaceBuildMachine(_ context.Context, name, zone, machineType string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if machine := m.buildMachineLocked(name); machine != nil {
		machine.Zone, machine.MachineType = zone, machineType
	}
	return nil
}

func (m *Memory) BuildMachineLaunched(_ context.Context, name string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if machine := m.buildMachineLocked(name); machine != nil {
		machine.LaunchedAt = &now
	}
	return nil
}

func (m *Memory) BuildMachineDeleted(_ context.Context, name string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	machine := m.buildMachineLocked(name)
	if machine == nil {
		return nil
	}
	if machine.DeletedAt == nil {
		machine.DeletedAt = &now
	}
	for _, b := range m.builds.builds {
		if b.ID == machine.BuildID && b.RunnerID == name {
			b.RunnerReleased = true
		}
	}
	return nil
}

func (m *Memory) SetBuildPause(_ context.Context, reason string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.builds.pause = BuildPause{Reason: reason, ChangedAt: now}
	return nil
}

func (m *Memory) BuildPause(context.Context) (BuildPause, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.builds.pause, nil
}
