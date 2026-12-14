package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func capacityHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")
	h.connect(t, "10")
	return h
}

func (h *harness) enrollPoolAgent(t *testing.T, labels []string, maxJobs int) agentEnrollResponse {
	t.Helper()
	payload := testAgentProfile()
	payload.Token = h.createAgentToken(t)
	payload.Labels = labels
	payload.MaxJobs = maxJobs
	resp, body := h.postAgentJSON(t, "/api/v1/agent-enroll", "", payload)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("agent enroll = %d: %s", resp.StatusCode, body)
	}
	var enrollment agentEnrollResponse
	if err := json.Unmarshal([]byte(body), &enrollment); err != nil {
		t.Fatal(err)
	}
	return enrollment
}

func webhookJob(action string, jobID int64, labels []string, conclusion, runnerName string) map[string]any {
	return map[string]any{
		"action": action,
		"workflow_job": map[string]any{
			"id":            jobID,
			"run_id":        jobID - 1,
			"name":          "build",
			"labels":        labels,
			"conclusion":    conclusion,
			"runner_name":   runnerName,
			"workflow_name": "CI",
		},
		"repository":   map[string]any{"full_name": "acme/one"},
		"installation": map[string]any{"id": 10},
	}
}

func signWebhook(secret string, body []byte) string {
	sum := hmac.New(sha256.New, []byte(secret))
	sum.Write(body)
	return "sha256=" + hex.EncodeToString(sum.Sum(nil))
}

func (h *harness) postWebhookBody(t *testing.T, event, delivery string, body []byte) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, h.server.URL+"/api/v1/github/webhook", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-GitHub-Delivery", delivery)
	req.Header.Set("X-Hub-Signature-256", signWebhook(h.cfg.GitHub.WebhookSecret, body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("webhook: %v", err)
	}
	defer resp.Body.Close()
	reply, _ := io.ReadAll(resp.Body)
	return resp, string(reply)
}

func (h *harness) postWebhook(t *testing.T, event, delivery string, payload any) (*http.Response, string) {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return h.postWebhookBody(t, event, delivery, body)
}

func readAgentMessage(t *testing.T, conn *websocket.Conn) agentEnvelope {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	typ, body, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read stream: %v", err)
	}
	if typ != websocket.MessageText {
		t.Fatalf("stream message type = %v", typ)
	}
	var envelope agentEnvelope
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatal(err)
	}
	return envelope
}

func readAgentMessageType(t *testing.T, conn *websocket.Conn, want string) agentEnvelope {
	t.Helper()
	for {
		envelope := readAgentMessage(t, conn)
		if envelope.Type == "server.disconnect" {
			t.Fatalf("stream disconnected while waiting for %s", want)
		}
		if envelope.Type == want {
			return envelope
		}
	}
}

func readCapacityRequest(t *testing.T, conn *websocket.Conn) capacityRequestPayload {
	t.Helper()
	envelope := readAgentMessageType(t, conn, "capacity.request")
	var req capacityRequestPayload
	if err := json.Unmarshal(envelope.Payload, &req); err != nil {
		t.Fatal(err)
	}
	return req
}

func sendAgentMessage(t *testing.T, conn *websocket.Conn, typ string, payload any) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(agentEnvelope{Version: 1, Type: typ, Payload: raw})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, body); err != nil {
		t.Fatalf("write %s: %v", typ, err)
	}
}

