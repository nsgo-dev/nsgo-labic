package store

import (
	"context"
	"testing"
	"time"
)

func TestPostgresIgnoredJobs(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	now := time.Now()
	owner, _ := st.UpsertUser(ctx, 840, "ignorer", "Ignorer", "")
	installation, err := st.UpsertInstallation(ctx, owner.ID, 10, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if uid, err := st.UserIDByInstallationGitHubID(ctx, 10); err != nil || uid != owner.ID {
		t.Fatalf("owner = %d err = %v", uid, err)
	}
	if _, err := st.UserIDByInstallationGitHubID(ctx, 999); err != ErrNotFound {
		t.Fatalf("unknown installation error = %v", err)
	}
	job := IgnoredJob{
		GitHubJobID: 91001, UserID: &owner.ID, InstallationGitHubID: installation.GitHubID,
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
	if err != nil || len(list) != 1 || list[0].Occurrences != 2 || list[0].UserID == nil || *list[0].UserID != owner.ID {
		t.Fatalf("ignored jobs = %+v err = %v", list, err)
	}
	if err := st.RecordIgnoredJob(ctx, IgnoredJob{GitHubJobID: 91002, Repository: "ghost/repo", Reason: "installation is not connected"}, now); err != nil {
		t.Fatal(err)
	}
	if list, _ := st.IgnoredJobsByUser(ctx, owner.ID, 10); len(list) != 1 {
		t.Fatalf("anonymous job leaked: %+v", list)
	}
	removed, err := st.PruneIgnoredJobs(ctx, now.Add(time.Hour))
	if err != nil || removed != 2 {
		t.Fatalf("prune = %d err = %v", removed, err)
	}
}
