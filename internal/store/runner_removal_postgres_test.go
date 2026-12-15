package store

import (
	"context"
	"testing"
	"time"
)

func TestPostgresRunnerRemoval(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	now := time.Now()
	user, err := st.UpsertUser(ctx, 820, "remover", "Rem", "")
	if err != nil {
		t.Fatal(err)
	}
	agent, err := st.CreateAgent(ctx, Agent{UserID: user.ID, Name: "box", Source: "user", OS: "linux", Arch: "x64", MaxJobs: 1}, "agent-hash-removal")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertAgentRunner(ctx, agent.ID, "labic-7-1", "acme/one", "self-hosted,linux", "started"); err != nil {
		t.Fatal(err)
	}
	row, err := st.AgentRunner(ctx, agent.ID, "labic-7-1")
	if err != nil || row.Repository != "acme/one" || row.RemovalState != "" {
		t.Fatalf("row = %+v err = %v", row, err)
	}
	if err := st.SetAgentRunnerRemoval(ctx, agent.ID, "labic-7-1", "failed", "permission denied", now); err != nil {
		t.Fatal(err)
	}
	row, err = st.AgentRunner(ctx, agent.ID, "labic-7-1")
	if err != nil || row.RemovalState != "failed" || row.RemovalError != "permission denied" || row.RemovedAt != nil {
		t.Fatalf("failed row = %+v err = %v", row, err)
	}
	pending, err := st.AgentRunnersPendingRemovalByUser(ctx, user.ID)
	if err != nil || len(pending) != 1 || pending[0].RunnerName != "labic-7-1" {
		t.Fatalf("pending = %+v err = %v", pending, err)
	}
	if err := st.SetAgentRunnerRemoval(ctx, agent.ID, "labic-7-1", "removed", "", now); err != nil {
		t.Fatal(err)
	}
	row, _ = st.AgentRunner(ctx, agent.ID, "labic-7-1")
	if row.RemovalState != "removed" || row.RemovedAt == nil {
		t.Fatalf("removed row = %+v", row)
	}
	if pending, _ := st.AgentRunnersPendingRemovalByUser(ctx, user.ID); len(pending) != 0 {
		t.Fatalf("pending after removal = %+v", pending)
	}
	// A new registration for the same runner name clears the removal state.
	if err := st.UpsertAgentRunner(ctx, agent.ID, "labic-7-1", "acme/one", "self-hosted,linux", "started"); err != nil {
		t.Fatal(err)
	}
	row, _ = st.AgentRunner(ctx, agent.ID, "labic-7-1")
	if row.RemovalState != "" || row.RemovedAt != nil {
		t.Fatalf("re-registered row = %+v", row)
	}
	byAgent, err := st.AgentRunnersByAgent(ctx, agent.ID)
	if err != nil || len(byAgent) != 1 {
		t.Fatalf("by agent = %+v err = %v", byAgent, err)
	}
}
