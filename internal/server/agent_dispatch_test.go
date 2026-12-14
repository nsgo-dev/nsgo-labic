package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	agentpkg "github.com/nsgo-dev/nsgo-labic/internal/agent"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func (h *harness) createAgentRunner(t *testing.T, userID, agentID int64, label string) int64 {
	t.Helper()
	form := url.Values{
		"csrf":          {h.cookie(t, csrfCookie)},
		"repository_id": {"101"},
		"machine_id":    {"agent:" + strconv.FormatInt(agentID, 10)},
		"label":         {label},
	}
	resp, body := h.postFormBody(t, "/runners", form)
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/dashboard" {
		t.Fatalf("create agent runner = %d %q: %s", resp.StatusCode, resp.Header.Get("Location"), body)
	}
	runners, err := h.store.RunnersByUser(context.Background(), userID)
	if err != nil {
		t.Fatal(err)
	}
	var id int64
	for _, runner := range runners {
		if runner.AgentID != nil && *runner.AgentID == agentID && runner.ID > id {
			id = runner.ID
		}
	}
	if id == 0 {
		t.Fatal("created agent runner was not found")
	}
	return id
}

func readAssignment(t *testing.T, conn *websocket.Conn) (string, enrollResponse) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	typ, body, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read assignment: %v", err)
	}
	if typ != websocket.MessageText {
		t.Fatalf("assignment type = %v", typ)
	}
	var envelope agentEnvelope
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Type != "runner.assign" {
		t.Fatalf("stream message = %q, want runner.assign", envelope.Type)
	}
	var job enrollResponse
	if err := json.Unmarshal(envelope.Payload, &job); err != nil {
		t.Fatal(err)
	}
	return envelope.ID, job
}

