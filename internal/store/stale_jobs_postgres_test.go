package store

import (
	"context"
	"testing"
	"time"
)

func TestPostgresStaleJobs(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	now := time.Now()
	user, err := st.UpsertUser(ctx, 830, "staleuser", "Stale", "")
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
	create := func(id int64, start *time.Time) Job {
		job, err := st.UpsertJob(ctx, Job{GitHubJobID: id, RunID: id - 1, UserID: user.ID, RepositoryID: repos[0].ID, InstallationGitHubID: 10, Labels: "self-hosted", State: JobPending}, now)
		if err != nil {
			t.Fatal(err)
		}
		if start != nil {
			if _, err := st.StartJob(ctx, id, "labic-1-1", *start); err != nil {
				t.Fatal(err)
			}
		}
		return job
	}
	old := now.Add(-3 * time.Hour)
	recent := now.Add(-10 * time.Minute)
	stale := create(80001, &old)
	create(80002, &recent)
	done := create(80003, &old)
	if _, err := st.FinishJob(ctx, 80003, JobCompleted, "success", now); err != nil {
		t.Fatal(err)
	}
	_ = done
	jobs, err := st.StaleJobs(ctx, now.Add(-2*time.Hour), 100)
	if err != nil || len(jobs) != 1 || jobs[0].ID != stale.ID {
		t.Fatalf("stale jobs = %+v err = %v", jobs, err)
	}
}
