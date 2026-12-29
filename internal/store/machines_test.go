package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestMemoryMachines(t *testing.T) { testMachines(t, NewMemory()) }

func TestPostgresMachines(t *testing.T) { testMachines(t, testStore(t)) }

func testMachines(t *testing.T, st Store) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	user, err := st.UpsertUser(ctx, 840, "machines", "Machines", "")
	if err != nil {
		t.Fatal(err)
	}
	installation, err := st.UpsertInstallation(ctx, user.ID, 10, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceRepositories(ctx, user.ID, installation.ID, []Repository{{GitHubID: 101, FullName: "acme/one"}}); err != nil {
		t.Fatal(err)
	}
	repos, _ := st.RepositoriesByUser(ctx, user.ID)

	job := func(id int64, class string) Job {
		t.Helper()
		job, err := st.UpsertJob(ctx, Job{GitHubJobID: id, UserID: user.ID, RepositoryID: repos[0].ID, InstallationGitHubID: 10, Labels: "labic-linux", RunnerClass: class}, now)
		if err != nil {
			t.Fatal(err)
		}
		return job
	}
	job(1, "labic-linux")
	job(2, "")
	job(3, "labic-linux")
	for _, id := range []int64{1, 2, 3} {
		if _, err := st.StartJob(ctx, id, "r", now.Add(-3*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.FinishJob(ctx, 3, JobCompleted, "success", now); err != nil {
		t.Fatal(err)
	}
	if jobs, err := st.OpenClassJobs(ctx); err != nil || len(jobs) != 1 || jobs[0].GitHubJobID != 1 || jobs[0].RunnerClass != "labic-linux" {
		t.Fatalf("open class jobs = %+v, %v", jobs, err)
	}
	// The time limit of a class decides about its jobs, not the setting for agents.
	if jobs, err := st.StaleJobs(ctx, now.Add(-2*time.Hour), 10); err != nil || len(jobs) != 1 || jobs[0].GitHubJobID != 2 {
		t.Fatalf("stale jobs = %+v, %v", jobs, err)
	}

	create := func(name string) Machine {
		t.Helper()
		machine, err := st.CreateMachine(ctx, Machine{Name: name, Class: "labic-linux", UserID: user.ID, RepositoryID: repos[0].ID, InstallationGitHubID: 10, Project: "p", CreatedAt: now})
		if err != nil {
			t.Fatal(err)
		}
		return machine
	}
	one, two := create("labic-job-1"), create("labic-job-2")
	if one.State != MachineCreating || one.RepositoryFullName != "acme/one" || one.Project != "p" || !one.CreatedAt.Equal(now) || !one.Open() {
		t.Fatalf("machine = %+v", one)
	}
	if _, err := st.CreateMachine(ctx, Machine{Name: "labic-job-1", UserID: user.ID, RepositoryID: repos[0].ID, CreatedAt: now}); !errors.Is(err, ErrConflict) {
		t.Fatalf("second machine with the name = %v", err)
	}
	if _, err := st.MachineByName(ctx, "labic-job-9"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown machine = %v", err)
	}

	ended := now.Add(-time.Hour)
	changed, err := st.UpdateMachine(ctx, one.ID, func(m *Machine) bool {
		m.Zone, m.MachineType, m.RunnerID, m.GitHubJobID, m.State, m.Reason = "z", "n2", 7, 1, MachineEnded, "finished"
		m.LaunchedAt, m.StartedAt, m.EndedAt, m.ExpiresAt, m.InstanceDeletedAt = &ended, &ended, &ended, &now, &now
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	stored, err := st.MachineByName(ctx, "labic-job-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []Machine{changed, stored} {
		if m.Zone != "z" || m.MachineType != "n2" || m.RunnerID != 7 || m.GitHubJobID != 1 || m.State != MachineEnded || m.Reason != "finished" || !m.LaunchedAt.Equal(ended) || !m.StartedAt.Equal(ended) || !m.EndedAt.Equal(ended) || !m.ExpiresAt.Equal(now) || !m.InstanceDeletedAt.Equal(now) || m.RunnerRemovedAt != nil {
			t.Fatalf("changed = %+v", m)
		}
	}
	if kept, err := st.UpdateMachine(ctx, two.ID, func(m *Machine) bool { m.Zone = "z"; return false }); err != nil || kept.Zone != "" {
		t.Fatalf("refused change = %+v, %v", kept, err)
	}
	if _, err := st.UpdateMachine(ctx, 1<<40, func(*Machine) bool { return true }); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown machine = %v", err)
	}

	// The runner of the first machine is still on GitHub.
	if open, err := st.OpenMachines(ctx); err != nil || len(open) != 2 || open[0].ID != one.ID {
		t.Fatalf("open = %+v, %v", open, err)
	}
	if _, err := st.UpdateMachine(ctx, one.ID, func(m *Machine) bool { m.RunnerRemovedAt = &now; return true }); err != nil {
		t.Fatal(err)
	}
	if open, err := st.OpenMachines(ctx); err != nil || len(open) != 1 || open[0].ID != two.ID {
		t.Fatalf("open = %+v, %v", open, err)
	}
	if mine, err := st.MachinesByUser(ctx, user.ID, now.Add(-2*time.Hour)); err != nil || len(mine) != 2 || mine[0].ID != two.ID {
		t.Fatalf("machines = %+v, %v", mine, err)
	}
	if mine, err := st.MachinesByUser(ctx, user.ID, now); err != nil || len(mine) != 1 {
		t.Fatalf("recent machines = %+v, %v", mine, err)
	}
	if other, err := st.MachinesByUser(ctx, user.ID+1000, now.Add(-2*time.Hour)); err != nil || len(other) != 0 {
		t.Fatalf("machines of someone else = %+v, %v", other, err)
	}
}
