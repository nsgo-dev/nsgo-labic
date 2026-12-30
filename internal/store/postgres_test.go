package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func testStore(t *testing.T) *Postgres {
	t.Helper()
	dsn := os.Getenv("LABIC_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("LABIC_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	pg, err := OpenPostgres(ctx, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := Migrate(ctx, pg.pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := Migrate(ctx, pg.pool); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if _, err := pg.pool.Exec(ctx, `truncate users, installations, repositories, audit_events, sessions, agent_enroll_tokens, agents, agent_groups, webhook_deliveries, push_events, build_hosts, access_grants, free_build_holds, past_machine_use restart identity cascade`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	t.Cleanup(pg.Close)
	return pg
}

func TestPostgresTenantIsolation(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	alice, err := st.UpsertUser(ctx, 1, "alice", "Alice", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUser(ctx, 2, "bob", "Bob", "")
	if err != nil {
		t.Fatal(err)
	}

	aliceInstall, err := st.UpsertInstallation(ctx, alice.ID, 100, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceRepositories(ctx, alice.ID, aliceInstall.ID, []Repository{
		{GitHubID: 1001, FullName: "alice/one"},
		{GitHubID: 1002, FullName: "alice/two"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceRepositories(ctx, alice.ID, aliceInstall.ID, []Repository{
		{GitHubID: 1001, FullName: "alice/one"},
	}); err != nil {
		t.Fatal(err)
	}

	repos, err := st.RepositoriesByUser(ctx, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(repos) != 1 {
		t.Fatalf("repos after replace = %d, want 1", len(repos))
	}
	if _, err := st.RepositoryByGitHubID(ctx, bob.ID, 1001); err != ErrNotFound {
		t.Fatalf("bob can read alice's repo: %v", err)
	}
	if _, err := st.RepositoryByGitHubID(ctx, alice.ID, 1001); err != nil {
		t.Fatalf("alice cannot read her repo: %v", err)
	}

	session, err := st.CreateSession(ctx, alice.ID, "hash-1", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := st.SessionByHash(ctx, session.TokenHash)
	if err != nil || loaded.UserID != alice.ID {
		t.Fatalf("session lookup: %v %v", loaded, err)
	}
	if err := st.DeleteSession(ctx, session.TokenHash); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SessionByHash(ctx, session.TokenHash); err != ErrNotFound {
		t.Fatalf("session survived delete: %v", err)
	}

	if err := st.SaveGitHubToken(ctx, alice.ID, []byte("cipher")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GitHubToken(ctx, bob.ID); err != ErrNotFound {
		t.Fatalf("bob has a token: %v", err)
	}
	if token, err := st.GitHubToken(ctx, alice.ID); err != nil || string(token) != "cipher" {
		t.Fatalf("token round trip: %q %v", token, err)
	}

	if err := st.AddAudit(ctx, alice.ID, "login", "github"); err != nil {
		t.Fatal(err)
	}
	if events, err := st.AuditByUser(ctx, bob.ID, 10); err != nil || len(events) != 0 {
		t.Fatalf("bob sees audit: %v %v", events, err)
	}
	if events, err := st.AuditByUser(ctx, alice.ID, 10); err != nil || len(events) != 1 {
		t.Fatalf("alice audit: %v %v", events, err)
	}
}

func TestPostgresDumpRoundTrip(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	user, err := st.UpsertUser(ctx, 30, "erin", "Erin", "")
	if err != nil {
		t.Fatal(err)
	}
	installation, err := st.UpsertInstallation(ctx, user.ID, 500, "erin")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceRepositories(ctx, user.ID, installation.ID, []Repository{
		{GitHubID: 5001, FullName: "erin/one", Private: true},
		{GitHubID: 5002, FullName: "erin/two"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAgent(ctx, Agent{UserID: user.ID, Name: "erin-box", Labels: "linux", Source: "user", OS: "linux", Arch: "x64", MaxJobs: 2}, "agent-secret-hash"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAgentGroup(ctx, user.ID, "builders"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateCloudAccount(ctx, user.ID, "erin-gcp", "demo", "us-central1-a", "e2-standard-4", "projects/demo/global/images/runner", "", "", []byte("ciphertext"), time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := st.AddAudit(ctx, user.ID, "login", "erin"); err != nil {
		t.Fatal(err)
	}

	dump, err := st.Export(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if dump.Version != 1 || len(dump.Users) != 1 || len(dump.Repositories) != 2 || len(dump.Agents) != 1 || len(dump.Groups) != 1 || len(dump.CloudAccounts) != 1 || len(dump.Audit) != 1 {
		t.Fatalf("dump = %+v", dump)
	}
	raw, err := json.Marshal(dump)
	if err != nil {
		t.Fatal(err)
	}
	lower := string(raw)
	for _, forbidden := range []string{"token", "session", "private_key", "password", "agent-secret-hash"} {
		if strings.Contains(lower, forbidden) {
			t.Fatalf("dump contains %q", forbidden)
		}
	}

	if _, err := st.pool.Exec(ctx, `truncate users, installations, repositories, audit_events, sessions, agent_enroll_tokens, agents, agent_groups, webhook_deliveries restart identity cascade`); err != nil {
		t.Fatal(err)
	}
	if err := st.Import(ctx, dump); err != nil {
		t.Fatal(err)
	}
	if err := st.Import(ctx, dump); err != nil {
		t.Fatalf("second import: %v", err)
	}
	again, err := st.Export(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Users) != 1 || len(again.Installations) != 1 || len(again.Repositories) != 2 || len(again.Agents) != 1 || len(again.Groups) != 1 || len(again.CloudAccounts) != 1 || len(again.Audit) != 1 {
		t.Fatalf("after import = %+v", again)
	}
	if again.Agents[0].Name != "erin-box" || again.Agents[0].MaxJobs != 2 || again.Repositories[0].FullName != "erin/one" {
		t.Fatalf("imported data = %+v", again)
	}
}

func TestPostgresCloudAccounts(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	user, err := st.UpsertUser(ctx, 40, "frank", "Frank", "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	account, err := st.CreateCloudAccount(ctx, user.ID, "gcp-builder", "demo", "us-central1-a", "e2-standard-4", "projects/demo/global/images/runner", "", "", []byte("ciphertext"), now)
	if err != nil {
		t.Fatal(err)
	}
	if account.Project != "demo" || account.LastValidatedAt == nil {
		t.Fatalf("account = %+v", account)
	}
	loaded, ciphertext, err := st.CloudAccountCredentials(ctx, user.ID, account.ID)
	if err != nil || string(ciphertext) != "ciphertext" {
		t.Fatalf("credentials = %q %v %v", ciphertext, loaded, err)
	}
	if _, _, err := st.CloudAccountCredentials(ctx, user.ID+1, account.ID); err != ErrNotFound {
		t.Fatalf("other user read credentials: %v", err)
	}

	if _, err := st.RevokeCloudAccount(ctx, user.ID, account.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.CloudAccountCredentials(ctx, user.ID, account.ID); err != ErrNotFound {
		t.Fatalf("revoked account kept credentials: %v", err)
	}
}

func TestPostgresAgentLifecycle(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	alice, err := st.UpsertUser(ctx, 30, "alice", "Alice", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUser(ctx, 31, "bob", "Bob", "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()

	if _, err := st.CreateAgentEnrollToken(ctx, alice.ID, "enroll-hash", now.Add(time.Hour), "user"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ConsumeAgentEnrollToken(ctx, "enroll-hash", now); err != nil {
		t.Fatalf("consume: %v", err)
	}
	if _, err := st.ConsumeAgentEnrollToken(ctx, "enroll-hash", now); !errors.Is(err, ErrUsed) {
		t.Fatalf("second consume = %v, want ErrUsed", err)
	}
	if _, err := st.CreateAgentEnrollToken(ctx, alice.ID, "expired-hash", now.Add(-time.Minute), "user"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ConsumeAgentEnrollToken(ctx, "expired-hash", now); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired consume = %v, want ErrExpired", err)
	}

	group, err := st.CreateAgentGroup(ctx, alice.ID, "build-pool")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAgentGroup(ctx, alice.ID, "BUILD-POOL"); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate group = %v, want ErrConflict", err)
	}
	bobGroup, err := st.CreateAgentGroup(ctx, bob.ID, "build-pool")
	if err != nil {
		t.Fatal(err)
	}

	agent, err := st.CreateAgent(ctx, Agent{
		UserID:           alice.ID,
		GroupID:          &group.ID,
		Name:             "alice-box",
		Tags:             AgentTags("linux", "amd64", "nvme", 16*(1<<30)),
		OS:               "linux",
		Arch:             "x64",
		CPUCores:         8,
		MemoryTotalBytes: 16 * (1 << 30),
		DiskTotalBytes:   500 * (1 << 30),
	}, "agent-hash")
	if err != nil {
		t.Fatal(err)
	}
	if agent.GroupName != "build-pool" {
		t.Fatalf("group name = %q", agent.GroupName)
	}
	if _, err := st.AgentByID(ctx, bob.ID, agent.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob read alice's agent: %v", err)
	}
	loaded, err := st.AgentByTokenHash(ctx, "agent-hash")
	if err != nil || loaded.ID != agent.ID {
		t.Fatalf("token lookup: %+v %v", loaded, err)
	}

	if err := st.RecordAgentMetrics(ctx, agent.ID, AgentMetrics{
		CPUPercent: 12.5, Load1: 1.2, MemoryUsedBytes: 4 << 30, DiskUsedBytes: 100 << 30,
	}, now); err != nil {
		t.Fatal(err)
	}
	loaded, _ = st.AgentByID(ctx, alice.ID, agent.ID)
	if loaded.CPUPercent != 12.5 || loaded.MetricsAt == nil {
		t.Fatalf("metrics not recorded: %+v", loaded)
	}

	if _, err := st.AssignAgentGroup(ctx, alice.ID, agent.ID, &bobGroup.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user group assignment = %v", err)
	}
	if _, err := st.AssignAgentGroup(ctx, alice.ID, agent.ID, nil); err != nil {
		t.Fatal(err)
	}
	loaded, _ = st.AgentByID(ctx, alice.ID, agent.ID)
	if loaded.GroupID != nil {
		t.Fatalf("group not cleared: %+v", loaded)
	}

	if _, err := st.RevokeAgent(ctx, alice.ID, agent.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AgentByTokenHash(ctx, "agent-hash"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked token still works: %v", err)
	}
	if agents, _ := st.AgentsByUser(ctx, alice.ID); len(agents) != 0 {
		t.Fatalf("revoked agent listed: %+v", agents)
	}
}

func TestPostgresJobs(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	user, err := st.UpsertUser(ctx, 70, "iris", "Iris", "")
	if err != nil {
		t.Fatal(err)
	}
	installation, err := st.UpsertInstallation(ctx, user.ID, 800, "iris")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceRepositories(ctx, user.ID, installation.ID, []Repository{{GitHubID: 8001, FullName: "iris/one"}}); err != nil {
		t.Fatal(err)
	}
	repos, _ := st.RepositoriesByUser(ctx, user.ID)
	agent, err := st.CreateAgent(ctx, Agent{
		UserID: user.ID, Name: "iris-box", Tags: "linux,x64", Labels: "labic-linux-x64",
		MaxJobs: 2, OS: "linux", Arch: "x64",
	}, "agent-hash")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()

	repo, owner, err := st.RepositoryOwner(ctx, "iris/one", 800)
	if err != nil || owner != user.ID || repo.ID != repos[0].ID {
		t.Fatalf("owner = %+v %d %v", repo, owner, err)
	}
	job, err := st.UpsertJob(ctx, Job{
		GitHubJobID: 9100, RunID: 5100, UserID: user.ID, RepositoryID: repos[0].ID,
		InstallationGitHubID: 800, WorkflowName: "CI", JobName: "build",
		Labels: "self-hosted,linux,x64,labic-linux-x64",
	}, now)
	if err != nil || job.State != JobPending || job.RepositoryFullName != "iris/one" {
		t.Fatalf("job = %+v %v", job, err)
	}
	if _, err := st.UpsertJob(ctx, Job{
		GitHubJobID: 9100, RunID: 5100, UserID: user.ID, RepositoryID: repos[0].ID,
		InstallationGitHubID: 800, WorkflowName: "CI", JobName: "build",
		Labels: "self-hosted,linux",
	}, now); err != nil {
		t.Fatal(err)
	}
	if pending, _ := st.PendingJobs(ctx, user.ID); len(pending) != 1 {
		t.Fatalf("pending = %+v", pending)
	}
	accepted, ok, err := st.AcceptJob(ctx, job.ID, agent.ID, now)
	if err != nil || !ok || accepted.State != JobAccepted || accepted.AgentName != "iris-box" {
		t.Fatalf("accept = %+v %v %v", accepted, ok, err)
	}
	if _, ok, _ := st.AcceptJob(ctx, job.ID, agent.ID, now); ok {
		t.Fatal("job accepted twice")
	}
	if err := st.SetJobRunner(ctx, job.ID, "labic-1-1"); err != nil {
		t.Fatal(err)
	}
	running, err := st.StartJob(ctx, 9100, "labic-1-1", now)
	if err != nil || running.State != JobRunning || running.StartedAt == nil {
		t.Fatalf("start = %+v %v", running, err)
	}
	if active, _ := st.AgentActiveJobs(ctx, agent.ID); active != 1 {
		t.Fatalf("active = %d", active)
	}
	for _, event := range []JobLedgerEntry{
		{JobID: job.ID, AgentID: agent.ID, Event: "prepared", RunnerName: "labic-1-1", EventKey: "1:prepared", OccurredAt: now},
		{JobID: job.ID, AgentID: agent.ID, Event: "started", RunnerName: "labic-1-1", EventKey: "1:started", OccurredAt: now},
		{JobID: job.ID, AgentID: agent.ID, Event: "finished", RunnerName: "labic-1-1", Result: "success", EventKey: "1:finished", OccurredAt: now},
	} {
		if inserted, err := st.AddJobLedger(ctx, event); err != nil || !inserted {
			t.Fatalf("ledger %s = %v %v", event.Event, inserted, err)
		}
	}
	if inserted, _ := st.AddJobLedger(ctx, JobLedgerEntry{
		JobID: job.ID, AgentID: agent.ID, Event: "finished", EventKey: "1:finished", OccurredAt: now,
	}); inserted {
		t.Fatal("duplicate ledger event inserted")
	}
	finished, err := st.FinishJob(ctx, 9100, JobCompleted, "success", now)
	if err != nil || finished.State != JobCompleted || finished.Conclusion != "success" {
		t.Fatalf("finish = %+v %v", finished, err)
	}
	listed, err := st.JobsByUser(ctx, user.ID, 10)
	if err != nil || len(listed) != 1 || listed[0].LedgerCount != 3 || listed[0].LastLedger != "finished" {
		t.Fatalf("listed = %+v %v", listed, err)
	}
	if ledger, err := st.JobLedger(ctx, job.ID); err != nil || len(ledger) != 3 {
		t.Fatalf("ledger = %+v %v", ledger, err)
	}

	if err := st.UpdateAgentCapabilities(ctx, agent.ID, "labic-linux-x64,linux", 4); err != nil {
		t.Fatal(err)
	}
	if loaded, _ := st.AgentByID(ctx, user.ID, agent.ID); loaded.Labels != "labic-linux-x64,linux" || loaded.MaxJobs != 4 {
		t.Fatalf("capabilities = %+v", loaded)
	}
	if err := st.UpsertAgentRunner(ctx, agent.ID, "labic-1-1", "iris/one", "labic-linux-x64", "running"); err != nil {
		t.Fatal(err)
	}
	if id, err := st.AgentIDByRunnerName(ctx, "labic-1-1"); err != nil || id != agent.ID {
		t.Fatalf("runner owner = %d %v", id, err)
	}
	runners, err := st.AgentRunnersByUser(ctx, user.ID)
	if err != nil || len(runners) != 1 || runners[0].Repository != "iris/one" {
		t.Fatalf("agent runners = %+v %v", runners, err)
	}
	if err := st.RecordRunnerEvent(ctx, RunnerEvent{
		UserID: user.ID, AgentID: agent.ID, RunnerName: "labic-1-1",
		Repository: "iris/one", Labels: "labic-linux-x64", Event: "started", OccurredAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if events, err := st.RunnerEventsByUser(ctx, user.ID, 10); err != nil || len(events) != 1 {
		t.Fatalf("runner events = %+v %v", events, err)
	}
	if _, owner, err := st.RepositoryForUser(ctx, user.ID, "iris/one"); err != nil || owner != 800 {
		t.Fatalf("repository owner = %d %v", owner, err)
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
	if inserted, _ := st.InsertWebhookDelivery(ctx, "delivery-1", "workflow_job", time.Now()); inserted {
		t.Fatal("duplicate delivery inserted")
	}

	second, err := st.UpsertJob(ctx, Job{
		GitHubJobID: 9101, RunID: 5101, UserID: user.ID, RepositoryID: repos[0].ID,
		InstallationGitHubID: 800, JobName: "test", Labels: "self-hosted,linux",
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := st.AcceptJob(ctx, second.ID, agent.ID, now); !ok {
		t.Fatal("second job not accepted")
	}
	if err := st.SetJobRunner(ctx, second.ID, "labic-1-1"); err != nil {
		t.Fatal(err)
	}
	if current, err := st.JobByRunnerName(ctx, "labic-1-1"); err != nil || current.ID != second.ID {
		t.Fatalf("job by runner = %+v %v", current, err)
	}
	if _, err := st.RevokeAgent(ctx, user.ID, agent.ID, now); err != nil {
		t.Fatal(err)
	}
	if failed, err := st.FailAgentJobs(ctx, agent.ID, now); err != nil || len(failed) != 1 {
		t.Fatalf("fail agent jobs = %v %v", failed, err)
	}
	loaded, err := st.JobByID(ctx, user.ID, second.ID)
	if err != nil || loaded.State != JobFailed || loaded.Conclusion != "agent_revoked" {
		t.Fatalf("job after revoke = %+v %v", loaded, err)
	}
}