func waitAllocation(t *testing.T, h *harness, agentID int64, key string, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		h.app.jobMu.Lock()
		got := h.app.allocations[agentID][key]
		h.app.jobMu.Unlock()
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("allocation = %d, want %d", got, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitJobState(t *testing.T, h *harness, userID, jobID int64, want store.JobState) store.Job {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		jobs, err := h.store.JobsByUser(context.Background(), userID, 50)
		if err != nil {
			t.Fatal(err)
		}
		for _, job := range jobs {
			if job.ID == jobID && job.State == want {
				return job
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %d did not reach %s", jobID, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (h *harness) reportRunnerEvent(t *testing.T, token, runnerName, repository string, labels []string, event string) *http.Response {
	t.Helper()
	resp, _ := h.postAgentJSON(t, "/api/v1/agents/runners/events", token, map[string]any{
		"runner_name": runnerName,
		"repository":  repository,
		"labels":      labels,
		"event":       event,
	})
	return resp
}

func (h *harness) reportRunnerJob(t *testing.T, token, runnerName, event, result, key string) *http.Response {
	t.Helper()
	resp, _ := h.postAgentJSON(t, "/api/v1/agents/runners/jobs", token, map[string]any{
		"runner_name": runnerName,
		"event":       event,
		"result":      result,
		"event_key":   key,
	})
	return resp
}

func jobByGitHubID(t *testing.T, h *harness, userID, githubJobID int64) store.Job {
	t.Helper()
	jobs, err := h.store.JobsByUser(context.Background(), userID, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range jobs {
		if job.GitHubJobID == githubJobID {
			return job
		}
	}
	t.Fatalf("job %d not found", githubJobID)
	return store.Job{}
}

func TestWebhookSignatureAndFilters(t *testing.T) {
	h := capacityHarness(t)
	payload := webhookJob("queued", 9501, []string{"self-hosted", "linux"}, "", "")
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPost, h.server.URL+"/api/v1/github/webhook", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Event", "workflow_job")
	req.Header.Set("X-GitHub-Delivery", "bad-signature")
	req.Header.Set("X-Hub-Signature-256", "sha256=0000")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad signature = %d", resp.StatusCode)
	}
	if resp, _ := h.postWebhook(t, "workflow_job", "delivery-1", payload); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("queued = %d", resp.StatusCode)
	}
	if resp, _ := h.postWebhook(t, "workflow_job", "delivery-1", payload); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("duplicate = %d", resp.StatusCode)
	}
	if jobs, _ := h.store.JobsByUser(context.Background(), 1, 10); len(jobs) != 1 {
		t.Fatalf("jobs = %+v", jobs)
	}
	if resp, _ := h.postWebhook(t, "workflow_job", "non-self-hosted",
		webhookJob("queued", 9502, []string{"ubuntu-latest"}, "", "")); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("non-self-hosted = %d", resp.StatusCode)
	}
	unknown := webhookJob("queued", 9503, []string{"self-hosted", "linux"}, "", "")
	unknown["repository"] = map[string]any{"full_name": "acme/unknown"}
	if resp, _ := h.postWebhook(t, "workflow_job", "unknown-repo", unknown); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("unknown repo = %d", resp.StatusCode)
	}
	if jobs, _ := h.store.JobsByUser(context.Background(), 1, 10); len(jobs) != 1 {
		t.Fatalf("filtered jobs = %+v", jobs)
	}
}

func TestCapacityFollowsPendingQueue(t *testing.T) {
	h := capacityHarness(t)
	agent := h.enrollPoolAgent(t, []string{"labic-linux-x64"}, 3)
	for i := int64(0); i < 3; i++ {
		jobID := 9510 + i
		if resp, _ := h.postWebhook(t, "workflow_job", "queue-"+strconv.FormatInt(jobID, 10),
			webhookJob("queued", jobID, []string{"self-hosted", "linux", "labic-linux-x64"}, "", "")); resp.StatusCode != http.StatusAccepted {
			t.Fatalf("queued %d = %d", jobID, resp.StatusCode)
		}
	}
	conn, _, err := h.dialAgent(t, agent.AgentToken)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.CloseNow()
	req := readCapacityRequest(t, conn)
	if req.Repository != "acme/one" || req.Desired != 3 || len(req.Labels) != 3 {
		t.Fatalf("capacity request = %+v", req)
	}
	sendAgentMessage(t, conn, "capacity.accepted", capacityAckPayload{
		Repository: req.Repository, Labels: req.Labels, Count: 3,
	})
	key := poolKey("acme/one", []string{"self-hosted", "linux", "labic-linux-x64"})
	waitAllocation(t, h, agent.AgentID, key, 3)

	for i := int64(0); i < 3; i++ {
		jobID := 9510 + i
		if resp, _ := h.postWebhook(t, "workflow_job", "done-"+strconv.FormatInt(jobID, 10),
			webhookJob("completed", jobID, nil, "success", "")); resp.StatusCode != http.StatusAccepted {
			t.Fatalf("completed %d = %d", jobID, resp.StatusCode)
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		req := readCapacityRequest(t, conn)
		sendAgentMessage(t, conn, "capacity.accepted", capacityAckPayload{
			Repository: req.Repository, Labels: req.Labels, Count: req.Desired,
		})
		if req.Desired == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("capacity never dropped to zero")
		}
	}
	waitAllocation(t, h, agent.AgentID, key, 0)
}

func TestCapacityMaxJobsAndRejectBackoff(t *testing.T) {
	h := capacityHarness(t)
	h.app.capacityRetry = 50 * time.Millisecond
	agent := h.enrollPoolAgent(t, []string{"labic-linux-x64"}, 1)
	for i := int64(0); i < 2; i++ {
		jobID := 9520 + i
		if resp, _ := h.postWebhook(t, "workflow_job", "queue-"+strconv.FormatInt(jobID, 10),
			webhookJob("queued", jobID, []string{"self-hosted", "linux", "labic-linux-x64"}, "", "")); resp.StatusCode != http.StatusAccepted {
			t.Fatalf("queued = %d", resp.StatusCode)
		}
	}
	conn, _, err := h.dialAgent(t, agent.AgentToken)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.CloseNow()
	req := readCapacityRequest(t, conn)
	if req.Desired != 1 {
		t.Fatalf("capacity request = %+v", req)
	}
	sendAgentMessage(t, conn, "capacity.rejected", capacityAckPayload{
		Repository: req.Repository, Labels: req.Labels, Reason: "busy",
	})
	key := poolKey("acme/one", []string{"self-hosted", "linux", "labic-linux-x64"})
	waitAllocation(t, h, agent.AgentID, key, 0)
	req = readCapacityRequest(t, conn)
	sendAgentMessage(t, conn, "capacity.accepted", capacityAckPayload{
		Repository: req.Repository, Labels: req.Labels, Count: 1,
	})
	waitAllocation(t, h, agent.AgentID, key, 1)
}