func sendAgentAck(t *testing.T, conn *websocket.Conn, messageType, id string, runnerID int64) {
	t.Helper()
	payload, _ := json.Marshal(map[string]any{"runner_id": runnerID})
	body, _ := json.Marshal(agentEnvelope{
		Version: 1,
		Type:    messageType,
		ID:      id,
		Payload: payload,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, body); err != nil {
		t.Fatalf("write %s: %v", messageType, err)
	}
}

func waitRunnerState(t *testing.T, h *harness, userID, runnerID int64, want store.RunnerState) store.Runner {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		runner, err := h.store.RunnerByID(context.Background(), userID, runnerID)
		if err != nil {
			t.Fatal(err)
		}
		if runner.State == want {
			return runner
		}
		if time.Now().After(deadline) {
			t.Fatalf("runner %d state = %s, want %s", runnerID, runner.State, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitAudit(t *testing.T, h *harness, userID int64, action string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		events, err := h.store.AuditByUser(context.Background(), userID, 50)
		if err != nil {
			t.Fatal(err)
		}
		for _, event := range events {
			if event.Action == action {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("audit action %q was not recorded", action)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAgentRunnerDispatchLifecycle(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")
	h.connect(t, "10")
	enrollmentToken := h.createAgentToken(t)
	agent := h.enrollAgent(t, enrollmentToken)

	runnerID := h.createAgentRunner(t, 1, agent.AgentID, "labic-linux-x64")
	waitRunnerState(t, h, 1, runnerID, store.RunnerPending)

	conn, _, err := h.dialAgent(t, agent.AgentToken)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.CloseNow()
	messageID, job := readAssignment(t, conn)
	if messageID != fmt.Sprintf("runner:%d", runnerID) {
		t.Fatalf("assignment id = %q", messageID)
	}
	if job.RunnerID != runnerID || job.AgentToken == "" || job.RegistrationToken != "reg-acme/one" {
		t.Fatalf("assignment = %+v", job)
	}
	if job.Repository != "acme/one" || job.RepositoryURL != "https://github.com/acme/one" || job.Label != "labic-linux-x64" {
		t.Fatalf("assignment repository = %+v", job)
	}
	if _, _, err := h.store.Heartbeat(context.Background(), runnerID, job.AgentToken, store.RunnerRunning, time.Now()); err == nil {
		t.Fatal("runner agent token was stored in plaintext")
	}

	sendAgentAck(t, conn, "runner.accepted", messageID, runnerID)
	waitAudit(t, h, 1, "runner_dispatched")
	waitRunnerState(t, h, 1, runnerID, store.RunnerEnrolled)

	agents, _ := h.agentsAPI(t)
	if len(agents) != 1 || !agents[0].Online || !agents[0].Busy {
		t.Fatalf("agents while dispatched = %+v", agents)
	}
	resp, body := h.get(t, "/dashboard")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dashboard = %d", resp.StatusCode)
	}
	agentOption := `value="agent:` + strconv.FormatInt(agent.AgentID, 10) + `"`
	for _, want := range []string{
		agentOption,
		"Agent · alice-box",
		"agent · alice-box",
		`data-field="busy">busy</span>`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("dashboard is missing %q", want)
		}
	}
	if strings.Contains(body, job.AgentToken) || strings.Contains(body, job.RegistrationToken) || strings.Contains(body, enrollmentToken) {
		t.Fatal("dashboard exposed a runner or enrollment token")
	}

	if code := heartbeat(t, h.server.URL, runnerID, job.AgentToken, "running"); code != http.StatusNoContent {
		t.Fatalf("running heartbeat = %d", code)
	}
	waitRunnerState(t, h, 1, runnerID, store.RunnerRunning)
	if code := heartbeat(t, h.server.URL, runnerID, job.AgentToken, "completed"); code != http.StatusNoContent {
		t.Fatalf("completed heartbeat = %d", code)
	}
	waitRunnerState(t, h, 1, runnerID, store.RunnerCompleted)

	resp, body = h.get(t, "/dashboard")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dashboard after completion = %d", resp.StatusCode)
	}
	for _, action := range []string{"runner_created", "runner_dispatched", "runner_started", "runner_completed"} {
		if !strings.Contains(body, action) {
			t.Fatalf("audit is missing %q", action)
		}
	}
	if strings.Contains(body, job.AgentToken) || strings.Contains(body, job.RegistrationToken) {
		t.Fatal("dashboard exposed a runner token")
	}
	agents, _ = h.agentsAPI(t)
	if len(agents) != 1 || agents[0].Busy {
		t.Fatalf("agents after completion = %+v", agents)
	}
}

func TestAgentRunnerQueuesUntilPreviousJobEnds(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")
	h.connect(t, "10")
	agent := h.enrollAgent(t, h.createAgentToken(t))

	firstID := h.createAgentRunner(t, 1, agent.AgentID, "labic-linux-x64")
	secondID := h.createAgentRunner(t, 1, agent.AgentID, "labic-linux-x64")
	waitRunnerState(t, h, 1, firstID, store.RunnerPending)
	waitRunnerState(t, h, 1, secondID, store.RunnerPending)

	conn, _, err := h.dialAgent(t, agent.AgentToken)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.CloseNow()
	messageID, first := readAssignment(t, conn)
	if first.RunnerID != firstID {
		t.Fatalf("first assignment = %d, want %d", first.RunnerID, firstID)
	}
	sendAgentAck(t, conn, "runner.accepted", messageID, firstID)
	if code := heartbeat(t, h.server.URL, firstID, first.AgentToken, "running"); code != http.StatusNoContent {
		t.Fatalf("first running = %d", code)
	}
	waitRunnerState(t, h, 1, secondID, store.RunnerPending)

	if code := heartbeat(t, h.server.URL, firstID, first.AgentToken, "completed"); code != http.StatusNoContent {
		t.Fatalf("first completed = %d", code)
	}
	messageID, second := readAssignment(t, conn)
	if second.RunnerID != secondID {
		t.Fatalf("second assignment = %d, want %d", second.RunnerID, secondID)
	}
	if agents, _ := h.agentsAPI(t); len(agents) != 1 || !agents[0].Busy {
		t.Fatalf("agent not busy on second job: %+v", agents)
	}
	sendAgentAck(t, conn, "runner.accepted", messageID, secondID)
	if code := heartbeat(t, h.server.URL, secondID, second.AgentToken, "running"); code != http.StatusNoContent {
		t.Fatalf("second running = %d", code)
	}
	if code := heartbeat(t, h.server.URL, secondID, second.AgentToken, "failed"); code != http.StatusNoContent {
		t.Fatalf("second failed = %d", code)
	}
	waitRunnerState(t, h, 1, secondID, store.RunnerFailed)
}

func TestAgentAssignmentRejectedOrDisconnectedReleasesRunner(t *testing.T) {
	t.Run("rejected", func(t *testing.T) {
		h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
		h.login(t, "alice-code")
		h.connect(t, "10")
		agent := h.enrollAgent(t, h.createAgentToken(t))
		runnerID := h.createAgentRunner(t, 1, agent.AgentID, "labic-linux-x64")
		conn, _, err := h.dialAgent(t, agent.AgentToken)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.CloseNow()
		messageID, job := readAssignment(t, conn)
		if job.RunnerID != runnerID {
			t.Fatalf("assignment = %d, want %d", job.RunnerID, runnerID)
		}
		sendAgentAck(t, conn, "runner.rejected", messageID, runnerID)
		released := waitRunnerState(t, h, 1, runnerID, store.RunnerPending)
		if released.DispatchedAt != nil || released.EnrolledAt != nil || released.AgentName != "alice-box" {
			t.Fatalf("released runner = %+v", released)
		}
	})

	t.Run("disconnected before ack", func(t *testing.T) {
		h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
		h.login(t, "alice-code")
		h.connect(t, "10")
		agent := h.enrollAgent(t, h.createAgentToken(t))
		runnerID := h.createAgentRunner(t, 1, agent.AgentID, "labic-linux-x64")
		conn, _, err := h.dialAgent(t, agent.AgentToken)
		if err != nil {
			t.Fatal(err)
		}
		_, job := readAssignment(t, conn)
		if job.RunnerID != runnerID {
			t.Fatalf("assignment = %d, want %d", job.RunnerID, runnerID)
		}
		conn.CloseNow()
		waitRunnerState(t, h, 1, runnerID, store.RunnerPending)
	})
}

func TestAgentAssignmentTimeoutReleasesRunner(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.app.assignAckTimeout = 80 * time.Millisecond
	h.login(t, "alice-code")
	h.connect(t, "10")
	agent := h.enrollAgent(t, h.createAgentToken(t))
	runnerID := h.createAgentRunner(t, 1, agent.AgentID, "labic-linux-x64")

	conn, _, err := h.dialAgent(t, agent.AgentToken)
	if err != nil {
		t.Fatal(err)
	}
	_, first := readAssignment(t, conn)
	if first.RunnerID != runnerID {
		t.Fatalf("assignment = %d, want %d", first.RunnerID, runnerID)
	}
	released := waitRunnerState(t, h, 1, runnerID, store.RunnerPending)
	if released.DispatchedAt != nil || released.EnrolledAt != nil {
		t.Fatalf("timed-out runner = %+v", released)
	}
	conn.CloseNow()

	secondConn, _, err := h.dialAgent(t, agent.AgentToken)
	if err != nil {
		t.Fatal(err)
	}
	defer secondConn.CloseNow()
	messageID, second := readAssignment(t, secondConn)
	if second.RunnerID != runnerID || second.AgentToken == first.AgentToken {
		t.Fatalf("redelivered assignment = %+v", second)
	}
	sendAgentAck(t, secondConn, "runner.accepted", messageID, runnerID)
	if code := heartbeat(t, h.server.URL, runnerID, second.AgentToken, "running"); code != http.StatusNoContent {
		t.Fatalf("running heartbeat = %d", code)
	}
	if code := heartbeat(t, h.server.URL, runnerID, second.AgentToken, "completed"); code != http.StatusNoContent {
		t.Fatalf("completed heartbeat = %d", code)
	}
	waitRunnerState(t, h, 1, runnerID, store.RunnerCompleted)
}

func TestAgentDuplicateStreamConnectionDropsPrevious(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")
	h.connect(t, "10")
	agent := h.enrollAgent(t, h.createAgentToken(t))
	runnerID := h.createAgentRunner(t, 1, agent.AgentID, "labic-linux-x64")

	first, _, err := h.dialAgent(t, agent.AgentToken)
	if err != nil {
		t.Fatal(err)
	}
	_, job := readAssignment(t, first)
	if job.RunnerID != runnerID {
		t.Fatalf("assignment = %d", job.RunnerID)
	}
	second, _, err := h.dialAgent(t, agent.AgentToken)
	if err != nil {
		t.Fatal(err)
	}
	defer second.CloseNow()
	_, reassigned := readAssignment(t, second)
	if reassigned.RunnerID != runnerID || reassigned.AgentToken == job.AgentToken {
		t.Fatalf("reassignment = %+v (old token %q)", reassigned, job.AgentToken)
	}
	first.CloseNow()
	waitRunnerState(t, h, 1, runnerID, store.RunnerEnrolled)
}

func TestAgentRevokeClosesStreamAndRevokesRunners(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")
	h.connect(t, "10")
	agent := h.enrollAgent(t, h.createAgentToken(t))
	runningID := h.createAgentRunner(t, 1, agent.AgentID, "labic-linux-x64")
	pendingID := h.createAgentRunner(t, 1, agent.AgentID, "labic-linux-x64")

	conn, _, err := h.dialAgent(t, agent.AgentToken)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	messageID, job := readAssignment(t, conn)
	if job.RunnerID != runningID {
		t.Fatalf("assignment = %d", job.RunnerID)
	}
	sendAgentAck(t, conn, "runner.accepted", messageID, runningID)
	if code := heartbeat(t, h.server.URL, runningID, job.AgentToken, "running"); code != http.StatusNoContent {
		t.Fatalf("running heartbeat = %d", code)
	}
	readDone := make(chan error, 1)
	go func() {
		for {
			typ, body, err := conn.Read(context.Background())
			if err != nil {
				readDone <- err
				return
			}
			if typ == websocket.MessageText && strings.Contains(string(body), "server.disconnect") {
				continue
			}
		}
	}()

	form := url.Values{"csrf": {h.cookie(t, csrfCookie)}}
	resp, _ := h.postFormBody(t, "/agents/"+strconv.FormatInt(agent.AgentID, 10)+"/revoke", form)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("revoke agent = %d", resp.StatusCode)
	}
	var readErr error
	select {
	case readErr = <-readDone:
	case <-time.After(2 * time.Second):
		t.Fatal("stream stayed open after revoke")
	}
	if websocket.CloseStatus(readErr) != websocket.StatusPolicyViolation {
		t.Fatalf("close status = %v, error = %v", websocket.CloseStatus(readErr), readErr)
	}
	waitRunnerState(t, h, 1, runningID, store.RunnerRevoked)
	waitRunnerState(t, h, 1, pendingID, store.RunnerRevoked)
	waitAudit(t, h, 1, "agent_revoked")
	if _, _, err := h.dialAgent(t, agent.AgentToken); err == nil {
		t.Fatal("revoked agent opened a new stream")
	}
}

func TestAgentRunnerCrossTenantTargetForbidden(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		singleUser(t, gh)
		gh.codes["bob-code"] = "bob-token"
		gh.users["bob-token"] = githubclient.User{ID: 2, Login: "bob", Name: "Bob"}
		gh.insts["bob-token"] = []githubclient.Installation{{ID: 20, AccountLogin: "bob"}}
		gh.repos["bob-token"] = map[int64][]githubclient.Repo{20: {{ID: 201, FullName: "bob/one"}}}
	})
	h.login(t, "alice-code")
	h.connect(t, "10")
	agent := h.enrollAgent(t, h.createAgentToken(t))

	h.logout(t)
	h.login(t, "bob-code")
	h.connect(t, "20")
	form := url.Values{
		"csrf":          {h.cookie(t, csrfCookie)},
		"repository_id": {"201"},
		"machine_id":    {"agent:" + strconv.FormatInt(agent.AgentID, 10)},
		"label":         {"labic-linux-x64"},
	}
	resp, _ := h.postFormBody(t, "/runners", form)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-tenant agent target = %d", resp.StatusCode)
	}
	resp, body := h.get(t, "/dashboard")
	if resp.StatusCode != http.StatusOK || strings.Contains(body, "alice-box") || strings.Contains(body, `value="agent:`) {
		t.Fatal("dashboard leaked another tenant's agent target")
	}
}

