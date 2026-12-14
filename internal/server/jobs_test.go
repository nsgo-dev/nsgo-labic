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
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func jobHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")
	h.connect(t, "10")
	return h
}

func (h *harness) enrollDispatchAgent(t *testing.T, labels []string, maxJobs int) agentEnrollResponse {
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
	deadline := time.Now().Add(5 * time.Second)
	for {
		envelope := readAgentMessage(t, conn)
		if envelope.Type == "server.disconnect" {
			t.Fatalf("stream disconnected while waiting for %s", want)
		}
		if envelope.Type == want {
			return envelope
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %s message arrived", want)
		}
	}
}

func readJobOffer(t *testing.T, conn *websocket.Conn) jobOfferPayload {
	t.Helper()
	envelope := readAgentMessageType(t, conn, "job.offer")
	var offer jobOfferPayload
	if err := json.Unmarshal(envelope.Payload, &offer); err != nil {
		t.Fatal(err)
	}
	if offer.JobID <= 0 || offer.GitHubJobID <= 0 || offer.RepositoryURL == "" {
		t.Fatalf("offer = %+v", offer)
	}
	return offer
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

func (h *harness) prepareJob(t *testing.T, agentToken string, jobID int64) jobPrepareResponse {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost,
		h.server.URL+"/api/v1/agents/jobs/"+strconv.FormatInt(jobID, 10)+"/prepare", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+agentToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("prepare = %d: %s", resp.StatusCode, body)
	}
	var prepare jobPrepareResponse
	if err := json.Unmarshal(body, &prepare); err != nil {
		t.Fatal(err)
	}
	return prepare
}

func (h *harness) reportLedger(t *testing.T, agentToken string, jobID int64, event, key, runnerName, result string) *http.Response {
	t.Helper()
	resp, _ := h.postAgentJSON(t, "/api/v1/agents/jobs/"+strconv.FormatInt(jobID, 10)+"/events", agentToken, map[string]any{
		"event":       event,
		"runner_name": runnerName,
		"result":      result,
		"event_key":   key,
	})
	return resp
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
			if job.ID != jobID {
				continue
			}
			if job.State == want {
				return job
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %d did not reach %s", jobID, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestWebhookSignatureAndDeliveryIdempotency(t *testing.T) {
	h := jobHarness(t)
	payload := webhookJob("queued", 9001, []string{"self-hosted", "linux", "x64"}, "", "")
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}

	req, _ := http.NewRequest(http.MethodPost, h.server.URL+"/api/v1/github/webhook", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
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
		t.Fatalf("queued webhook = %d", resp.StatusCode)
	}
	if resp, _ := h.postWebhook(t, "workflow_job", "delivery-1", payload); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("duplicate webhook = %d", resp.StatusCode)
	}
	jobs, err := h.store.JobsByUser(context.Background(), 1, 10)
	if err != nil || len(jobs) != 1 || jobs[0].GitHubJobID != 9001 {
		t.Fatalf("jobs = %+v %v", jobs, err)
	}
	if resp, _ := h.postWebhook(t, "push", "delivery-2", payload); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("other event = %d", resp.StatusCode)
	}
	if jobs, _ := h.store.JobsByUser(context.Background(), 1, 10); len(jobs) != 1 {
		t.Fatalf("other event created jobs: %+v", jobs)
	}

	oversized := append([]byte(`{"action":"queued"`), bytes.Repeat([]byte(" "), maxWebhookBody+16)...)
	oversized = append(oversized, '}')
	if resp, _ := h.postWebhookBody(t, "workflow_job", "delivery-3", oversized); resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized webhook = %d", resp.StatusCode)
	}
}

func TestWebhookIgnoresNonSelfHostedAndUnknownRepository(t *testing.T) {
	h := jobHarness(t)
	if resp, _ := h.postWebhook(t, "workflow_job", "delivery-a",
		webhookJob("queued", 9002, []string{"ubuntu-latest"}, "", "")); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("non self-hosted = %d", resp.StatusCode)
	}
	unknown := webhookJob("queued", 9003, []string{"self-hosted", "linux"}, "", "")
	unknown["repository"] = map[string]any{"full_name": "acme/unknown"}
	if resp, _ := h.postWebhook(t, "workflow_job", "delivery-b", unknown); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("unknown repo = %d", resp.StatusCode)
	}
	if jobs, _ := h.store.JobsByUser(context.Background(), 1, 10); len(jobs) != 0 {
		t.Fatalf("filtered jobs = %+v", jobs)
	}
}

