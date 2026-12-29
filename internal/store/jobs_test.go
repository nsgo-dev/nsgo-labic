package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func jobFixture(t *testing.T) (*Memory, User, Repository, Agent) {
	t.Helper()
	st := NewMemory()
	ctx := context.Background()
	user, err := st.UpsertUser(ctx, 1, "alice", "Alice", "")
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
	agent, err := st.CreateAgent(ctx, Agent{
		UserID: user.ID, Name: "alice-box", Tags: "linux,x64", Labels: "labic-linux-x64",
		MaxJobs: 2, OS: "linux", Arch: "x64",
	}, "agent-hash")
	if err != nil {
		t.Fatal(err)
	}
	return st, user, repos[0], agent
}

func TestMemoryJobLifecycle(t *testing.T) {
	st, user, repo, agent := jobFixture(t)
	ctx := context.Background()
	now := time.Now()

	job, err := st.UpsertJob(ctx, Job{
		GitHubJobID:          9001,
		RunID:                5001,
		UserID:               user.ID,
		RepositoryID:         repo.ID,
		InstallationGitHubID: 10,
		WorkflowName:         "CI",
		JobName:              "build",
		Labels:               "self-hosted,linux,x64,labic-linux-x64",
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if job.State != JobPending || job.RepositoryFullName != "acme/one" || job.AgentName != "" {
		t.Fatalf("job = %+v", job)
	}
	again, err := st.UpsertJob(ctx, Job{
		GitHubJobID: 9001, RunID: 5001, UserID: user.ID, RepositoryID: repo.ID,
		InstallationGitHubID: 10, WorkflowName: "CI", JobName: "build", Labels: "self-hosted,linux",
	}, now)
	if err != nil || again.ID != job.ID || again.JobName != "build" {
		t.Fatalf("upsert = %+v %v", again, err)
	}
	if pending, err := st.PendingJobs(ctx, user.ID); err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v %v", pending, err)
	}

	accepted, ok, err := st.AcceptJob(ctx, job.ID, agent.ID, now)
	if err != nil || !ok || accepted.State != JobAccepted || accepted.AgentID == nil || *accepted.AgentID != agent.ID {
		t.Fatalf("accept = %+v %v %v", accepted, ok, err)
	}
	if _, ok, err := st.AcceptJob(ctx, job.ID, agent.ID, now); err != nil || ok {
		t.Fatalf("second accept = %v %v", ok, err)
	}
	if active, err := st.AgentActiveJobs(ctx, agent.ID); err != nil || active != 1 {
		t.Fatalf("active = %d %v", active, err)
	}

	if err := st.SetJobRunner(ctx, job.ID, "labic-1-1"); err != nil {
		t.Fatal(err)
	}
	running, err := st.StartJob(ctx, 9001, "labic-1-1", now)
	if err != nil || running.State != JobRunning || running.RunnerName != "labic-1-1" || running.StartedAt == nil {
		t.Fatalf("start = %+v %v", running, err)
	}
	for _, event := range []JobLedgerEntry{
		{JobID: job.ID, AgentID: agent.ID, Event: "accepted", EventKey: "1:accepted", OccurredAt: now},
		{JobID: job.ID, AgentID: agent.ID, Event: "started", RunnerName: "labic-1-1", EventKey: "1:started", OccurredAt: now},
		{JobID: job.ID, AgentID: agent.ID, Event: "finished", RunnerName: "labic-1-1", Result: "success", EventKey: "1:finished", OccurredAt: now},
	} {
		inserted, err := st.AddJobLedger(ctx, event)
		if err != nil || !inserted {
			t.Fatalf("ledger %s = %v %v", event.Event, inserted, err)
		}
	}
	if inserted, err := st.AddJobLedger(ctx, JobLedgerEntry{
		JobID: job.ID, AgentID: agent.ID, Event: "finished", EventKey: "1:finished", OccurredAt: now,
	}); err != nil || inserted {
		t.Fatalf("duplicate ledger = %v %v", inserted, err)
	}

	finished, err := st.FinishJob(ctx, 9001, JobCompleted, "success", now)
	if err != nil || finished.State != JobCompleted || finished.Conclusion != "success" || finished.FinishedAt == nil {
		t.Fatalf("finish = %+v %v", finished, err)
	}
	if active, err := st.AgentActiveJobs(ctx, agent.ID); err != nil || active != 0 {
		t.Fatalf("active after finish = %d %v", active, err)
	}
	listed, err := st.JobsByUser(ctx, user.ID, 10)
	if err != nil || len(listed) != 1 || listed[0].LedgerCount != 3 || listed[0].LastLedger != "finished" {
		t.Fatalf("listed = %+v %v", listed, err)
	}
	ledger, err := st.JobLedger(ctx, job.ID)
	if err != nil || len(ledger) != 3 {
		t.Fatalf("ledger = %+v %v", ledger, err)
	}
	if _, err := st.JobByID(ctx, 2, job.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-tenant job read = %v", err)
	}
}

func TestMemoryJobAgentRevokeAndCapabilities(t *testing.T) {
	st, user, repo, agent := jobFixture(t)
	ctx := context.Background()
	now := time.Now()

	if err := st.UpdateAgentCapabilities(ctx, agent.ID, "labic-linux-x64,linux", 4); err != nil {
		t.Fatal(err)
	}
	loaded, err := st.AgentByID(ctx, user.ID, agent.ID)
	if err != nil || loaded.Labels != "labic-linux-x64,linux" || loaded.MaxJobs != 4 {
		t.Fatalf("capabilities = %+v %v", loaded, err)
	}
	if err := st.UpsertAgentRunner(ctx, agent.ID, "labic-1-1", "acme/one", "labic-linux-x64", "running"); err != nil {
		t.Fatal(err)
	}
	if id, err := st.AgentIDByRunnerName(ctx, "labic-1-1"); err != nil || id != agent.ID {
		t.Fatalf("runner owner = %d %v", id, err)
	}
	runners, err := st.AgentRunnersByUser(ctx, user.ID)
	if err != nil || len(runners) != 1 || runners[0].Repository != "acme/one" || runners[0].State != "running" {
		t.Fatalf("agent runners = %+v %v", runners, err)
	}
	if err := st.RecordRunnerEvent(ctx, RunnerEvent{
		UserID: user.ID, AgentID: agent.ID, RunnerName: "labic-1-1",
		Repository: "acme/one", Labels: "labic-linux-x64", Event: "started", OccurredAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	events, err := st.RunnerEventsByUser(ctx, user.ID, 10)
	if err != nil || len(events) != 1 || events[0].Event != "started" {
		t.Fatalf("runner events = %+v %v", events, err)
	}
	if _, owner, err := st.RepositoryForUser(ctx, user.ID, "acme/one"); err != nil || owner != 10 {
		t.Fatalf("repository owner = %d %v", owner, err)
	}
	if _, _, err := st.RepositoryForUser(ctx, 99, "acme/one"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user repository = %v", err)
	}

	job, err := st.UpsertJob(ctx, Job{
		GitHubJobID: 9002, RunID: 5002, UserID: user.ID, RepositoryID: repo.ID,
		InstallationGitHubID: 10, JobName: "test", Labels: "self-hosted,linux",
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := st.AcceptJob(ctx, job.ID, agent.ID, now); err != nil || !ok {
		t.Fatalf("accept = %v %v", ok, err)
	}
	if err := st.SetJobRunner(ctx, job.ID, "labic-1-1"); err != nil {
		t.Fatal(err)
	}
	if current, err := st.JobByRunnerName(ctx, "labic-1-1"); err != nil || current.ID != job.ID {
		t.Fatalf("job by runner = %+v %v", current, err)
	}
	if _, err := st.RevokeAgent(ctx, user.ID, agent.ID, now); err != nil {
		t.Fatal(err)
	}
	if failed, err := st.FailAgentJobs(ctx, agent.ID, now); err != nil || len(failed) != 1 {
		t.Fatalf("fail agent jobs = %v %v", failed, err)
	}
	loadedJob, err := st.JobByID(ctx, user.ID, job.ID)
	if err != nil || loadedJob.State != JobFailed || loadedJob.Conclusion != "agent_revoked" {
		t.Fatalf("job after revoke = %+v %v", loadedJob, err)
	}
	if active, _ := st.AgentActiveJobs(ctx, agent.ID); active != 0 {
		t.Fatalf("active after revoke = %d", active)
	}
	if _, err := st.AgentIDByRunnerName(ctx, "labic-1-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked agent runner mapping = %v", err)
	}
}

func TestMemoryWebhookDeliveryAndRepositoryOwner(t *testing.T) {
	st, user, _, _ := jobFixture(t)
	ctx := context.Background()
	if repo, owner, err := st.RepositoryOwner(ctx, "acme/one", 10); err != nil || owner != user.ID || repo.FullName != "acme/one" {
		t.Fatalf("owner = %+v %d %v", repo, owner, err)
	}
	if _, _, err := st.RepositoryOwner(ctx, "acme/one", 99); !errors.Is(err, ErrNotFound) {
		t.Fatalf("wrong installation = %v", err)
	}
	if seen, err := st.HasWebhookDelivery(ctx, "delivery-1"); err != nil || seen {
		t.Fatalf("a delivery before it came = %v %v", seen, err)
	}
	if inserted, err := st.InsertWebhookDelivery(ctx, "delivery-1", "workflow_job", time.Now()); err != nil || !inserted {
		t.Fatalf("delivery = %v %v", inserted, err)
	}
	if seen, err := st.HasWebhookDelivery(ctx, "delivery-1"); err != nil || !seen {
		t.Fatalf("a delivery after it came = %v %v", seen, err)
	}
	if inserted, err := st.InsertWebhookDelivery(ctx, "delivery-1", "workflow_job", time.Now()); err != nil || inserted {
		t.Fatalf("duplicate delivery = %v %v", inserted, err)
	}
}
