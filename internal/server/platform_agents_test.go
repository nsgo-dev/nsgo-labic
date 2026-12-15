package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func enrollPlatformAgent(t *testing.T, h *harness, ownerID int64, labels []string, maxJobs int) agentEnrollResponse {
	t.Helper()
	raw, err := randomToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.CreateAgentEnrollToken(context.Background(), ownerID, hashToken(raw),
		time.Now().Add(time.Hour), "platform"); err != nil {
		t.Fatal(err)
	}
	payload := testAgentProfile()
	payload.Token = raw
	payload.Labels = labels
	payload.MaxJobs = maxJobs
	resp, body := h.postAgentJSON(t, "/api/v1/agent-enroll", "", payload)
	if resp.StatusCode != 200 {
		t.Fatalf("platform enroll = %d: %s", resp.StatusCode, body)
	}
	var out agentEnrollResponse
	if err := jsonUnmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func jsonUnmarshal(body string, out any) error {
	return json.Unmarshal([]byte(body), out)
}

func TestPlatformAgentSourceAndVisibility(t *testing.T) {
	h := capacityHarness(t)
	ctx := context.Background()
	operator, err := h.store.UpsertUser(ctx, 900, "operator", "Operator", "")
	if err != nil {
		t.Fatal(err)
	}
	agent := enrollPlatformAgent(t, h, operator.ID, []string{"labic-linux-x64"}, 1)
	stored, err := h.store.AgentRecord(ctx, agent.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Source != "platform" {
		t.Fatalf("source = %q", stored.Source)
	}
	platform, err := h.store.PlatformAgents(ctx)
	if err != nil || len(platform) != 1 || platform[0].ID != agent.AgentID {
		t.Fatalf("platform agents = %+v err = %v", platform, err)
	}
	// The tenant must not see the operator's platform agent in its own list.
	visible, _ := h.agentsAPI(t)
	if len(visible) != 0 {
		t.Fatalf("tenant sees %d platform agents", len(visible))
	}
}

func TestPlatformAgentBadgeOnOperatorDashboard(t *testing.T) {
	h := capacityHarness(t)
	alice, err := h.store.UserByLogin(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	enrollPlatformAgent(t, h, alice.ID, []string{"labic-linux-x64"}, 1)
	_, body := h.get(t, "/dashboard")
	if !strings.Contains(body, `class="pill">platform</span>`) {
		t.Fatal("dashboard has no platform badge for a platform agent")
	}
}

func TestPlatformAgentServesTenantPoolAndBillsJob(t *testing.T) {
	h := capacityHarness(t)
	ctx := context.Background()
	h.seedCredits(t, 10)
	operator, err := h.store.UpsertUser(ctx, 901, "operator", "Operator", "")
	if err != nil {
		t.Fatal(err)
	}
	agent := enrollPlatformAgent(t, h, operator.ID, []string{"labic-linux-x64"}, 1)
	conn, _, err := h.dialAgent(t, agent.AgentToken)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.CloseNow()

	labels := []string{"self-hosted", "linux", "labic-linux-x64"}
	if resp, _ := h.postWebhook(t, "workflow_job", "p-queue", webhookJob("queued", 9601, labels, "", "")); resp.StatusCode != 202 {
		t.Fatalf("queued = %d", resp.StatusCode)
	}
	req := readCapacityRequest(t, conn)
	if req.Repository != "acme/one" || req.Desired != 1 {
		t.Fatalf("capacity request = %+v", req)
	}
	sendAgentMessage(t, conn, "capacity.accepted", capacityAckPayload{
		Repository: req.Repository, Labels: req.Labels, Count: 1,
	})
	key := poolKey("acme/one", labels)
	waitAllocation(t, h, agent.AgentID, key, 1)

	// The platform agent may prepare the allocated pool, not other repositories.
	resp, body := h.postAgentJSON(t, "/api/v1/agents/runners/prepare", agent.AgentToken, map[string]any{
		"repository": "acme/one", "labels": labels,
	})
	if resp.StatusCode != 200 || !strings.Contains(body, "registration_token") {
		t.Fatalf("prepare = %d: %s", resp.StatusCode, body)
	}
	resp, _ = h.postAgentJSON(t, "/api/v1/agents/runners/prepare", agent.AgentToken, map[string]any{
		"repository": "acme/unallocated", "labels": labels,
	})
	if resp.StatusCode != 403 {
		t.Fatalf("unallocated prepare = %d", resp.StatusCode)
	}

	runnerName := "labic-7-1"
	if resp := h.reportRunnerEvent(t, agent.AgentToken, runnerName, "acme/one", labels, "started"); resp.StatusCode != 204 {
		t.Fatalf("runner event = %d", resp.StatusCode)
	}
	start := time.Now().Add(-61 * time.Second).UTC().Truncate(time.Second)
	started := webhookJob("in_progress", 9601, labels, "", runnerName)
	started["workflow_job"].(map[string]any)["started_at"] = start.Format(time.RFC3339)
	if resp, _ := h.postWebhook(t, "workflow_job", "p-start", started); resp.StatusCode != 202 {
		t.Fatalf("started webhook = %d", resp.StatusCode)
	}
	job := jobByGitHubID(t, h, 1, 9601)
	if job.State != store.JobRunning || job.AgentID == nil || *job.AgentID != agent.AgentID {
		t.Fatalf("started job = %+v", job)
	}

	finished := webhookJob("completed", 9601, nil, "success", runnerName)
	finished["workflow_job"].(map[string]any)["completed_at"] = start.Add(61 * time.Second).Format(time.RFC3339)
	if resp, _ := h.postWebhook(t, "workflow_job", "p-done", finished); resp.StatusCode != 202 {
		t.Fatalf("completed webhook = %d", resp.StatusCode)
	}
	job = jobByGitHubID(t, h, 1, 9601)
	if job.State != store.JobCompleted || job.BilledMinutes != 2 || job.BilledCredits != -2 {
		t.Fatalf("billed job = %+v", job)
	}
	balance, err := h.store.Balance(ctx, 1)
	if err != nil || balance != 8 {
		t.Fatalf("balance = %d err = %v", balance, err)
	}
	ledger, err := h.store.Ledger(ctx, 1, 5)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entry := range ledger {
		if entry.JobID != nil && *entry.JobID == job.ID {
			found = true
			if entry.DeltaCredits != -2 || entry.Minutes != 2 || entry.CreditsPerMinute != 1 || entry.Reason != "job time" {
				t.Fatalf("ledger entry = %+v", entry)
			}
		}
	}
	if !found {
		t.Fatalf("ledger has no job charge: %+v", ledger)
	}

	// A repeated completion delivery must not charge twice.
	again := webhookJob("completed", 9601, nil, "success", runnerName)
	again["workflow_job"].(map[string]any)["completed_at"] = start.Add(61 * time.Second).Format(time.RFC3339)
	h.postWebhook(t, "workflow_job", "p-done-again", again)
	if balance, _ := h.store.Balance(ctx, 1); balance != 8 {
		t.Fatalf("balance after duplicate = %d", balance)
	}

	// The job belongs to the tenant, not to the platform agent's owner.
	if jobs, _ := h.store.JobsByUser(ctx, operator.ID, 10); len(jobs) != 0 {
		t.Fatalf("operator sees tenant jobs: %+v", jobs)
	}
}

func TestPlatformCapacityNeedsCredits(t *testing.T) {
	h := capacityHarness(t)
	ctx := context.Background()
	operator, err := h.store.UpsertUser(ctx, 902, "operator", "Operator", "")
	if err != nil {
		t.Fatal(err)
	}
	agent := enrollPlatformAgent(t, h, operator.ID, []string{"labic-linux-x64"}, 1)
	conn, _, err := h.dialAgent(t, agent.AgentToken)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.CloseNow()

	labels := []string{"self-hosted", "linux", "labic-linux-x64"}
	if resp, _ := h.postWebhook(t, "workflow_job", "c-queue", webhookJob("queued", 9611, labels, "", "")); resp.StatusCode != 202 {
		t.Fatalf("queued = %d", resp.StatusCode)
	}
	time.Sleep(150 * time.Millisecond)
	key := poolKey("acme/one", labels)
	if h.app.allocationFor(agent.AgentID, key) {
		t.Fatal("platform capacity was allocated without credits")
	}
	h.seedCredits(t, 1)
	h.app.scheduleUserJobs(1)
	req := readCapacityRequest(t, conn)
	if req.Repository != "acme/one" || req.Desired != 1 {
		t.Fatalf("capacity request after credit grant = %+v", req)
	}
}
