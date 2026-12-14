package store

import (
	"context"
	"sort"
	"time"
)

func (m *Memory) CreateMachine(_ context.Context, userID int64, name, labels, tokenHash string, cloudAccountID *int64) (Machine, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	machine := &Machine{
		ID:             m.id(),
		UserID:         userID,
		Name:           name,
		Labels:         labels,
		State:          MachineAuthorized,
		CreatedAt:      time.Now(),
		CloudAccountID: cloudAccountID,
	}
	if cloudAccountID != nil {
		if account, ok := m.cloudAccounts[*cloudAccountID]; ok {
			machine.CloudAccountName = account.Name
		}
	}
	m.machines[machine.ID] = machine
	m.machinesByToken[tokenHash] = machine.ID
	return *machine, nil
}

func (m *Memory) MachineByTokenHash(_ context.Context, tokenHash string) (Machine, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.machinesByToken[tokenHash]
	if !ok {
		return Machine{}, ErrNotFound
	}
	machine := m.machines[id]
	if machine.State == MachineRevoked {
		return Machine{}, ErrNotFound
	}
	return *machine, nil
}

func (m *Memory) MachineByID(_ context.Context, userID, id int64) (Machine, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	machine, ok := m.machines[id]
	if !ok || machine.System || machine.UserID != userID {
		return Machine{}, ErrNotFound
	}
	return *machine, nil
}

func (m *Memory) MachinesByUser(_ context.Context, userID int64) ([]Machine, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Machine{}
	for _, machine := range m.machines {
		if !machine.System && machine.UserID == userID {
			copied := *machine
			if copied.GroupID != nil {
				if group, ok := m.groups[*copied.GroupID]; ok {
					copied.GroupName = group.Name
				}
			}
			out = append(out, copied)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

func (m *Memory) RevokeMachine(_ context.Context, userID, id int64, now time.Time) (Machine, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	machine, ok := m.machines[id]
	if !ok || machine.System || machine.UserID != userID || machine.State == MachineRevoked {
		return Machine{}, ErrNotFound
	}
	machine.State = MachineRevoked
	machine.RevokedAt = &now
	for _, row := range m.runners {
		if row.runner.MachineID != nil && *row.runner.MachineID == id && row.runner.IsOpen() {
			row.runner.State = RunnerRevoked
			row.runner.RevokedAt = &now
		}
	}
	return *machine, nil
}

func (m *Memory) TouchMachine(_ context.Context, id int64, tokenHash string, now time.Time) (Machine, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	machine, ok := m.machines[id]
	if !ok || machine.State == MachineRevoked || m.machinesByToken[tokenHash] != id {
		return Machine{}, ErrNotFound
	}
	machine.State = MachineOnline
	machine.LastSeenAt = &now
	return *machine, nil
}

func (m *Memory) ClaimRunner(_ context.Context, machineID int64, agentTokenHash string, now time.Time) (Runner, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var candidate *runnerRow
	for _, row := range m.runners {
		if row.runner.MachineID == nil || *row.runner.MachineID != machineID {
			continue
		}
		if row.runner.State != RunnerPending || !row.runner.ExpiresAt.After(now) {
			continue
		}
		if candidate == nil || row.runner.ID < candidate.runner.ID {
			candidate = row
		}
	}
	if candidate == nil {
		return Runner{}, false, nil
	}
	candidate.runner.State = RunnerEnrolled
	candidate.runner.EnrolledAt = &now
	candidate.runner.LastSeenAt = &now
	candidate.agentTokenHash = agentTokenHash
	m.runnersByAgent[agentTokenHash] = candidate.runner.ID
	return m.runnerOut(candidate), true, nil
}

func (m *Memory) SetMachineInstance(_ context.Context, id int64, instance string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if machine, ok := m.machines[id]; ok {
		machine.InstanceName = instance
	}
	return nil
}

func (m *Memory) SetMachineCleanupFailed(_ context.Context, id int64, failed bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if machine, ok := m.machines[id]; ok {
		machine.CleanupFailed = failed
	}
	return nil
}
