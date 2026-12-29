package store

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestPostgresPagination(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	now := time.Now()

	user, err := st.UpsertUser(ctx, 800, "pager", "Pager", "")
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

	agentIDs := []int64{}
	for i := 0; i < 3; i++ {
		agent, err := st.CreateAgent(ctx, Agent{
			UserID: user.ID, Name: fmt.Sprintf("agent-%d", i), Source: "user",
			OS: "linux", Arch: "x64", MaxJobs: 1,
		}, fmt.Sprintf("hash-%d", i))
		if err != nil {
			t.Fatal(err)
		}
		agentIDs = append(agentIDs, agent.ID)
	}
	page, total, err := st.AgentsPageByUser(ctx, user.ID, 2, 0)
	if err != nil || total != 3 || len(page) != 2 || page[0].ID <= page[1].ID {
		t.Fatalf("agents page 1 = %+v total %d err %v", page, total, err)
	}
	page, total, err = st.AgentsPageByUser(ctx, user.ID, 2, 2)
	if err != nil || total != 3 || len(page) != 1 {
		t.Fatalf("agents page 2 = %+v total %d err %v", page, total, err)
	}
	page, total, err = st.AgentsPageByUser(ctx, user.ID, 2, 10)
	if err != nil || total != 3 || len(page) != 0 {
		t.Fatalf("agents past end = %+v total %d err %v", page, total, err)
	}

	for i := 0; i < 5; i++ {
		if _, err := st.UpsertJob(ctx, Job{
			GitHubJobID: int64(30000 + i), RunID: int64(20000 + i), UserID: user.ID,
			RepositoryID: repos[0].ID, InstallationGitHubID: 10,
			Labels: "self-hosted", State: JobPending,
		}, now); err != nil {
			t.Fatal(err)
		}
	}
	jobsPage, total, err := st.JobsPageByUser(ctx, user.ID, 2, 0)
	if err != nil || total != 5 || len(jobsPage) != 2 || jobsPage[0].ID <= jobsPage[1].ID {
		t.Fatalf("jobs page 1 = %+v total %d err %v", jobsPage, total, err)
	}
	jobsPage, total, err = st.JobsPageByUser(ctx, user.ID, 2, 4)
	if err != nil || total != 5 || len(jobsPage) != 1 {
		t.Fatalf("jobs page 3 = %+v total %d err %v", jobsPage, total, err)
	}
	if _, err := st.StartJob(ctx, 30000, "labic-1-1", now); err != nil {
		t.Fatal(err)
	}
	active, err := st.ActiveJobsByUser(ctx, user.ID)
	if err != nil || len(active) != 1 || active[0].GitHubJobID != 30000 {
		t.Fatalf("active jobs = %+v err %v", active, err)
	}

	for i := 0; i < 4; i++ {
		if err := st.AddAudit(ctx, user.ID, "test_action", fmt.Sprintf("s-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	auditPage, total, err := st.AuditPageByUser(ctx, user.ID, 3, 0)
	if err != nil || total != 4 || len(auditPage) != 3 || auditPage[0].ID <= auditPage[1].ID {
		t.Fatalf("audit page 1 = %+v total %d err %v", auditPage, total, err)
	}
	auditPage, total, err = st.AuditPageByUser(ctx, user.ID, 3, 3)
	if err != nil || total != 4 || len(auditPage) != 1 {
		t.Fatalf("audit page 2 = %+v total %d err %v", auditPage, total, err)
	}

	jobID := jobsPage[0].ID
	for i := 0; i < 3; i++ {
		if _, err := st.AddJobLedger(ctx, JobLedgerEntry{
			JobID: jobID, AgentID: agentIDs[0], Event: "started", RunnerName: "labic-1-1",
			EventKey: fmt.Sprintf("ev-%d", i), OccurredAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	ledgerPage, total, err := st.JobLedgerPage(ctx, jobID, 2, 0)
	if err != nil || total != 3 || len(ledgerPage) != 2 || ledgerPage[0].ID >= ledgerPage[1].ID {
		t.Fatalf("ledger page 1 = %+v total %d err %v", ledgerPage, total, err)
	}
	ledgerPage, total, err = st.JobLedgerPage(ctx, jobID, 2, 2)
	if err != nil || total != 3 || len(ledgerPage) != 1 {
		t.Fatalf("ledger page 2 = %+v total %d err %v", ledgerPage, total, err)
	}
}
