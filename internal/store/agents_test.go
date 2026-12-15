package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestNormalizeArch(t *testing.T) {
	cases := map[string]string{
		"amd64":   "x64",
		"x86_64":  "x64",
		"X64":     "x64",
		"arm64":   "arm64",
		"aarch64": "arm64",
		"riscv":   "unknown",
	}
	for input, want := range cases {
		if got := NormalizeArch(input); got != want {
			t.Errorf("NormalizeArch(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestMemoryTierBoundaries(t *testing.T) {
	gib := int64(1 << 30)
	cases := []struct {
		bytes int64
		want  string
	}{
		{0, "mem-unknown"},
		{5 * gib, "mem-4g"},
		{6*gib - 1, "mem-4g"},
		{6 * gib, "mem-8g"},
		{12*gib - 1, "mem-8g"},
		{12 * gib, "mem-16g"},
		{15*gib + gib/2, "mem-16g"},
		{24 * gib, "mem-32g"},
		{48 * gib, "mem-64g"},
		{96 * gib, "mem-128g"},
		{1024 * gib, "mem-128g"},
	}
	for _, c := range cases {
		if got := MemoryTier(c.bytes); got != c.want {
			t.Errorf("MemoryTier(%d) = %q, want %q", c.bytes, got, c.want)
		}
	}
}

func TestAgentTagsAreStable(t *testing.T) {
	tags := AgentTags("Linux", "AMD64", "NVMe", 16*(1<<30))
	if tags != "linux,x64,mem-16g,disk-nvme" {
		t.Fatalf("tags = %q", tags)
	}
	if again := AgentTags("linux", "amd64", "nvme", 16*(1<<30)); again != tags {
		t.Fatalf("tags changed: %q vs %q", tags, again)
	}
}

func TestMemoryAgentLifecycle(t *testing.T) {
	st := NewMemory()
	ctx := context.Background()
	alice, err := st.UpsertUser(ctx, 1, "alice", "Alice", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUser(ctx, 2, "bob", "Bob", "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()

	if _, err := st.CreateAgentEnrollToken(ctx, alice.ID, "enroll-hash", now.Add(time.Hour), "user"); err != nil {
		t.Fatal(err)
	}
	consumed, err := st.ConsumeAgentEnrollToken(ctx, "enroll-hash", now)
	_ = consumed
	if err != nil {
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
	if _, err := st.CreateAgentGroup(ctx, bob.ID, "build-pool"); err != nil {
		t.Fatalf("same name for another user: %v", err)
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
	if agent.GroupName != group.Name {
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
	if loaded.CPUPercent != 12.5 || loaded.MemoryUsedBytes != 4<<30 || loaded.MetricsAt == nil {
		t.Fatalf("metrics not recorded: %+v", loaded)
	}

	if _, err := st.AssignAgentGroup(ctx, bob.ID, agent.ID, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob assigned alice's agent: %v", err)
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

func TestMemoryAgentRunnerDispatch(t *testing.T) {
	st := NewMemory()
	ctx := context.Background()
	now := time.Now()
	user, err := st.UpsertUser(ctx, 1, "alice", "Alice", "")
	if err != nil {
		t.Fatal(err)
	}
	installation, err := st.UpsertInstallation(ctx, user.ID, 10, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceRepositories(ctx, installation.ID, []Repository{{GitHubID: 101, FullName: "acme/one"}}); err != nil {
		t.Fatal(err)
	}
	repos, _ := st.RepositoriesByUser(ctx, user.ID)
	agent, err := st.CreateAgent(ctx, Agent{
		UserID: user.ID, Name: "alice-box", Tags: "linux,x64", OS: "linux", Arch: "x64",
	}, "agent-hash")
	if err != nil {
		t.Fatal(err)
	}

	runner, err := st.CreateAgentRunner(ctx, user.ID, repos[0].ID, agent.ID, "labic-linux-x64", now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if runner.State != RunnerPending || runner.AgentID == nil || *runner.AgentID != agent.ID || runner.AgentName != "alice-box" {
		t.Fatalf("created runner = %+v", runner)
	}
	if active, err := st.ActiveAgentRunner(ctx, agent.ID); err != nil || active {
		t.Fatalf("active before claim = %v %v", active, err)
	}

	claimed, ok, err := st.ClaimAgentRunner(ctx, agent.ID, "agent-token-hash", now)
	if err != nil || !ok || claimed.ID != runner.ID || claimed.State != RunnerEnrolled || claimed.DispatchedAt == nil {
		t.Fatalf("claim = %+v %v %v", claimed, ok, err)
	}
	if active, err := st.ActiveAgentRunner(ctx, agent.ID); err != nil || !active {
		t.Fatalf("active after claim = %v %v", active, err)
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
	if err != nil || released.State != RunnerPending || released.DispatchedAt != nil || released.EnrolledAt != nil {
		t.Fatalf("released runner = %+v %v", released, err)
	}
	if active, _ := st.ActiveAgentRunner(ctx, agent.ID); active {
		t.Fatal("released runner kept the agent busy")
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
	if active, _ := st.ActiveAgentRunner(ctx, agent.ID); active {
		t.Fatal("completed runner kept the agent busy")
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
		t.Fatalf("runner after agent revoke = %+v %v", revoked, err)
	}
	if _, ok, _ := st.ClaimAgentRunner(ctx, agent.ID, "agent-token-hash-5", now); ok {
		t.Fatal("revoked agent claimed a runner")
	}
}

func TestMemoryAgentRunnerConcurrentClaim(t *testing.T) {
	st := NewMemory()
	ctx := context.Background()
	now := time.Now()
	user, err := st.UpsertUser(ctx, 1, "alice", "Alice", "")
	if err != nil {
		t.Fatal(err)
	}
	installation, err := st.UpsertInstallation(ctx, user.ID, 10, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceRepositories(ctx, installation.ID, []Repository{{GitHubID: 101, FullName: "acme/one"}}); err != nil {
		t.Fatal(err)
	}
	repos, _ := st.RepositoriesByUser(ctx, user.ID)
	agent, err := st.CreateAgent(ctx, Agent{UserID: user.ID, Name: "alice-box", Tags: "linux,x64", OS: "linux", Arch: "x64"}, "agent-hash")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAgentRunner(ctx, user.ID, repos[0].ID, agent.ID, "labic-linux-x64", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	type result struct {
		ok  bool
		err error
	}
	results := make(chan result, 8)
	for i := 0; i < 8; i++ {
		go func(i int) {
			_, ok, err := st.ClaimAgentRunner(ctx, agent.ID, "agent-token-"+string(rune('a'+i)), now)
			results <- result{ok: ok, err: err}
		}(i)
	}
	claimed := 0
	for i := 0; i < 8; i++ {
		result := <-results
		if result.err != nil {
			t.Fatal(result.err)
		}
		if result.ok {
			claimed++
		}
	}
	if claimed != 1 {
		t.Fatalf("concurrent claims = %d, want 1", claimed)
	}
}