func TestJobOfferAcceptAndComplete(t *testing.T) {
	h := jobHarness(t)
	agent := h.enrollDispatchAgent(t, []string{"labic-linux-x64"}, 1)
	conn, _, err := h.dialAgent(t, agent.AgentToken)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.CloseNow()

	if resp, _ := h.postWebhook(t, "workflow_job", "queued-1",
		webhookJob("queued", 9001, []string{"self-hosted", "linux", "x64", "labic-linux-x64"}, "", "")); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("queued = %d", resp.StatusCode)
	}
	offer := readJobOffer(t, conn)
	sendAgentMessage(t, conn, "job.accepted", map[string]any{"job_id": offer.JobID})
	readAgentMessageType(t, conn, "job.confirmed")

	prepare := h.prepareJob(t, agent.AgentToken, offer.JobID)
	if prepare.RegistrationToken != "reg-acme/one" || prepare.RepositoryURL != "https://github.com/acme/one" {
		t.Fatalf("prepare = %+v", prepare)
	}
	if code := h.reportLedger(t, agent.AgentToken, offer.JobID, "prepared", "9001:prepared", "labic-1-1", "").StatusCode; code != http.StatusNoContent {
		t.Fatalf("prepared ledger = %d", code)
	}
	if code := h.reportLedger(t, agent.AgentToken, offer.JobID, "started", "9001:started", "labic-1-1", "").StatusCode; code != http.StatusNoContent {
		t.Fatalf("started ledger = %d", code)
	}
	running := waitJobState(t, h, 1, offer.JobID, store.JobRunning)
	if running.RunnerName != "labic-1-1" || running.AgentName != "alice-box" {
		t.Fatalf("running job = %+v", running)
	}

	if resp, _ := h.postWebhook(t, "workflow_job", "started-1",
		webhookJob("in_progress", 9001, nil, "", "labic-1-1")); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("in_progress = %d", resp.StatusCode)
	}
	if resp, _ := h.postWebhook(t, "workflow_job", "completed-1",
		webhookJob("completed", 9001, nil, "success", "labic-1-1")); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("completed = %d", resp.StatusCode)
	}
	completed := waitJobState(t, h, 1, offer.JobID, store.JobCompleted)
	if completed.Conclusion != "success" || completed.FinishedAt == nil {
		t.Fatalf("completed job = %+v", completed)
	}
	if code := h.reportLedger(t, agent.AgentToken, offer.JobID, "finished", "9001:finished", "labic-1-1", "success").StatusCode; code != http.StatusNoContent {
		t.Fatalf("finished ledger = %d", code)
	}
	ledger, err := h.store.JobLedger(context.Background(), offer.JobID)
	if err != nil || len(ledger) != 4 {
		t.Fatalf("ledger = %+v %v", ledger, err)
	}

	resp, body := h.get(t, "/dashboard")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dashboard = %d", resp.StatusCode)
	}
	for _, want := range []string{"acme/one", "build", "alice-box", "labic-1-1", "completed", "4 ledger events"} {
		if !strings.Contains(body, want) {
			t.Fatalf("dashboard is missing %q", want)
		}
	}
	if strings.Contains(body, agent.AgentToken) || strings.Contains(body, prepare.RegistrationToken) {
		t.Fatal("dashboard exposed a token")
	}
	resp, body = h.get(t, "/jobs/"+strconv.FormatInt(offer.JobID, 10))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("job page = %d", resp.StatusCode)
	}
	for _, want := range []string{"Execution ledger", "accepted", "prepared", "started", "finished", "success"} {
		if !strings.Contains(body, want) {
			t.Fatalf("job page is missing %q", want)
		}
	}
}

func TestQueuedJobWaitsForAgentAndOffersOnConnect(t *testing.T) {
	h := jobHarness(t)
	if resp, _ := h.postWebhook(t, "workflow_job", "queued-offline",
		webhookJob("queued", 9004, []string{"self-hosted", "linux", "labic-linux-x64"}, "", "")); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("queued = %d", resp.StatusCode)
	}
	time.Sleep(100 * time.Millisecond)
	if jobs, _ := h.store.JobsByUser(context.Background(), 1, 10); len(jobs) != 1 || jobs[0].State != store.JobPending {
		t.Fatalf("offline job = %+v", jobs)
	}
	agent := h.enrollDispatchAgent(t, []string{"labic-linux-x64"}, 1)
	conn, _, err := h.dialAgent(t, agent.AgentToken)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.CloseNow()
	offer := readJobOffer(t, conn)
	if offer.GitHubJobID != 9004 {
		t.Fatalf("offer = %+v", offer)
	}
}

