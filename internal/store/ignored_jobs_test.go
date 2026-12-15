package store

import (
	"context"
	"testing"
	"time"
)

func TestMemoryIgnoredJobs(t *testing.T) {
	st := NewMemory()
	ctx := context.Background()
	now := time.Now()
	owner, _ := st.UpsertUser(ctx, 1, "alice", "Alice", "")
	installation, err := st.UpsertInstallation(ctx, owner.ID, 10, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if uid, err := st.UserIDByInstallationGitHubID(ctx, installation.GitHubID); err != nil || uid != owner.ID {
		t.Fatalf("installation owner = %d err = %v", uid, err)
	}
	if _, err := st.UserIDByInstallationGitHubID(ctx, 999); err != ErrNotFound {
		t.Fatalf("unknown installation error = %v", err)
	}
	job := IgnoredJob{
		GitHubJobID: 90001, UserID: &owner.ID, InstallationGitHubID: 10,
		Repository: "acme/new", JobName: "build", Labels: "self-hosted,linux",
		Reason: "repository is not connected",
	}
	if err := st.RecordIgnoredJob(ctx, job, now); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordIgnoredJob(ctx, job, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	list, err := st.IgnoredJobsByUser(ctx, owner.ID, 10)
	if err != nil || len(list) != 1 || list[0].Occurrences != 2 || !list[0].LastSeenAt.Equal(now.Add(time.Minute)) {
		t.Fatalf("ignored jobs = %+v err = %v", list, err)
	}
	other := int64(99)
	if err := st.RecordIgnoredJob(ctx, IgnoredJob{GitHubJobID: 90002, Repository: "ghost/repo", Reason: "installation is not connected"}, now); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordIgnoredJob(ctx, IgnoredJob{GitHubJobID: 90003, UserID: &other, Repository: "x/y", Reason: "repository is not connected"}, now); err != nil {
		t.Fatal(err)
	}
	list, _ = st.IgnoredJobsByUser(ctx, owner.ID, 10)
	if len(list) != 1 {
		t.Fatalf("other users' jobs leaked: %+v", list)
	}
	removed, err := st.PruneIgnoredJobs(ctx, now.Add(time.Hour))
	if err != nil || removed != 3 {
		t.Fatalf("prune = %d err = %v", removed, err)
	}
}
