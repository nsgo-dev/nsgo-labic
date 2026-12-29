package store

import (
	"context"
	"testing"
	"time"
)

func TestPostgresPlatformAgentsAndJobBilling(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	now := time.Now()

	operator, err := st.UpsertUser(ctx, 600, "operator", "Operator", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateAgentEnrollToken(ctx, operator.ID, "platform-hash", now.Add(time.Hour), "platform"); err != nil {
		t.Fatal(err)
	}
	token, err := st.ConsumeAgentEnrollToken(ctx, "platform-hash", now)
	if err != nil || token.Source != "platform" {
		t.Fatalf("token = %+v err = %v", token, err)
	}
	agent, err := st.CreateAgent(ctx, Agent{
		UserID: operator.ID, Source: "platform", Name: "platform-box",
		OS: "linux", Arch: "x64", MaxJobs: 1,
	}, "agent-hash")
	if err != nil {
		t.Fatal(err)
	}
	platform, err := st.PlatformAgents(ctx)
	if err != nil || len(platform) != 1 || platform[0].ID != agent.ID || platform[0].Source != "platform" {
		t.Fatalf("platform agents = %+v err = %v", platform, err)
	}
	record, err := st.AgentRecord(ctx, agent.ID)
	if err != nil || record.Source != "platform" {
		t.Fatalf("record = %+v err = %v", record, err)
	}

	alice, err := st.UpsertUser(ctx, 601, "alice", "Alice", "")
	if err != nil {
		t.Fatal(err)
	}
	installation, err := st.UpsertInstallation(ctx, alice.ID, 10, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceRepositories(ctx, alice.ID, installation.ID, []Repository{
		{GitHubID: 101, FullName: "acme/one"},
	}); err != nil {
		t.Fatal(err)
	}
	repo, ownerID, gitHubInstallation, err := st.RepositoryDispatch(ctx, "acme/one")
	if err != nil || ownerID != alice.ID || gitHubInstallation != 10 || repo.FullName != "acme/one" {
		t.Fatalf("dispatch repo = %+v owner = %d inst = %d err = %v", repo, ownerID, gitHubInstallation, err)
	}
	job, err := st.UpsertJob(ctx, Job{
		GitHubJobID: 777, RunID: 776, UserID: alice.ID, RepositoryID: repo.ID,
		InstallationGitHubID: 10, Labels: "self-hosted,linux", State: JobPending,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	start := now.Add(-61 * time.Second)
	if _, err := st.StartJob(ctx, 777, "labic-1-1", start); err != nil {
		t.Fatal(err)
	}
	if _, err := st.FinishJob(ctx, 777, JobCompleted, "success", now); err != nil {
		t.Fatal(err)
	}
	charged, err := st.ChargeJobUsage(ctx, job.ID, alice.ID, -2, 2, 1, "linux")
	if err != nil || !charged {
		t.Fatalf("charge = %v err = %v", charged, err)
	}
	again, err := st.ChargeJobUsage(ctx, job.ID, alice.ID, -2, 2, 1, "linux")
	if err != nil || again {
		t.Fatalf("second charge = %v err = %v", again, err)
	}
	balance, err := st.Balance(ctx, alice.ID)
	if err != nil || balance != -2 {
		t.Fatalf("balance = %d err = %v", balance, err)
	}
	billed, err := st.JobRecord(ctx, job.ID)
	if err != nil || billed.BilledMinutes != 2 || billed.BilledCredits != -2 {
		t.Fatalf("billed job = %+v err = %v", billed, err)
	}
	ledger, err := st.Ledger(ctx, alice.ID, 5)
	if err != nil || len(ledger) != 1 || ledger[0].JobID == nil || *ledger[0].JobID != job.ID || ledger[0].DeltaCredits != -2 {
		t.Fatalf("ledger = %+v err = %v", ledger, err)
	}
}