func TestAcceptedJobWithoutPrepareReturnsToPending(t *testing.T) {
	h := jobHarness(t)
	h.app.acceptTimeout = 80 * time.Millisecond
	agent := h.enrollDispatchAgent(t, []string{"labic-linux-x64"}, 1)
	conn, _, err := h.dialAgent(t, agent.AgentToken)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.CloseNow()
	if resp, _ := h.postWebhook(t, "workflow_job", "queued-accept-timeout",
		webhookJob("queued", 9031, []string{"self-hosted", "linux", "labic-linux-x64"}, "", "")); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("queued = %d", resp.StatusCode)
	}
	offer := readJobOffer(t, conn)
	sendAgentMessage(t, conn, "job.accepted", map[string]any{"job_id": offer.JobID})
	readAgentMessageType(t, conn, "job.confirmed")
	released := waitJobState(t, h, 1, offer.JobID, store.JobPending)
	if released.AgentID != nil || released.AcceptedAt != nil {
		t.Fatalf("released job = %+v", released)
	}
}

func TestLabelMismatchIsNotOffered(t *testing.T) {
	h := jobHarness(t)
	agent := h.enrollDispatchAgent(t, []string{"labic-linux-x64"}, 1)
	conn, _, err := h.dialAgent(t, agent.AgentToken)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.CloseNow()
	if resp, _ := h.postWebhook(t, "workflow_job", "queued-mismatch",
		webhookJob("queued", 9030, []string{"self-hosted", "linux", "gpu"}, "", "")); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("queued = %d", resp.StatusCode)
	}
	readCtx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, _, err := conn.Read(readCtx); err == nil {
		t.Fatal("mismatched job was offered to the agent")
	}
	if jobs, _ := h.store.JobsByUser(context.Background(), 1, 10); len(jobs) != 1 || jobs[0].State != store.JobPending {
		t.Fatalf("job = %+v", jobs)
	}
}

func TestSecondJobWaitsForAgentCapacity(t *testing.T) {
	h := jobHarness(t)
	agent := h.enrollDispatchAgent(t, []string{"labic-linux-x64"}, 1)
	conn, _, err := h.dialAgent(t, agent.AgentToken)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.CloseNow()
	if resp, _ := h.postWebhook(t, "workflow_job", "capacity-first",
		webhookJob("queued", 9020, []string{"self-hosted", "linux", "labic-linux-x64"}, "", "")); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("first queued = %d", resp.StatusCode)
	}
	first := readJobOffer(t, conn)
	sendAgentMessage(t, conn, "job.accepted", map[string]any{"job_id": first.JobID})
	readAgentMessageType(t, conn, "job.confirmed")
	if code := h.reportLedger(t, agent.AgentToken, first.JobID, "started", "9020:started", "labic-1-1", "").StatusCode; code != http.StatusNoContent {
		t.Fatalf("started = %d", code)
	}
	waitJobState(t, h, 1, first.JobID, store.JobRunning)

	if resp, _ := h.postWebhook(t, "workflow_job", "capacity-second",
		webhookJob("queued", 9021, []string{"self-hosted", "linux", "labic-linux-x64"}, "", "")); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("second queued = %d", resp.StatusCode)
	}
	jobs, _ := h.store.JobsByUser(context.Background(), 1, 10)
	var secondID int64
	for _, job := range jobs {
		if job.GitHubJobID == 9021 {
			secondID = job.ID
			if job.State != store.JobPending {
				t.Fatalf("second job = %+v", job)
			}
		}
	}
	if secondID == 0 {
		t.Fatal("second job was not stored")
	}
	if resp, _ := h.postWebhook(t, "workflow_job", "capacity-first-done",
		webhookJob("completed", 9020, nil, "success", "labic-1-1")); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("first completed = %d", resp.StatusCode)
	}
	waitJobState(t, h, 1, first.JobID, store.JobCompleted)
	second := readJobOffer(t, conn)
	if second.JobID != secondID || second.GitHubJobID != 9021 {
		t.Fatalf("second offer = %+v, want job %d", second, secondID)
	}
}

