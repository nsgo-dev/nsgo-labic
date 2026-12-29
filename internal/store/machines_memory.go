package store

import (
	"cmp"
	"context"
	"slices"
	"time"
)

func (m *Memory) machineOut(machine *Machine) Machine {
	out := *machine
	if repo, ok := m.repos[machine.RepositoryID]; ok {
		out.RepositoryFullName = repo.FullName
	}
	return out
}

// machinesWhere returns matching machines, the oldest first.
func (m *Memory) machinesWhere(match func(*Machine) bool) []Machine {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Machine{}
	for _, machine := range m.machines {
		if match(machine) {
			out = append(out, m.machineOut(machine))
		}
	}
	slices.SortFunc(out, func(a, b Machine) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

func (m *Memory) CreateMachine(_ context.Context, machine Machine) (Machine, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, other := range m.machines {
		if other.Name == machine.Name {
			return Machine{}, ErrConflict
		}
	}
	created := Machine{
		ID: m.id(), Name: machine.Name, Class: machine.Class, UserID: machine.UserID, RepositoryID: machine.RepositoryID,
		InstallationGitHubID: machine.InstallationGitHubID, Project: machine.Project, State: MachineCreating, CreatedAt: machine.CreatedAt,
	}
	m.machines[created.ID] = &created
	return m.machineOut(&created), nil
}

func (m *Memory) UpdateMachine(_ context.Context, id int64, change func(*Machine) bool) (Machine, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	machine, ok := m.machines[id]
	if !ok {
		return Machine{}, ErrNotFound
	}
	changed := m.machineOut(machine)
	if change(&changed) {
		*machine = changed
	}
	return m.machineOut(machine), nil
}

func (m *Memory) MachineByName(_ context.Context, name string) (Machine, error) {
	found := m.machinesWhere(func(machine *Machine) bool { return machine.Name == name })
	if len(found) == 0 {
		return Machine{}, ErrNotFound
	}
	return found[0], nil
}

func (m *Memory) OpenMachines(_ context.Context) ([]Machine, error) {
	return m.machinesWhere(func(machine *Machine) bool { return machine.Open() }), nil
}

func (m *Memory) MachinesByUser(_ context.Context, userID int64, endedAfter time.Time) ([]Machine, error) {
	out := m.machinesWhere(func(machine *Machine) bool {
		return machine.UserID == userID && (machine.State != MachineEnded || machine.EndedAt != nil && machine.EndedAt.After(endedAfter))
	})
	slices.Reverse(out)
	return out, nil
}

func (m *Memory) OpenClassJobs(_ context.Context) ([]Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Job{}
	for _, job := range m.jobs {
		if job.RunnerClass != "" && !job.State.Terminal() {
			out = append(out, m.jobOut(job))
		}
	}
	slices.SortFunc(out, func(a, b Job) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}
