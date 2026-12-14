package store

import (
	"context"
	"sort"
	"time"
)

func (m *Memory) ReportMachineSpecs(_ context.Context, id int64, specs MachineSpecs, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	machine, ok := m.machines[id]
	if !ok || machine.State == MachineRevoked {
		return ErrNotFound
	}
	machine.OS = specs.OS
	machine.Arch = specs.Arch
	machine.CPUModel = specs.CPUModel
	machine.CPUThreads = specs.CPUThreads
	machine.MemBytes = specs.MemBytes
	machine.MemType = specs.MemType
	machine.DiskBytes = specs.DiskBytes
	machine.DiskType = specs.DiskType
	machine.AgentVersion = specs.AgentVersion
	machine.SpecsReportedAt = &now
	return nil
}

func (m *Memory) ReportMachineUsage(_ context.Context, id int64, usage MachineUsage, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	machine, ok := m.machines[id]
	if !ok || machine.State == MachineRevoked {
		return ErrNotFound
	}
	machine.CPUPercent = usage.CPUPercent
	machine.MemUsedBytes = usage.MemUsedBytes
	machine.DiskUsedBytes = usage.DiskUsedBytes
	machine.UsageReportedAt = &now
	return nil
}

func (m *Memory) CreateAgentGroup(_ context.Context, userID int64, name string) (AgentGroup, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, group := range m.groups {
		if group.UserID == userID && group.Name == name {
			return AgentGroup{}, ErrConflict
		}
	}
	group := &AgentGroup{ID: m.id(), UserID: userID, Name: name, CreatedAt: time.Now()}
	m.groups[group.ID] = group
	return *group, nil
}

func (m *Memory) AgentGroupsByUser(_ context.Context, userID int64) ([]AgentGroup, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []AgentGroup{}
	for _, group := range m.groups {
		if group.UserID != userID {
			continue
		}
		row := *group
		for _, machine := range m.machines {
			if machine.GroupID != nil && *machine.GroupID == group.ID && !machine.System && machine.State != MachineRevoked {
				row.Members++
			}
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

func (m *Memory) AssignMachineGroup(_ context.Context, userID, machineID int64, groupID *int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	machine, ok := m.machines[machineID]
	if !ok || machine.System || machine.UserID != userID || machine.State == MachineRevoked {
		return ErrNotFound
	}
	if groupID != nil {
		group, ok := m.groups[*groupID]
		if !ok || group.UserID != userID {
			return ErrNotFound
		}
	}
	machine.GroupID = groupID
	return nil
}
