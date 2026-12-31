package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
)

var agentTokenPattern = regexp.MustCompile(`id="agent-token">([^<]+)<`)

func (h *harness) createAgentToken(t *testing.T) string {
	t.Helper()
	form := url.Values{"csrf": {h.cookie(t, csrfCookie)}}
	resp, body := h.postFormBody(t, "/agent-tokens", form)
	match := agentTokenPattern.FindStringSubmatch(body)
	if resp.StatusCode != http.StatusOK || match == nil {
		t.Fatalf("create agent token = %d, token found = %v", resp.StatusCode, match != nil)
	}
	return match[1]
}

func (h *harness) postAgentJSON(t *testing.T, path, token string, payload any) (*http.Response, string) {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, h.server.URL+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer resp.Body.Close()
	reply, _ := io.ReadAll(resp.Body)
	return resp, string(reply)
}

func testAgentProfile() agentEnrollRequest {
	return agentEnrollRequest{
		Name:             "alice-box",
		OS:               "linux",
		Arch:             "amd64",
		CPUModel:         "Example CPU",
		CPUCores:         8,
		MemoryTotalBytes: 16 << 30,
		MemoryType:       "DDR4",
		DiskType:         "nvme",
		DiskTotalBytes:   500 << 30,
	}
}

func (h *harness) enrollAgent(t *testing.T, token string) agentEnrollResponse {
	t.Helper()
	payload := testAgentProfile()
	payload.Token = token
	resp, body := h.postAgentJSON(t, "/api/v1/agent-enroll", "", payload)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("agent enroll = %d: %s", resp.StatusCode, body)
	}
	var enrollment agentEnrollResponse
	if err := json.Unmarshal([]byte(body), &enrollment); err != nil {
		t.Fatal(err)
	}
	if enrollment.AgentID <= 0 || enrollment.AgentToken == "" {
		t.Fatalf("incomplete enrollment: %+v", enrollment)
	}
	return enrollment
}

