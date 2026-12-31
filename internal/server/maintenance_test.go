package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func TestReconcileStalePlatformJobs(t *testing.T) {
	h := capacityHarness(t)
	ctx := context.Background()
	h.app.cfg.StaleJobAfter = time.Hour
	h.seedCredits(t, 100)
	operator, err := h.store.UpsertUser(ctx, 950, "operator", "Operator", "")
	if err != nil {
		t.Fatal(err)
	}
	platform := enrollPlatformAgent(t, h, operator.ID, []string{"labic-linux-x64"}, 1)
	userAgent := h.enrollPoolAgent(t, []string{"labic-linux-x64"}, 1)
	repos, err := h.store.RepositoriesByUser(ctx, 1)
	if err != nil || len(repos) == 0 {
		t.Fatalf("repos = %v err = %v", repos, err)
	}
	base := time.Now()
	makeJob := func(githubID, agentID int64, started time.Time) store.Job {
		t.Helper()
		job, err := h.store.UpsertJob(ctx, store.Job{
			GitHubJobID: githubID, RunID: githubID - 1, UserID: 1, RepositoryID: repos[0].ID,
			InstallationGitHubID: 10, Labels: "self-hosted,linux", State: store.JobPending,
		}, base)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.store.SetJobAgent(ctx, job.ID, agentID); err != nil {
			t.Fatal(err)
		}
		if _, err := h.store.StartJob(ctx, githubID, "labic-7-1", started); err != nil {
			t.Fatal(err)
		}
		return job
	}
	oldPlatform := makeJob(60001, platform.AgentID, base.Add(-90*time.Minute))
	makeJob(60002, platform.AgentID, base.Add(-10*time.Minute))
	oldUser := makeJob(60003, userAgent.AgentID, base.Add(-90*time.Minute))

	reconciled, err := h.app.ReconcileStaleJobs(ctx, base)
	if err != nil || reconciled != 2 {
		t.Fatalf("reconciled = %d err = %v", reconciled, err)
	}
	stale := jobByGitHubID(t, h, 1, 60001)
	if stale.State != store.JobFailed || stale.Conclusion != "stale" || stale.FinishedAt == nil {
		t.Fatalf("stale job = %+v", stale)
	}
	recent := jobByGitHubID(t, h, 1, 60002)
	if recent.State != store.JobRunning {
		t.Fatalf("recent job = %+v", recent)
	}
	userStale := jobByGitHubID(t, h, 1, 60003)
	if userStale.State != store.JobFailed || userStale.Conclusion != "stale" {
		t.Fatalf("user stale job = %+v", userStale)
	}
	balance, err := h.store.Balance(ctx, 1)
	if err != nil || balance != 10 {
		t.Fatalf("balance = %d err = %v (want 100 - 90 minutes)", balance, err)
	}
	ledger, err := h.store.Ledger(ctx, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	var charged *store.LedgerEntry
	for i := range ledger {
		if ledger[i].JobID != nil && *ledger[i].JobID == oldPlatform.ID {
			charged = &ledger[i]
		}
	}
	if charged == nil || charged.DeltaCredits != -90 || charged.Minutes != 90 || charged.CreditsPerMinute != 1 {
		t.Fatalf("platform charge = %+v ledger = %+v", charged, ledger)
	}
	for _, entry := range ledger {
		if entry.JobID != nil && *entry.JobID == oldUser.ID {
			t.Fatalf("user agent job was billed: %+v", entry)
		}
	}
	// A second scan is a no-op and never charges twice.
	again, err := h.app.ReconcileStaleJobs(ctx, base)
	if err != nil || again != 0 {
		t.Fatalf("second reconcile = %d err = %v", again, err)
	}
	if balance, _ := h.store.Balance(ctx, 1); balance != 10 {
		t.Fatalf("balance after second scan = %d", balance)
	}
	events, _ := h.store.AuditByUser(ctx, 1, 50)
	actions := map[string]bool{}
	for _, event := range events {
		actions[event.Action] = true
	}
	if !actions["job_reconciled"] {
		t.Fatal("audit is missing job_reconciled")
	}
	if _, body := h.get(t, "/jobs"); !strings.Contains(body, "Stale") {
		t.Fatal("the page for jobs does not show the stale conclusion")
	}
}
