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
