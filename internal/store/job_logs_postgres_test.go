package store

import (
	"context"
	"testing"
	"time"
)

func TestPostgresJobLogs(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	now := time.Now()
	user, err := st.UpsertUser(ctx, 810, "loguser", "Log", "")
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
	agent, err := st.CreateAgent(ctx, Agent{UserID: user.ID, Name: "box", Source: "user", OS: "linux", Arch: "x64", MaxJobs: 1}, "log-agent-hash")
	if err != nil {
		t.Fatal(err)
	}
	job, err := st.UpsertJob(ctx, Job{GitHubJobID: 40001, RunID: 40000, UserID: user.ID, RepositoryID: repos[0].ID, InstallationGitHubID: 10, Labels: "self-hosted", State: JobPending}, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetJobAgent(ctx, job.ID, agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.StartJob(ctx, 40001, "labic-1-1", now); err != nil {
		t.Fatal(err)
	}
	if n, err := st.AppendJobLogs(ctx, job.ID, agent.ID, "labic-1-1", "Runner_01.log", 0, []string{"a", "b"}, now); err != nil || n != 2 {
		t.Fatalf("append = %d err = %v", n, err)
	}
	if n, err := st.AppendJobLogs(ctx, job.ID, agent.ID, "labic-1-1", "Runner_01.log", 0, []string{"a", "b"}, now); err != nil || n != 0 {
		t.Fatalf("duplicate = %d err = %v", n, err)
	}
	latest, err := st.LatestJobByRunnerName(ctx, agent.ID, "labic-1-1")
	if err != nil || latest.ID != job.ID {
		t.Fatalf("latest job = %+v err = %v", latest, err)
	}
	tail, err := st.JobLogTail(ctx, job.ID, 1)
	if err != nil || len(tail) != 1 || tail[0].Text != "b" {
		t.Fatalf("tail = %+v err = %v", tail, err)
	}
	after, err := st.JobLogsAfter(ctx, job.ID, tail[0].ID, 10)
	if err != nil || len(after) != 0 {
		t.Fatalf("after = %+v err = %v", after, err)
	}
	if err := st.TrimJobLogs(ctx, job.ID, 1); err != nil {
		t.Fatal(err)
	}
	tail, _ = st.JobLogTail(ctx, job.ID, 10)
	if len(tail) != 1 || tail[0].Text != "b" {
		t.Fatalf("trimmed = %+v", tail)
	}
	if removed, err := st.PruneJobLogs(ctx, now.Add(time.Hour)); err != nil || removed != 1 {
		t.Fatalf("prune = %d err = %v", removed, err)
	}
}