func (h *harness) agentsAPI(t *testing.T) ([]agentJSON, []agentGroupJSON) {
	t.Helper()
	resp, body := h.get(t, "/api/agents")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("agents api = %d: %s", resp.StatusCode, body)
	}
	var payload struct {
		Agents []agentJSON      `json:"agents"`
		Groups []agentGroupJSON `json:"groups"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatal(err)
	}
	return payload.Agents, payload.Groups
}

func (h *harness) streamURL() string {
	return h.server.URL + "/api/v1/agents/stream"
}

func (h *harness) streamWebsocketURL() string {
	return strings.Replace(h.server.URL, "http://", "ws://", 1) + "/api/v1/agents/stream"
}

func (h *harness) dialAgent(t *testing.T, token string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	header := http.Header{}
	header.Set("Authorization", "Bearer "+token)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return websocket.Dial(ctx, h.streamWebsocketURL(), &websocket.DialOptions{HTTPHeader: header})
}

func TestAgentEnrollmentAndMetrics(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")
	h.connect(t, "10")

	token := h.createAgentToken(t)
	enrollment := h.enrollAgent(t, token)

	if resp, body := h.postAgentJSON(t, "/api/v1/agent-enroll", "", map[string]any{
		"token": token, "name": "again", "os": "linux",
	}); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("second enrollment = %d: %s", resp.StatusCode, body)
	}

	resp, body := h.get(t, "/agents")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dashboard = %d", resp.StatusCode)
	}
	body = readable(body)
	for _, want := range []string{"alice-box", "linux,x64,mem-16g,disk-nvme", "DDR4"} {
		if !bytes.Contains([]byte(body), []byte(want)) {
			t.Fatalf("the page for agents is missing %q", want)
		}
	}

	agents, _ := h.agentsAPI(t)
	if len(agents) != 1 || agents[0].Online || agents[0].ID != enrollment.AgentID {
		t.Fatalf("agents api = %+v", agents)
	}

	metrics := map[string]any{
		"cpu_percent": 12.5, "load1": 1.25,
		"memory_used_bytes": 4 << 30, "disk_used_bytes": 100 << 30,
	}
	resp, body = h.postAgentJSON(t, "/api/v1/agents/metrics", enrollment.AgentToken, metrics)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("metrics = %d: %s", resp.StatusCode, body)
	}
	agents, _ = h.agentsAPI(t)
	if agents[0].CPUPercent != 12.5 || agents[0].MemoryUsedBytes != 4<<30 {
		t.Fatalf("metrics not visible: %+v", agents[0])
	}

	if resp, _ := h.postAgentJSON(t, "/api/v1/agents/metrics", "", metrics); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("metrics without token = %d", resp.StatusCode)
	}
	if resp, _ := h.postAgentJSON(t, "/api/v1/agents/metrics", "bad-token", metrics); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("metrics with bad token = %d", resp.StatusCode)
	}
}

func TestAgentEnrollmentRejections(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")

	unknown := testAgentProfile()
	unknown.Token = "missing"
	if resp, _ := h.postAgentJSON(t, "/api/v1/agent-enroll", "", unknown); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unknown token = %d", resp.StatusCode)
	}

	raw := "expired-raw"
	// The store hashes the value, so create the row with the hash the handler
	// will compute for this raw token.
	if _, err := h.store.CreateAgentEnrollToken(context.Background(), 1, hashToken(raw), time.Now().Add(-time.Minute), "user"); err != nil {
		t.Fatal(err)
	}
	if resp, body := h.postAgentJSON(t, "/api/v1/agent-enroll", "", map[string]any{
		"token": raw, "name": "box", "os": "linux",
	}); resp.StatusCode != http.StatusGone {
		t.Fatalf("expired token = %d: %s", resp.StatusCode, body)
	}

	token := h.createAgentToken(t)
	payload := testAgentProfile()
	payload.Token = token
	payload.Name = ""
	if resp, _ := h.postAgentJSON(t, "/api/v1/agent-enroll", "", payload); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty name = %d", resp.StatusCode)
	}
	payload = testAgentProfile()
	payload.Token = token
	payload.MemoryTotalBytes = -1
	if resp, _ := h.postAgentJSON(t, "/api/v1/agent-enroll", "", payload); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("negative memory = %d", resp.StatusCode)
	}
}

func TestAgentMetricsHardening(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		cfg.Agents.MetricsPerMinute = 1000
		singleUser(t, gh)
	})
	h.login(t, "alice-code")
	enrollment := h.enrollAgent(t, h.createAgentToken(t))

	valid := map[string]any{
		"cpu_percent": 5.0, "load1": 0.5,
		"memory_used_bytes": 1 << 30, "disk_used_bytes": 10 << 30,
	}
	bad := []map[string]any{
		{"cpu_percent": 101, "load1": 0.5},
		{"cpu_percent": 5, "load1": -1},
		{"cpu_percent": 5, "load1": 0.5, "memory_used_bytes": -1},
		{"cpu_percent": 5, "load1": 0.5, "memory_used_bytes": 17 << 30},
		{"cpu_percent": 5, "load1": 0.5, "disk_used_bytes": 501 << 30},
	}
	for _, payload := range bad {
		if resp, body := h.postAgentJSON(t, "/api/v1/agents/metrics", enrollment.AgentToken, payload); resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("bad metrics %v = %d: %s", payload, resp.StatusCode, body)
		}
	}

	agents, _ := h.agentsAPI(t)
	if agents[0].CPUPercent != 0 || agents[0].MemoryUsedBytes != 0 {
		t.Fatalf("invalid samples wrote data: %+v", agents[0])
	}

	// A malformed body must not write a sample.
	req, _ := http.NewRequest(http.MethodPost, h.server.URL+"/api/v1/agents/metrics", strings.NewReader("{"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+enrollment.AgentToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("malformed metrics = %d", resp.StatusCode)
	}

	oversized := `{"cpu_percent":1,"load1":0.1,"memory_used_bytes":0,"disk_used_bytes":0}` +
		strings.Repeat(" ", maxAgentJSONBody)
	req, _ = http.NewRequest(http.MethodPost, h.server.URL+"/api/v1/agents/metrics", strings.NewReader(oversized))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+enrollment.AgentToken)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	oversizedBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized metrics = %d: %s", resp.StatusCode, oversizedBody)
	}

	if resp, body := h.postAgentJSON(t, "/api/v1/agents/metrics", enrollment.AgentToken, valid); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("valid metrics = %d: %s", resp.StatusCode, body)
	}
}

func TestAgentMetricsRateLimit(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		cfg.Agents.MetricsPerMinute = 1
		singleUser(t, gh)
	})
	h.login(t, "alice-code")
	enrollment := h.enrollAgent(t, h.createAgentToken(t))
	valid := map[string]any{
		"cpu_percent": 5.0, "load1": 0.5,
		"memory_used_bytes": 1 << 30, "disk_used_bytes": 10 << 30,
	}
	for i := 0; i < 2; i++ {
		if resp, body := h.postAgentJSON(t, "/api/v1/agents/metrics", enrollment.AgentToken, valid); resp.StatusCode != http.StatusNoContent {
			t.Fatalf("valid metrics %d = %d: %s", i, resp.StatusCode, body)
		}
	}
	resp, body := h.postAgentJSON(t, "/api/v1/agents/metrics", enrollment.AgentToken, valid)
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("rate limited metrics = %d %q: %s", resp.StatusCode, resp.Header.Get("Retry-After"), body)
	}
}

func TestAgentStreamRejectsUnauthenticatedUpgrade(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	req, err := http.NewRequest(http.MethodGet, h.streamURL(), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("Upgrade") != "" {
		t.Fatalf("unauthenticated stream = %d upgrade=%q", resp.StatusCode, resp.Header.Get("Upgrade"))
	}

	conn, _, err := h.dialAgent(t, "bad-token")
	if conn != nil {
		conn.CloseNow()
	}
	if err == nil {
		t.Fatal("bad token opened a stream")
	}
}

func TestAgentStreamPresenceAndRevoke(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")
	enrollment := h.enrollAgent(t, h.createAgentToken(t))

	conn, _, err := h.dialAgent(t, enrollment.AgentToken)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.CloseNow()
	readErr := make(chan error, 1)
	go func() {
		for {
			if _, _, err := conn.Read(context.Background()); err != nil {
				readErr <- err
				return
			}
		}
	}()

	deadline := time.Now().Add(2 * time.Second)
	for {
		agents, _ := h.agentsAPI(t)
		if len(agents) == 1 && agents[0].Online {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("agent never became online")
		}
		time.Sleep(10 * time.Millisecond)
	}

	form := url.Values{"csrf": {h.cookie(t, csrfCookie)}}
	if resp, _ := h.postFormBody(t, "/agents/"+strconv.FormatInt(enrollment.AgentID, 10)+"/revoke", form); resp.StatusCode != http.StatusFound {
		t.Fatalf("revoke = %d", resp.StatusCode)
	}
	select {
	case err := <-readErr:
		if websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
			t.Fatalf("close status = %v, error = %v", websocket.CloseStatus(err), err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stream stayed open after revoke")
	}
	agents, _ := h.agentsAPI(t)
	if len(agents) != 0 {
		t.Fatalf("revoked agent listed: %+v", agents)
	}
}

func TestAgentStreamLimitAndMetricsStayUp(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		cfg.Agents.MaxStreams = 1
		singleUser(t, gh)
	})
	h.login(t, "alice-code")
	first := h.enrollAgent(t, h.createAgentToken(t))
	second := h.enrollAgent(t, h.createAgentToken(t))

	conn, _, err := h.dialAgent(t, first.AgentToken)
	if err != nil {
		t.Fatalf("first dial: %v", err)
	}
	defer conn.CloseNow()
	go func() {
		for {
			if _, _, err := conn.Read(context.Background()); err != nil {
				return
			}
		}
	}()

	limited, resp, err := h.dialAgent(t, second.AgentToken)
	if limited != nil {
		limited.CloseNow()
	}
	if err == nil {
		t.Fatal("second stream ignored the limit")
	}
	if resp == nil || resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("limited dial = %+v %v", resp, err)
	}

	payload := map[string]any{
		"cpu_percent": 1.0, "load1": 0.1,
		"memory_used_bytes": 1 << 30, "disk_used_bytes": 1 << 30,
	}
	if resp, body := h.postAgentJSON(t, "/api/v1/agents/metrics", second.AgentToken, payload); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("metrics while full = %d: %s", resp.StatusCode, body)
	}
}

func TestAgentGroupsAndCrossTenant(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		singleUser(t, gh)
		gh.codes["bob-code"] = "bob-token"
		gh.users["bob-token"] = githubclient.User{ID: 2, Login: "bob", Name: "Bob"}
		gh.insts["bob-token"] = []githubclient.Installation{{ID: 20, AccountLogin: "bob"}}
		gh.repos["bob-token"] = map[int64][]githubclient.Repo{20: {{ID: 201, FullName: "bob/one"}}}
	})
	h.login(t, "alice-code")
	enrollment := h.enrollAgent(t, h.createAgentToken(t))

	form := url.Values{
		"csrf": {h.cookie(t, csrfCookie)},
		"name": {"build-pool"},
	}
	if resp, _ := h.postFormBody(t, "/agent-groups", form); resp.StatusCode != http.StatusFound {
		t.Fatalf("create group = %d", resp.StatusCode)
	}
	_, groups := h.agentsAPI(t)
	if len(groups) != 1 || groups[0].Name != "build-pool" {
		t.Fatalf("groups = %+v", groups)
	}
	form = url.Values{
		"csrf":     {h.cookie(t, csrfCookie)},
		"group_id": {strconv.FormatInt(groups[0].ID, 10)},
	}
	if resp, _ := h.postFormBody(t, "/agents/"+strconv.FormatInt(enrollment.AgentID, 10)+"/group", form); resp.StatusCode != http.StatusFound {
		t.Fatalf("assign group = %d", resp.StatusCode)
	}
	agents, _ := h.agentsAPI(t)
	if agents[0].GroupName != "build-pool" {
		t.Fatalf("agent group = %+v", agents[0])
	}
	for _, path := range []string{"/agents", "/groups"} {
		if resp, body := h.get(t, path); resp.StatusCode != http.StatusOK || !bytes.Contains([]byte(body), []byte("build-pool")) {
			t.Fatalf("%s did not render the group: %d", path, resp.StatusCode)
		}
	}

	h.logout(t)
	h.login(t, "bob-code")
	h.connect(t, "20")
	for _, path := range []string{"/dashboard", "/agents", "/groups", "/queue", "/jobs", "/runners", "/events", "/cloud"} {
		if resp, body := h.get(t, path); resp.StatusCode != http.StatusOK || bytes.Contains([]byte(body), []byte("alice-box")) {
			t.Fatalf("%s = %d, or it leaked another tenant's agent", path, resp.StatusCode)
		}
	}
	form = url.Values{"csrf": {h.cookie(t, csrfCookie)}}
	if resp, _ := h.postFormBody(t, "/agents/"+strconv.FormatInt(enrollment.AgentID, 10)+"/revoke", form); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-tenant revoke = %d", resp.StatusCode)
	}
}

func TestAgentStateOnlyStoresHash(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")
	raw := h.createAgentToken(t)
	enrollment := h.enrollAgent(t, raw)
	if strings.Contains(enrollment.AgentToken, raw) {
		t.Fatal("enrollment returned the one-time token")
	}
	if _, err := h.store.AgentByTokenHash(context.Background(), enrollment.AgentToken); err == nil {
		t.Fatal("agent token is stored in plaintext")
	}
	if _, err := h.store.AgentByTokenHash(context.Background(), hashToken(enrollment.AgentToken)); err != nil {
		t.Fatalf("agent token hash is not usable: %v", err)
	}
	agents, _ := h.store.AgentsByUser(context.Background(), 1)
	if len(agents) != 1 {
		t.Fatalf("agents = %d", len(agents))
	}
}

func TestAgentAuditTrail(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")
	enrollment := h.enrollAgent(t, h.createAgentToken(t))
	form := url.Values{"csrf": {h.cookie(t, csrfCookie)}}
	h.postFormBody(t, "/agents/"+strconv.FormatInt(enrollment.AgentID, 10)+"/revoke", form)

	_, body := h.get(t, "/events")
	for _, action := range []string{"Agent token created", "Agent enrolled", "Agent revoked"} {
		if !bytes.Contains([]byte(body), []byte(action)) {
			t.Fatalf("audit is missing %q", action)
		}
	}
}

func TestRateLimiterEvictsAndRejectsOverflow(t *testing.T) {
	limiter := newRateLimiter(60, 1, 2)
	now := time.Unix(1000, 0)
	limiter.now = func() time.Time { return now }
	if ok, _ := limiter.allow("a"); !ok {
		t.Fatal("first key rejected")
	}
	if ok, _ := limiter.allow("b"); !ok {
		t.Fatal("second key rejected")
	}
	if ok, _ := limiter.allow("c"); ok {
		t.Fatal("overflow key accepted")
	}
	now = now.Add(2 * time.Minute)
	if ok, _ := limiter.allow("c"); !ok {
		t.Fatal("idle buckets were not evicted")
	}
}

func TestAgentMetricsDoNotLeakAcrossUsers(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")
	enrollment := h.enrollAgent(t, h.createAgentToken(t))
	_ = enrollment

	agents, err := h.store.AgentsByUser(context.Background(), 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(agents) != 0 {
		t.Fatalf("agent visible to another user: %+v", agents)
	}
}

func TestAgentEnrollBodyLimit(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	payload := `{"token":"x","name":"box","os":"linux"}` + strings.Repeat(" ", maxAgentJSONBody)
	req, _ := http.NewRequest(http.MethodPost, h.server.URL+"/api/v1/agent-enroll", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized enroll = %d", resp.StatusCode)
	}

	req, _ = http.NewRequest(http.MethodPost, h.server.URL+"/api/v1/agent-enroll", strings.NewReader("{"))
	req.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("malformed enroll = %d", resp.StatusCode)
	}
}

func TestAgentStreamMalformedMessage(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")
	enrollment := h.enrollAgent(t, h.createAgentToken(t))
	conn, _, err := h.dialAgent(t, enrollment.AgentToken)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	go func() {
		for {
			if _, _, err := conn.Read(context.Background()); err != nil {
				return
			}
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, []byte("{")); err != nil {
		t.Fatal(err)
	}
	agents, _ := h.agentsAPI(t)
	if len(agents) != 1 || !agents[0].Online {
		t.Fatalf("malformed message dropped the stream: %+v", agents)
	}
}

func TestAgentHubDropsSlowConsumer(t *testing.T) {
	hub := newAgentHub(2)
	slow := &agentConn{send: make(chan []byte, 1), done: make(chan struct{})}
	fast := &agentConn{send: make(chan []byte, 1), done: make(chan struct{})}
	hub.mu.Lock()
	hub.conns[1] = slow
	hub.conns[2] = fast
	hub.mu.Unlock()
	slow.send <- []byte("queued")
	if hub.enqueue(1, []byte("dropped")) {
		t.Fatal("slow consumer accepted a message")
	}
	if !hub.enqueue(2, []byte("delivered")) {
		t.Fatal("healthy consumer was closed")
	}
}

func TestAgentStreamNoGoroutineLeak(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")
	enrollment := h.enrollAgent(t, h.createAgentToken(t))
	time.Sleep(20 * time.Millisecond)
	baseline := runtime.NumGoroutine()
	for i := 0; i < 8; i++ {
		conn, _, err := h.dialAgent(t, enrollment.AgentToken)
		if err != nil {
			t.Fatalf("dial %d: %v", i, err)
		}
		go func() {
			for {
				if _, _, err := conn.Read(context.Background()); err != nil {
					return
				}
			}
		}()
		conn.CloseNow()
	}
	deadline := time.Now().Add(3 * time.Second)
	for runtime.NumGoroutine() > baseline+5 {
		if time.Now().After(deadline) {
			t.Fatalf("goroutines = %d, baseline = %d", runtime.NumGoroutine(), baseline)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestAgentStreamPingKeepsConnectionOpen(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		cfg.Agents.PingInterval = 50 * time.Millisecond
		cfg.Agents.PongTimeout = 40 * time.Millisecond
		singleUser(t, gh)
	})
	h.login(t, "alice-code")
	enrollment := h.enrollAgent(t, h.createAgentToken(t))
	conn, _, err := h.dialAgent(t, enrollment.AgentToken)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	readErr := make(chan error, 1)
	go func() {
		for {
			if _, _, err := conn.Read(context.Background()); err != nil {
				readErr <- err
				return
			}
		}
	}()
	select {
	case err := <-readErr:
		t.Fatalf("stream closed during ping: %v", err)
	case <-time.After(250 * time.Millisecond):
	}
	agents, _ := h.agentsAPI(t)
	if len(agents) != 1 || !agents[0].Online {
		t.Fatalf("stream went offline during ping: %+v", agents)
	}
}
