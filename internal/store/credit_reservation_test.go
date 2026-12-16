package store

import (
	"context"
	"testing"
	"time"
)

func TestMemoryReservedPlatformCredits(t *testing.T) {
	st, user, repo, _ := jobFixture(t)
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
	operator, err := st.UpsertUser(ctx, 90, "operator", "Operator", "")
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.UpsertUser(ctx, 91, "other", "Other", "")
	if err != nil {
		t.Fatal(err)
	}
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
	userAgent := makeAgent(user.ID, "user-linux", "user", "linux", "hash-user")
	cloud := makeAgent(user.ID, "cloud-linux", "cloud", "linux", "hash-cloud")
	missingID := int64(999999)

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
	// In-flight platform jobs: accepted linux (1), running darwin (6),
	// running windows (3), accepted missing-rate OS (fallback 1).
	create(9001, user.ID, JobAccepted, &linux.ID)
	create(9002, user.ID, JobRunning, &darwin.ID)
	create(9003, user.ID, JobRunning, &windows.ID)
	create(9004, user.ID, JobAccepted, &fallback.ID)
	// Excluded: pending, terminal, user/cloud agents, missing agent, other user.
	create(9005, user.ID, JobPending, &linux.ID)
	create(9006, user.ID, JobCompleted, &linux.ID)
	create(9007, user.ID, JobFailed, &linux.ID)
	create(9008, user.ID, JobCancelled, &linux.ID)
	create(9009, user.ID, JobAccepted, &userAgent.ID)
	create(9010, user.ID, JobRunning, &cloud.ID)
	create(9011, user.ID, JobAccepted, &missingID)
	create(9012, other.ID, JobRunning, &linux.ID)

	reserved, err := st.ReservedPlatformCredits(ctx, user.ID, rates)
	if err != nil {
		t.Fatal(err)
	}
	if reserved != 11 {
		t.Fatalf("reserved = %d, want 11", reserved)
	}
	if reserved, err := st.ReservedPlatformCredits(ctx, other.ID, rates); err != nil || reserved != 1 {
		t.Fatalf("other user reserved = %d err = %v, want 1", reserved, err)
	}
	// Missing and non-positive rates use the one-credit fallback.
	fallbackRates := func(osName string) (int64, bool) {
		if osName == "linux" {
			return 2, true
		}
		return 0, false
	}
	// Unknown OS names map to linux, and missing rates use one credit.
	if reserved, err := st.ReservedPlatformCredits(ctx, user.ID, fallbackRates); err != nil || reserved != 6 {
		t.Fatalf("fallback reserved = %d err = %v, want 6", reserved, err)
	}
}
