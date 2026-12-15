package store

import (
	"context"
	"testing"
	"time"
)

func TestMemoryStaleJobs(t *testing.T) {
	st := NewMemory()
	ctx := context.Background()
	now := time.Now()
	old := now.Add(-3 * time.Hour)
	recent := now.Add(-10 * time.Minute)
	create := func(id int64, start *time.Time) Job {
		job, err := st.UpsertJob(ctx, Job{GitHubJobID: id, RunID: id - 1, UserID: 1, RepositoryID: 1, InstallationGitHubID: 10, Labels: "self-hosted", State: JobPending}, now)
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
	stale := create(70001, &old)
	recentJob := create(70002, &recent)
	completed := create(70003, &old)
	if _, err := st.FinishJob(ctx, completed.GitHubJobID, JobCompleted, "success", now); err != nil {
		t.Fatal(err)
	}
	pending := create(70004, nil)

	jobs, err := st.StaleJobs(ctx, now.Add(-2*time.Hour), 100)
	if err != nil || len(jobs) != 1 || jobs[0].ID != stale.ID {
		t.Fatalf("stale jobs = %+v err = %v", jobs, err)
	}
	if recentJob.ID == stale.ID || pending.ID == stale.ID {
		t.Fatal("unexpected job ids")
	}
}