type fakeHostRunner struct {
	configured chan hostConfigureEvent
	results    chan error
}

type hostConfigureEvent struct {
	repositoryURL     string
	registrationToken string
	labels            string
}

func (f *fakeHostRunner) Configure(_ context.Context, repositoryURL, registrationToken, labels string) error {
	f.configured <- hostConfigureEvent{repositoryURL: repositoryURL, registrationToken: registrationToken, labels: labels}
	return nil
}

func (f *fakeHostRunner) Run(ctx context.Context) error {
	select {
	case err := <-f.results:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type testHost struct {
	id       int64
	token    string
	logs     *lockedBuffer
	done     chan error
	finished chan struct{}
	cancel   context.CancelFunc
}

func startTestHost(t *testing.T, h *harness, stateDir string, runner agentpkg.Runner, runnerDir string) *testHost {
	t.Helper()
	token := ""
	if stateDir == "" {
		stateDir = t.TempDir()
		token = h.createAgentToken(t)
	}
	logs := &lockedBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	host := &agentpkg.HostRunner{
		Client:        &agentpkg.HostClient{BaseURL: h.server.URL},
		StateDir:      stateDir,
		RegisterToken: token,
		MetricsEvery:  time.Hour,
		RunnerDir:     runnerDir,
		Runner:        runner,
		Log:           slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		done <- host.Run(ctx)
	}()
	out := &testHost{token: token, logs: logs, done: done, finished: finished, cancel: cancel}
	t.Cleanup(func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(2 * time.Second):
		}
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		agents, _ := h.agentsAPI(t)
		if len(agents) == 1 && agents[0].Online {
			out.id = agents[0].ID
			return out
		}
		select {
		case <-finished:
			t.Fatalf("host agent stopped before connecting: %v", <-done)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("host agent never came online")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func waitHostConfigured(t *testing.T, runner *fakeHostRunner) hostConfigureEvent {
	t.Helper()
	select {
	case event := <-runner.configured:
		return event
	case <-time.After(3 * time.Second):
		t.Fatal("runner was not configured")
		return hostConfigureEvent{}
	}
}

func waitAgentIdle(t *testing.T, h *harness) agentJSON {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		agents, _ := h.agentsAPI(t)
		if len(agents) == 1 && agents[0].Online && !agents[0].Busy {
			return agents[0]
		}
		if time.Now().After(deadline) {
			t.Fatalf("agent did not become idle: %+v", agents)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestHostAgentExecutesAssignedRunners(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")
	h.connect(t, "10")
	runner := &fakeHostRunner{
		configured: make(chan hostConfigureEvent, 4),
		results:    make(chan error, 4),
	}
	host := startTestHost(t, h, "", runner, t.TempDir())

	firstID := h.createAgentRunner(t, 1, host.id, "labic-linux-x64")
	call := waitHostConfigured(t, runner)
	if call.repositoryURL != "https://github.com/acme/one" || call.registrationToken != "reg-acme/one" || call.labels != "labic-linux-x64" {
		t.Fatalf("configure = %+v", call)
	}
	waitRunnerState(t, h, 1, firstID, store.RunnerRunning)
	runner.results <- nil
	waitRunnerState(t, h, 1, firstID, store.RunnerCompleted)
	waitAgentIdle(t, h)

	secondID := h.createAgentRunner(t, 1, host.id, "labic-linux-x64")
	waitHostConfigured(t, runner)
	waitRunnerState(t, h, 1, secondID, store.RunnerRunning)
	runner.results <- errors.New("job failed")
	waitRunnerState(t, h, 1, secondID, store.RunnerFailed)
	if agents, _ := h.agentsAPI(t); len(agents) != 1 || !agents[0].Online {
		t.Fatalf("agent went offline after a failed job: %+v", agents)
	}
	waitAgentIdle(t, h)

	thirdID := h.createAgentRunner(t, 1, host.id, "labic-linux-x64")
	waitHostConfigured(t, runner)
	waitRunnerState(t, h, 1, thirdID, store.RunnerRunning)
	runner.results <- nil
	waitRunnerState(t, h, 1, thirdID, store.RunnerCompleted)

	resp, body := h.get(t, "/dashboard")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dashboard = %d", resp.StatusCode)
	}
	for _, action := range []string{"runner_dispatched", "runner_completed", "runner_failed"} {
		if !strings.Contains(body, action) {
			t.Fatalf("audit is missing %q", action)
		}
	}
	logs := host.logs.String()
	for _, secret := range []string{"reg-acme/one", host.token} {
		if secret == "" {
			continue
		}
		if strings.Contains(logs, secret) {
			t.Fatalf("host logs contain %q", secret)
		}
	}
}

func TestHostAgentWithoutRunnerDirDoesNotAcceptJobs(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")
	h.connect(t, "10")
	runner := &fakeHostRunner{
		configured: make(chan hostConfigureEvent, 4),
		results:    make(chan error, 4),
	}
	host := startTestHost(t, h, "", runner, "")
	runnerID := h.createAgentRunner(t, 1, host.id, "labic-linux-x64")
	time.Sleep(300 * time.Millisecond)
	waitRunnerState(t, h, 1, runnerID, store.RunnerPending)
	select {
	case call := <-runner.configured:
		t.Fatalf("monitor-only agent configured a runner: %+v", call)
	default:
	}
	waitAgentIdle(t, h)
}

func TestHostAgentStopsAfterRevoke(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")
	h.connect(t, "10")
	token := h.createAgentToken(t)
	stateDir := t.TempDir()
	runner := &fakeHostRunner{
		configured: make(chan hostConfigureEvent, 4),
		results:    make(chan error, 4),
	}
	// Use the same state directory so a restarted agent reuses its identity.
	logs := &bytes.Buffer{}
	ctx, cancel := context.WithCancel(context.Background())
	host := &agentpkg.HostRunner{
		Client:        &agentpkg.HostClient{BaseURL: h.server.URL},
		StateDir:      stateDir,
		RegisterToken: token,
		MetricsEvery:  time.Hour,
		RunnerDir:     t.TempDir(),
		Runner:        runner,
		Log:           slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	done := make(chan error, 1)
	go func() { done <- host.Run(ctx) }()
	defer cancel()
	deadline := time.Now().Add(5 * time.Second)
	var agentID int64
	for {
		agents, _ := h.agentsAPI(t)
		if len(agents) == 1 && agents[0].Online {
			agentID = agents[0].ID
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("host agent never came online")
		}
		time.Sleep(20 * time.Millisecond)
	}
	form := url.Values{"csrf": {h.cookie(t, csrfCookie)}}
	resp, _ := h.postFormBody(t, "/agents/"+strconv.FormatInt(agentID, 10)+"/revoke", form)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("revoke = %d", resp.StatusCode)
	}
	select {
	case err := <-done:
		if !errors.Is(err, agentpkg.ErrAgentRevoked) {
			t.Fatalf("host stopped with %v, want ErrAgentRevoked", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("host agent did not stop after revoke")
	}

	restarted := &agentpkg.HostRunner{
		Client:       &agentpkg.HostClient{BaseURL: h.server.URL},
		StateDir:     stateDir,
		MetricsEvery: time.Hour,
		RunnerDir:    t.TempDir(),
		Runner:       runner,
		Log:          slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
	}
	if err := restarted.Run(context.Background()); !errors.Is(err, agentpkg.ErrAgentRevoked) {
		t.Fatalf("revoked agent restart = %v, want ErrAgentRevoked", err)
	}
}
