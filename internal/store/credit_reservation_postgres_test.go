package store

import (
	"context"
	"testing"
	"time"
)

func TestPostgresReservedPlatformCredits(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	now := time.Now()
	rates := func(osName string) (int64, bool) {
		switch osName {
		case "linux":
			return 1, true
		case "windows":
			return 3, true
		case "macos":
			return 6, true
		}
		return 0, false
	}
	alice, err := st.UpsertUser(ctx, 920, "alice", "Alice", "")
	if err != nil {
		t.Fatal(err)
	}
	operator, err := st.UpsertUser(ctx, 921, "operator", "Operator", "")
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.UpsertUser(ctx, 922, "other", "Other", "")
	if err != nil {
		t.Fatal(err)
	}
	installation, err := st.UpsertInstallation(ctx, alice.ID, 10, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceRepositories(ctx, alice.ID, installation.ID, []Repository{{GitHubID: 101, FullName: "acme/one"}}); err != nil {
		t.Fatal(err)
	}
	repos, _ := st.RepositoriesByUser(ctx, alice.ID)
	repo := repos[0]
	makeAgent := func(ownerID int64, name, source, osName, hash string) Agent {
		t.Helper()
		agent, err := st.CreateAgent(ctx, Agent{
			UserID: ownerID, Name: name, Source: source, OS: osName, Arch: "x64",
		}, hash)
		if err != nil {
			t.Fatal(err)
		}
		return agent
	}
	linux := makeAgent(operator.ID, "platform-linux", "platform", "linux", "hash-linux")
	darwin := makeAgent(operator.ID, "platform-darwin", "platform", "darwin", "hash-darwin")
	windows := makeAgent(operator.ID, "platform-windows", "platform", "windows", "hash-windows")
	fallback := makeAgent(operator.ID, "platform-plan9", "platform", "plan9", "hash-plan9")
	userAgent := makeAgent(alice.ID, "user-linux", "user", "linux", "hash-user")
	cloud := makeAgent(alice.ID, "cloud-linux", "cloud", "linux", "hash-cloud")

	create := func(githubID, ownerID int64, state JobState, agentID *int64) Job {
		t.Helper()
		job, err := st.UpsertJob(ctx, Job{
			GitHubJobID: githubID, RunID: githubID - 1, UserID: ownerID, RepositoryID: repo.ID,
			InstallationGitHubID: 10, Labels: "self-hosted,linux", State: JobPending,
		}, now)
		if err != nil {
			t.Fatal(err)
		}
		if agentID == nil {
			return job
		}
		if state == JobPending {
			if err := st.SetJobAgent(ctx, job.ID, *agentID); err != nil {
				t.Fatal(err)
			}
			return job
		}
		if _, ok, err := st.AcceptJob(ctx, job.ID, *agentID, now); err != nil || !ok {
			t.Fatalf("accept %d = %v err = %v", githubID, ok, err)
		}
		if state == JobRunning {
			if _, err := st.StartJob(ctx, githubID, "runner", now); err != nil {
				t.Fatal(err)
			}
		}
		if state.Terminal() {
			if _, err := st.FinishJob(ctx, githubID, state, "done", now); err != nil {
				t.Fatal(err)
			}
		}
		return job
	}
	create(9101, alice.ID, JobAccepted, &linux.ID)
	create(9102, alice.ID, JobRunning, &darwin.ID)
	create(9103, alice.ID, JobRunning, &windows.ID)
	create(9104, alice.ID, JobAccepted, &fallback.ID)
	create(9105, alice.ID, JobPending, &linux.ID)
	create(9106, alice.ID, JobCompleted, &linux.ID)
	create(9107, alice.ID, JobFailed, &linux.ID)
	create(9108, alice.ID, JobCancelled, &linux.ID)
	create(9109, alice.ID, JobAccepted, &userAgent.ID)
	create(9110, alice.ID, JobRunning, &cloud.ID)
	create(9111, other.ID, JobRunning, &linux.ID)

	reserved, err := st.ReservedPlatformCredits(ctx, alice.ID, rates)
	if err != nil {
		t.Fatal(err)
	}
	if reserved != 11 {
		t.Fatalf("reserved = %d, want 11", reserved)
	}
	if reserved, err := st.ReservedPlatformCredits(ctx, other.ID, rates); err != nil || reserved != 1 {
		t.Fatalf("other user reserved = %d err = %v, want 1", reserved, err)
	}
}