func TestRejectedOfferReturnsToPendingAndRetries(t *testing.T) {
	h := jobHarness(t)
	h.app.retryDelay = 50 * time.Millisecond
	h.app.offerTimeout = time.Second
	agent := h.enrollDispatchAgent(t, []string{"labic-linux-x64"}, 1)
	conn, _, err := h.dialAgent(t, agent.AgentToken)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.CloseNow()
	if resp, _ := h.postWebhook(t, "workflow_job", "queued-reject",
		webhookJob("queued", 9005, []string{"self-hosted", "linux", "labic-linux-x64"}, "", "")); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("queued = %d", resp.StatusCode)
	}
	first := readJobOffer(t, conn)
	sendAgentMessage(t, conn, "job.rejected", map[string]any{"job_id": first.JobID, "reason": "busy"})
	if jobs, _ := h.store.JobsByUser(context.Background(), 1, 10); len(jobs) != 1 || jobs[0].State != store.JobPending {
		t.Fatalf("job after reject = %+v", jobs)
	}
	second := readJobOffer(t, conn)
	if second.JobID != first.JobID {
		t.Fatalf("retry offer = %+v, first = %+v", second, first)
	}
	sendAgentMessage(t, conn, "job.accepted", map[string]any{"job_id": second.JobID})
	readAgentMessageType(t, conn, "job.confirmed")
	waitJobState(t, h, 1, second.JobID, store.JobAccepted)
}

func TestOfferTimeoutWithdrawsAndRetries(t *testing.T) {
	h := jobHarness(t)
	h.app.retryDelay = 50 * time.Millisecond
	h.app.offerTimeout = 50 * time.Millisecond
	agent := h.enrollDispatchAgent(t, []string{"labic-linux-x64"}, 1)
	conn, _, err := h.dialAgent(t, agent.AgentToken)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.CloseNow()
	if resp, _ := h.postWebhook(t, "workflow_job", "queued-timeout",
		webhookJob("queued", 9006, []string{"self-hosted", "linux", "labic-linux-x64"}, "", "")); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("queued = %d", resp.StatusCode)
	}
	first := readJobOffer(t, conn)
	readAgentMessageType(t, conn, "job.withdrawn")
	second := readJobOffer(t, conn)
	if second.JobID != first.JobID {
		t.Fatalf("retry offer = %+v, first = %+v", second, first)
	}
	sendAgentMessage(t, conn, "job.accepted", map[string]any{"job_id": second.JobID})
	readAgentMessageType(t, conn, "job.confirmed")
}

func TestAgentRevokeAbortsJob(t *testing.T) {
	h := jobHarness(t)
	agent := h.enrollDispatchAgent(t, []string{"labic-linux-x64"}, 1)
	conn, _, err := h.dialAgent(t, agent.AgentToken)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.CloseNow()
	if resp, _ := h.postWebhook(t, "workflow_job", "queued-revoke",
		webhookJob("queued", 9007, []string{"self-hosted", "linux", "labic-linux-x64"}, "", "")); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("queued = %d", resp.StatusCode)
	}
	offer := readJobOffer(t, conn)
	sendAgentMessage(t, conn, "job.accepted", map[string]any{"job_id": offer.JobID})
	readAgentMessageType(t, conn, "job.confirmed")
	if code := h.reportLedger(t, agent.AgentToken, offer.JobID, "started", "9007:started", "labic-1-1", "").StatusCode; code != http.StatusNoContent {
		t.Fatalf("started ledger = %d", code)
	}
	waitJobState(t, h, 1, offer.JobID, store.JobRunning)

	form := url.Values{"csrf": {h.cookie(t, csrfCookie)}}
	resp, _ := h.postFormBody(t, "/agents/"+strconv.FormatInt(agent.AgentID, 10)+"/revoke", form)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("revoke = %d", resp.StatusCode)
	}
	aborted := waitJobState(t, h, 1, offer.JobID, store.JobFailed)
	if aborted.Conclusion != "agent_revoked" {
		t.Fatalf("aborted job = %+v", aborted)
	}
	ledger, err := h.store.JobLedger(context.Background(), offer.JobID)
	if err != nil {
		t.Fatal(err)
	}
	abortedLedger := false
	for _, entry := range ledger {
		if entry.Event == "failed" && entry.Message == "agent revoked" {
			abortedLedger = true
		}
	}
	if !abortedLedger {
		t.Fatalf("aborted job ledger = %+v", ledger)
	}
	events, _ := h.store.AuditByUser(context.Background(), 1, 50)
	found := false
	for _, event := range events {
		if event.Action == "jobs_aborted" {
			found = true
		}
	}
	if !found {
		t.Fatal("jobs_aborted audit is missing")
	}
}

