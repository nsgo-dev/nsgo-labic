package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestPostgresCloudAgents(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	now := time.Now()
	user, err := st.UpsertUser(ctx, 700, "alice", "Alice", "")
	if err != nil {
		t.Fatal(err)
	}
	account, err := st.CreateCloudAccount(ctx, user.ID, "gcp-builder", "demo-project", "us-central1-a",
		"e2-standard-4", "projects/demo/global/images/runner", "", "", []byte("cipher"), now)
	if err != nil {
		t.Fatal(err)
	}
	placeholder, err := st.CreateCloudAgentPlaceholder(ctx, user.ID, account.ID, "labic-abc123", "labic-linux-x64", 2)
	if err != nil {
		t.Fatal(err)
	}
	if placeholder.Source != "cloud" || placeholder.CloudAccountID == nil || *placeholder.CloudAccountID != account.ID ||
		placeholder.InstanceName != "labic-abc123" || placeholder.MaxJobs != 2 {
		t.Fatalf("placeholder = %+v", placeholder)
	}
	open, err := st.CloudAgentsByAccount(ctx, account.ID)
	if err != nil || len(open) != 1 || open[0].ID != placeholder.ID {
		t.Fatalf("open cloud agents = %+v err = %v", open, err)
	}
	if _, err := st.CreateCloudEnrollToken(ctx, user.ID, account.ID, "labic-abc123", "cloud-token-hash", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	token, err := st.ConsumeAgentEnrollToken(ctx, "cloud-token-hash", now)
	if err != nil || token.Source != "cloud" || token.CloudAccountID == nil || *token.CloudAccountID != account.ID ||
		token.InstanceName != "labic-abc123" {
		t.Fatalf("token = %+v err = %v", token, err)
	}
	claimed, err := st.ClaimCloudAgent(ctx, account.ID, "labic-abc123", Agent{
		Source: "cloud", Name: "alice-box", OS: "linux", Arch: "x64", MaxJobs: 2,
		Labels: "labic-linux-x64", Tags: "linux,x64",
		MemoryTotalBytes: 16 << 30, DiskTotalBytes: 500 << 30,
	}, "agent-token-hash")
	if err != nil || claimed.ID != placeholder.ID || claimed.Name != "alice-box" || claimed.MemoryTotalBytes != 16<<30 {
		t.Fatalf("claimed = %+v err = %v", claimed, err)
	}
	if _, err := st.ClaimCloudAgent(ctx, account.ID, "labic-abc123", Agent{Source: "cloud", Name: "again"}, "other-hash"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second claim error = %v", err)
	}
	if err := st.SetAgentCleanupFailed(ctx, placeholder.ID, true); err != nil {
		t.Fatal(err)
	}
	if agent, _ := st.AgentRecord(ctx, placeholder.ID); !agent.CleanupFailed {
		t.Fatalf("cleanup flag = %+v", agent)
	}
	if _, err := st.RevokeAgent(ctx, user.ID, placeholder.ID, now); err != nil {
		t.Fatal(err)
	}
	if open, _ := st.CloudAgentsByAccount(ctx, account.ID); len(open) != 0 {
		t.Fatalf("revoked agent still listed as open: %+v", open)
	}
}