func TestRunnerJobLedgerUsesActualRunner(t *testing.T) {
	h := capacityHarness(t)
	agent := h.enrollPoolAgent(t, []string{"labic-linux-x64"}, 1)
	conn, _, err := h.dialAgent(t, agent.AgentToken)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.CloseNow()
	for i := int64(0); i < 2; i++ {
		jobID := 9530 + i
		if resp, _ := h.postWebhook(t, "workflow_job", "queue-"+strconv.FormatInt(jobID, 10),
			webhookJob("queued", jobID, []string{"self-hosted", "linux", "labic-linux-x64"}, "", "")); resp.StatusCode != http.StatusAccepted {
			t.Fatalf("queued = %d", resp.StatusCode)
		}
	}
	req := readCapacityRequest(t, conn)
	sendAgentMessage(t, conn, "capacity.accepted", capacityAckPayload{
		Repository: req.Repository, Labels: req.Labels, Count: 1,
	})
	runnerName := "labic-" + strconv.FormatInt(agent.AgentID, 10) + "-1"
	if resp := h.reportRunnerEvent(t, agent.AgentToken, runnerName, "acme/one", req.Labels, "started"); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("runner event = %d", resp.StatusCode)
	}
	jobB := jobByGitHubID(t, h, 1, 9531)
	if resp, _ := h.postWebhook(t, "workflow_job", "b-started",
		webhookJob("in_progress", 9531, nil, "", runnerName)); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("in_progress = %d", resp.StatusCode)
	}
	if resp := h.reportRunnerJob(t, agent.AgentToken, runnerName, "started", "", "job-b:started"); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("job started = %d", resp.StatusCode)
	}
	if resp := h.reportRunnerJob(t, agent.AgentToken, runnerName, "finished", "success", "job-b:finished"); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("job finished = %d", resp.StatusCode)
	}
	ledger, err := h.store.JobLedger(context.Background(), jobB.ID)
	if err != nil || len(ledger) != 2 {
		t.Fatalf("job B ledger = %+v %v", ledger, err)
	}
	jobA := jobByGitHubID(t, h, 1, 9530)
	if ledger, _ := h.store.JobLedger(context.Background(), jobA.ID); len(ledger) != 0 {
		t.Fatalf("job A got job B ledger: %+v", ledger)
	}
}

func TestRunnerPrepareCrossTenant(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		singleUser(t, gh)
		gh.codes["bob-code"] = "bob-token"
		gh.users["bob-token"] = githubclient.User{ID: 2, Login: "bob", Name: "Bob"}
		gh.insts["bob-token"] = []githubclient.Installation{{ID: 20, AccountLogin: "bob"}}
		gh.repos["bob-token"] = map[int64][]githubclient.Repo{20: {{ID: 201, FullName: "bob/one"}}}
	})
	h.login(t, "alice-code")
	h.connect(t, "10")
	alice := h.enrollPoolAgent(t, []string{"labic-linux-x64"}, 1)
	resp, body := h.postAgentJSON(t, "/api/v1/agents/runners/prepare", alice.AgentToken, map[string]any{
		"repository": "bob/one", "labels": []string{"self-hosted", "linux"},
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-tenant prepare = %d: %s", resp.StatusCode, body)
	}
	resp, body = h.postAgentJSON(t, "/api/v1/agents/runners/prepare", alice.AgentToken, map[string]any{
		"repository": "acme/one", "labels": []string{"self-hosted", "linux"},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("own prepare = %d: %s", resp.StatusCode, body)
	}
	var prepare runnerPrepareResponse
	if err := json.Unmarshal([]byte(body), &prepare); err != nil {
		t.Fatal(err)
	}
	if prepare.RegistrationToken != "reg-acme/one" || prepare.RepositoryURL != "https://github.com/acme/one" {
		t.Fatalf("prepare = %+v", prepare)
	}
}

func TestDashboardShowsQueueAndNoManualRunner(t *testing.T) {
	h := capacityHarness(t)
	if resp, _ := h.postWebhook(t, "workflow_job", "queue-view",
		webhookJob("queued", 9540, []string{"self-hosted", "linux", "labic-linux-x64"}, "", "")); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("queued = %d", resp.StatusCode)
	}
	resp, body := h.get(t, "/dashboard")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dashboard = %d", resp.StatusCode)
	}
	for _, want := range []string{`id="queue"`, "acme/one", "labic-linux-x64", "Runners", "Pending"} {
		if !strings.Contains(body, want) {
			t.Fatalf("dashboard is missing %q", want)
		}
	}
	for _, banned := range []string{`action="/runners"`, "Create runner"} {
		if strings.Contains(body, banned) {
			t.Fatalf("dashboard still offers manual runners: %q", banned)
		}
	}
}
