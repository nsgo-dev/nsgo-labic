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
	if _, err := pg.pool.Exec(ctx, `truncate users, installations, repositories, audit_events, sessions, machines, runners, agent_enroll_tokens, agents, agent_groups, webhook_deliveries restart identity cascade`); err != nil {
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
	if err := st.ReplaceRepositories(ctx, aliceInstall.ID, []Repository{
		{GitHubID: 1001, FullName: "alice/one"},
		{GitHubID: 1002, FullName: "alice/two"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceRepositories(ctx, aliceInstall.ID, []Repository{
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

func TestPostgresRunnerLifecycle(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	user, err := st.UpsertUser(ctx, 10, "carol", "Carol", "")
	if err != nil {
		t.Fatal(err)
	}
	installation, err := st.UpsertInstallation(ctx, user.ID, 300, "carol")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceRepositories(ctx, installation.ID, []Repository{{GitHubID: 3001, FullName: "carol/one"}}); err != nil {
		t.Fatal(err)
	}
	repos, err := st.RepositoriesByUser(ctx, user.ID)
	if err != nil || len(repos) != 1 {
		t.Fatalf("repos = %v %v", repos, err)
	}

	now := time.Now()
	runner, err := st.CreateRunner(ctx, user.ID, repos[0].ID, nil, "token-hash", "labic-linux-x64", now.Add(time.Hour), "user", "linux", 0)
	if err != nil {
		t.Fatal(err)
	}
	if runner.RepositoryFullName != "carol/one" || runner.InstallationGitHubID != 300 {
		t.Fatalf("runner = %+v", runner)
	}

	enrolled, err := st.EnrollRunner(ctx, "token-hash", "agent-hash", now)
	if err != nil || enrolled.State != RunnerEnrolled {
		t.Fatalf("enroll = %+v %v", enrolled, err)
	}
	if _, err := st.EnrollRunner(ctx, "token-hash", "agent-hash-2", now); err != ErrNotFound {
		t.Fatalf("second enroll = %v", err)
	}

	running, changed, err := st.Heartbeat(ctx, enrolled.ID, "agent-hash", RunnerRunning, now)
	if err != nil || !changed || running.State != RunnerRunning {
		t.Fatalf("running = %+v %v %v", running, changed, err)
	}
	if _, changed, err := st.Heartbeat(ctx, enrolled.ID, "agent-hash", RunnerRunning, now); err != nil || changed {
		t.Fatalf("keepalive = %v %v", changed, err)
	}
	completed, changed, err := st.Heartbeat(ctx, enrolled.ID, "agent-hash", RunnerCompleted, now)
	if err != nil || !changed || completed.State != RunnerCompleted || completed.FinishedAt == nil {
		t.Fatalf("completed = %+v %v %v", completed, changed, err)
	}
	if _, _, err := st.Heartbeat(ctx, enrolled.ID, "agent-hash", RunnerRunning, now); err != ErrNotFound {
		t.Fatalf("transition after completion = %v", err)
	}

	if count, err := st.ActiveRunnerCount(ctx, user.ID); err != nil || count != 0 {
		t.Fatalf("active = %d %v", count, err)
	}

	second, err := st.CreateRunner(ctx, user.ID, repos[0].ID, nil, "token-hash-2", "labic-linux-x64", now.Add(time.Hour), "user", "linux", 0)
	if err != nil {
		t.Fatal(err)
	}
	if count, _ := st.ActiveRunnerCount(ctx, user.ID); count != 1 {
		t.Fatalf("active after create = %d", count)
	}
	if _, err := st.RevokeRunner(ctx, user.ID, second.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.EnrollRunner(ctx, "token-hash-2", "agent-hash-3", now); err != ErrNotFound {
		t.Fatalf("revoked token enrolled: %v", err)
	}
	if err := st.ReleaseRunner(ctx, second.ID, now); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresMachines(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	user, err := st.UpsertUser(ctx, 20, "dana", "Dana", "")
	if err != nil {
		t.Fatal(err)
	}
	installation, err := st.UpsertInstallation(ctx, user.ID, 400, "dana")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceRepositories(ctx, installation.ID, []Repository{{GitHubID: 4001, FullName: "dana/one"}}); err != nil {
		t.Fatal(err)
	}
	repos, _ := st.RepositoriesByUser(ctx, user.ID)

	machine, err := st.CreateMachine(ctx, user.ID, "dana-box", "linux,x64", "machine-hash", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.MachineByTokenHash(ctx, "machine-hash"); err != nil {
		t.Fatalf("machine token lookup: %v", err)
	}

	now := time.Now()
	if _, err := st.CreateRunner(ctx, user.ID, repos[0].ID, &machine.ID, "", "labic-linux-x64", now.Add(time.Hour), "user", "linux", 0); err != nil {
		t.Fatal(err)
	}
	claimed, ok, err := st.ClaimRunner(ctx, machine.ID, "agent-hash", now)
	if err != nil || !ok || claimed.MachineName != "dana-box" {
		t.Fatalf("claim = %+v %v %v", claimed, ok, err)
	}
	if _, ok, err := st.ClaimRunner(ctx, machine.ID, "agent-hash-2", now); err != nil || ok {
		t.Fatalf("second claim = %v %v", ok, err)
	}

	if _, changed, err := st.Heartbeat(ctx, claimed.ID, "agent-hash", RunnerRunning, now); err != nil || !changed {
		t.Fatalf("running = %v %v", changed, err)
	}

	if _, err := st.CreateRunner(ctx, user.ID, repos[0].ID, &machine.ID, "", "labic-linux-x64", now.Add(time.Hour), "user", "linux", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RevokeMachine(ctx, user.ID, machine.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MachineByTokenHash(ctx, "machine-hash"); err != ErrNotFound {
		t.Fatalf("revoked machine still authenticates: %v", err)
	}
	runners, _ := st.RunnersByUser(ctx, user.ID)
	for _, runner := range runners {
		if runner.State != RunnerRevoked {
			t.Fatalf("runner %d = %s after revocation", runner.ID, runner.State)
		}
	}
	if _, ok, _ := st.ClaimRunner(ctx, machine.ID, "agent-hash-3", now); ok {
		t.Fatal("revoked machine claimed a runner")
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
	if err := st.ReplaceRepositories(ctx, installation.ID, []Repository{
		{GitHubID: 5001, FullName: "erin/one", Private: true},
		{GitHubID: 5002, FullName: "erin/two"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateMachine(ctx, user.ID, "erin-box", "linux", "machine-hash", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateCloudAccount(ctx, user.ID, "erin-gcp", "demo", "us-central1-a", "e2-standard-4", "projects/demo/global/images/runner", []byte("ciphertext"), time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := st.AddAudit(ctx, user.ID, "login", "erin"); err != nil {
		t.Fatal(err)
	}

	dump, err := st.Export(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if dump.Version != 1 || len(dump.Users) != 1 || len(dump.Repositories) != 2 || len(dump.Machines) != 1 || len(dump.CloudAccounts) != 1 || len(dump.Audit) != 1 {
		t.Fatalf("dump = %+v", dump)
	}
	raw, err := json.Marshal(dump)
	if err != nil {
		t.Fatal(err)
	}
	lower := string(raw)
	for _, forbidden := range []string{"token", "session", "private_key", "password"} {
		if strings.Contains(lower, forbidden) {
			t.Fatalf("dump contains %q", forbidden)
		}
	}

	if _, err := st.pool.Exec(ctx, `truncate users, installations, repositories, audit_events, sessions, machines, runners, webhook_deliveries restart identity cascade`); err != nil {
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
	if len(again.Users) != 1 || len(again.Installations) != 1 || len(again.Repositories) != 2 || len(again.Machines) != 1 || len(again.CloudAccounts) != 1 || len(again.Audit) != 1 {
		t.Fatalf("after import = %+v", again)
	}
	if again.Machines[0].Name != "erin-box" || again.Repositories[0].FullName != "erin/one" {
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
	account, err := st.CreateCloudAccount(ctx, user.ID, "gcp-builder", "demo", "us-central1-a", "e2-standard-4", "projects/demo/global/images/runner", []byte("ciphertext"), now)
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

	machine, err := st.CreateMachine(ctx, user.ID, "gcp-1", "linux", "token-hash", &account.ID)
	if err != nil {
		t.Fatal(err)
	}
	if machine.CloudAccountName != "gcp-builder" {
		t.Fatalf("machine = %+v", machine)
	}
	if err := st.SetMachineInstance(ctx, machine.ID, "labic-abc"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetMachineCleanupFailed(ctx, machine.ID, true); err != nil {
		t.Fatal(err)
	}
	machines, _ := st.MachinesByUser(ctx, user.ID)
	if machines[0].InstanceName != "labic-abc" || !machines[0].CleanupFailed {
		t.Fatalf("machine after update = %+v", machines[0])
	}

	if _, err := st.RevokeCloudAccount(ctx, user.ID, account.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.CloudAccountCredentials(ctx, user.ID, account.ID); err != ErrNotFound {
		t.Fatalf("revoked account kept credentials: %v", err)
	}
}

func TestPostgresBilling(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	user, err := st.UpsertUser(ctx, 50, "gina", "Gina", "")
	if err != nil {
		t.Fatal(err)
	}
	installation, err := st.UpsertInstallation(ctx, user.ID, 600, "gina")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceRepositories(ctx, installation.ID, []Repository{{GitHubID: 6001, FullName: "gina/one"}}); err != nil {
		t.Fatal(err)
	}
	repos, _ := st.RepositoriesByUser(ctx, user.ID)

	machine, err := st.CreateSystemMachine(ctx, "platform-linux", "linux", "linux", "system-hash")
	if err != nil {
		t.Fatal(err)
	}
	if !machine.System || machine.UserID != 0 {
		t.Fatalf("system machine = %+v", machine)
	}
	if machines, _ := st.MachinesByUser(ctx, user.ID); len(machines) != 0 {
		t.Fatalf("system machine visible to the user: %+v", machines)
	}
	if systems, _ := st.SystemMachines(ctx); len(systems) != 1 {
		t.Fatalf("system machines = %+v", systems)
	}

	now := time.Now()
	runner, err := st.CreateRunner(ctx, user.ID, repos[0].ID, &machine.ID, "", "labic-linux", now.Add(time.Hour), "platform", "linux", 1)
	if err != nil {
		t.Fatal(err)
	}
	if runner.ComputeSource != "platform" || runner.CreditsPerMinute != 1 {
		t.Fatalf("runner = %+v", runner)
	}

	if err := st.AddCredits(ctx, user.ID, 10, "", 0, 0, "grant", nil); err != nil {
		t.Fatal(err)
	}
	if balance, _ := st.Balance(ctx, user.ID); balance != 10 {
		t.Fatalf("balance = %d", balance)
	}
	if err := st.AddCredits(ctx, user.ID, -1, "linux", 1, 1, "runner time", &runner.ID); err != nil {
		t.Fatal(err)
	}
	if balance, _ := st.Balance(ctx, user.ID); balance != 9 {
		t.Fatalf("balance after charge = %d", balance)
	}
	if err := st.RecordRunnerBilling(ctx, runner.ID, 1, 1); err != nil {
		t.Fatal(err)
	}
	loaded, err := st.RunnerByID(ctx, user.ID, runner.ID)
	if err != nil || loaded.BilledMinutes != 1 || loaded.BilledCredits != 1 {
		t.Fatalf("runner billing = %+v %v", loaded, err)
	}
	entries, err := st.Ledger(ctx, user.ID, 10)
	if err != nil || len(entries) != 2 || entries[0].DeltaCredits != -1 || entries[1].DeltaCredits != 10 {
		t.Fatalf("ledger = %+v %v", entries, err)
	}
	if found, err := st.UserByLogin(ctx, "GINA"); err != nil || found.ID != user.ID {
		t.Fatalf("user by login = %+v %v", found, err)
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
	if err := st.ReplaceRepositories(ctx, installation.ID, []Repository{{GitHubID: 8001, FullName: "iris/one"}}); err != nil {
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
	if inserted, err := st.InsertWebhookDelivery(ctx, "delivery-1", "workflow_job"); err != nil || !inserted {
		t.Fatalf("delivery = %v %v", inserted, err)
	}
	if inserted, _ := st.InsertWebhookDelivery(ctx, "delivery-1", "workflow_job"); inserted {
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

func TestPostgresAgentRunnerDispatch(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()

	user, err := st.UpsertUser(ctx, 60, "helen", "Helen", "")
	if err != nil {
		t.Fatal(err)
	}
	installation, err := st.UpsertInstallation(ctx, user.ID, 700, "helen")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceRepositories(ctx, installation.ID, []Repository{{GitHubID: 7001, FullName: "helen/one"}}); err != nil {
		t.Fatal(err)
	}
	repos, _ := st.RepositoriesByUser(ctx, user.ID)
	agent, err := st.CreateAgent(ctx, Agent{
		UserID: user.ID, Name: "helen-box", Tags: "linux,x64", OS: "linux", Arch: "x64",
	}, "agent-hash")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	runner, err := st.CreateAgentRunner(ctx, user.ID, repos[0].ID, agent.ID, "labic-linux-x64", now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if runner.AgentID == nil || *runner.AgentID != agent.ID || runner.AgentName != "helen-box" {
		t.Fatalf("created runner = %+v", runner)
	}

	claimed, ok, err := st.ClaimAgentRunner(ctx, agent.ID, "agent-token-hash", now)
	if err != nil || !ok || claimed.ID != runner.ID || claimed.State != RunnerEnrolled || claimed.DispatchedAt == nil {
		t.Fatalf("claim = %+v %v %v", claimed, ok, err)
	}
	if active, err := st.ActiveAgentRunner(ctx, agent.ID); err != nil || !active {
		t.Fatalf("active = %v %v", active, err)
	}
	if _, ok, err := st.ClaimAgentRunner(ctx, agent.ID, "agent-token-hash-2", now); err != nil || ok {
		t.Fatalf("second claim = %v %v", ok, err)
	}
	if err := st.ReleaseAgentRunner(ctx, runner.ID, "wrong-agent-token-hash", now); err != nil {
		t.Fatal(err)
	}
	if still, _ := st.RunnerByID(ctx, user.ID, runner.ID); still.State != RunnerEnrolled {
		t.Fatalf("wrong release token changed runner: %+v", still)
	}
	if err := st.ReleaseAgentRunner(ctx, runner.ID, "agent-token-hash", now); err != nil {
		t.Fatal(err)
	}
	released, err := st.RunnerByID(ctx, user.ID, runner.ID)
	if err != nil || released.State != RunnerPending || released.DispatchedAt != nil {
		t.Fatalf("released runner = %+v %v", released, err)
	}

	claimed, ok, err = st.ClaimAgentRunner(ctx, agent.ID, "agent-token-hash-3", now)
	if err != nil || !ok {
		t.Fatalf("reclaim = %+v %v %v", claimed, ok, err)
	}
	if _, changed, err := st.Heartbeat(ctx, claimed.ID, "agent-token-hash-3", RunnerRunning, now); err != nil || !changed {
		t.Fatalf("running = %v %v", changed, err)
	}
	if _, changed, err := st.Heartbeat(ctx, claimed.ID, "agent-token-hash-3", RunnerCompleted, now); err != nil || !changed {
		t.Fatalf("completed = %v %v", changed, err)
	}

	second, err := st.CreateAgentRunner(ctx, user.ID, repos[0].ID, agent.ID, "labic-linux-x64", now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := st.ClaimAgentRunner(ctx, agent.ID, "agent-token-hash-4", now); err != nil || !ok {
		t.Fatalf("claim second = %v %v", ok, err)
	}
	if _, err := st.RevokeAgent(ctx, user.ID, agent.ID, now); err != nil {
		t.Fatal(err)
	}
	revoked, err := st.RunnerByID(ctx, user.ID, second.ID)
	if err != nil || revoked.State != RunnerRevoked {
		t.Fatalf("runner after revoke = %+v %v", revoked, err)
	}
	if active, _ := st.ActiveAgentRunner(ctx, agent.ID); active {
		t.Fatal("revoked agent kept an active runner")
	}
}