func TestJobPrepareAndLedgerCrossTenant(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		singleUser(t, gh)
		gh.codes["bob-code"] = "bob-token"
		gh.users["bob-token"] = githubclient.User{ID: 2, Login: "bob", Name: "Bob"}
		gh.insts["bob-token"] = []githubclient.Installation{{ID: 20, AccountLogin: "bob"}}
		gh.repos["bob-token"] = map[int64][]githubclient.Repo{20: {{ID: 201, FullName: "bob/one"}}}
	})
	h.login(t, "alice-code")
	h.connect(t, "10")
	agent := h.enrollDispatchAgent(t, []string{"labic-linux-x64"}, 1)

	h.logout(t)
	h.login(t, "bob-code")
	bobInstall, err := h.store.UpsertInstallation(context.Background(), 2, 20, "bob")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.ReplaceRepositories(context.Background(), bobInstall.ID, []store.Repository{
		{GitHubID: 201, FullName: "bob/one"},
	}); err != nil {
		t.Fatal(err)
	}
	bobJob := webhookJob("queued", 9010, []string{"self-hosted", "linux"}, "", "")
	bobJob["repository"] = map[string]any{"full_name": "bob/one"}
	bobJob["installation"] = map[string]any{"id": 20}
	if resp, _ := h.postWebhook(t, "workflow_job", "bob-queued", bobJob); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("bob queued = %d", resp.StatusCode)
	}
	jobs, _ := h.store.JobsByUser(context.Background(), 2, 10)
	if len(jobs) != 1 {
		t.Fatalf("bob jobs = %+v", jobs)
	}
	resp, _ := h.postAgentJSON(t, "/api/v1/agents/jobs/"+strconv.FormatInt(jobs[0].ID, 10)+"/prepare", agent.AgentToken, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-tenant prepare = %d", resp.StatusCode)
	}
	resp, _ = h.postAgentJSON(t, "/api/v1/agents/jobs/"+strconv.FormatInt(jobs[0].ID, 10)+"/events", agent.AgentToken, map[string]any{
		"event": "started", "event_key": "cross:started",
	})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-tenant ledger = %d", resp.StatusCode)
	}
	resp, body := h.get(t, "/dashboard")
	if resp.StatusCode != http.StatusOK || strings.Contains(body, "alice-box") {
		t.Fatal("bob dashboard leaked alice's agent")
	}
}

func TestAgentHelloUpdatesCapabilities(t *testing.T) {
	h := jobHarness(t)
	agent := h.enrollDispatchAgent(t, nil, 1)
	conn, _, err := h.dialAgent(t, agent.AgentToken)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.CloseNow()
	sendAgentMessage(t, conn, "agent.hello", map[string]any{
		"labels":   []string{"labic-linux-x64"},
		"max_jobs": 2,
		"runners":  []string{"labic-1-1"},
	})
	deadline := time.Now().Add(3 * time.Second)
	for {
		agents, _ := h.agentsAPI(t)
		if len(agents) == 1 && agents[0].Labels == "labic-linux-x64" && agents[0].MaxJobs == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("capabilities = %+v", agents)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if id, err := h.store.AgentIDByRunnerName(context.Background(), "labic-1-1"); err != nil || id != agent.AgentID {
		t.Fatalf("runner owner = %d %v", id, err)
	}
	if resp, _ := h.postWebhook(t, "workflow_job", "queued-hello",
		webhookJob("queued", 9011, []string{"self-hosted", "linux", "labic-linux-x64"}, "", "")); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("queued = %d", resp.StatusCode)
	}
	offer := readJobOffer(t, conn)
	if offer.GitHubJobID != 9011 {
		t.Fatalf("offer = %+v", offer)
	}

	sendAgentMessage(t, conn, "agent.hello", map[string]any{"labels": []string{}, "max_jobs": 3})
	deadline = time.Now().Add(3 * time.Second)
	for {
		agents, _ := h.agentsAPI(t)
		if len(agents) == 1 && agents[0].Labels == "labic-linux-x64" && agents[0].MaxJobs == 3 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("hello cleared labels: %+v", agents)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
