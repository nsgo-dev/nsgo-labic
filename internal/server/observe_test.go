package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nsgo-dev/nsgo-labic/internal/buildrunner"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/logging"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// logTo sends the log of a test to a buffer in a format.
func logTo(t *testing.T, format string) *lockedBuffer {
	t.Helper()
	logs, before := &lockedBuffer{}, slog.Default()
	slog.SetDefault(slog.New(logging.NewHandler(logs, format)))
	t.Cleanup(func() { slog.SetDefault(before) })
	return logs
}

func scrape(t *testing.T, s *Server) string {
	t.Helper()
	answer := httptest.NewRecorder()
	s.MetricsHandler().ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if answer.Code != http.StatusOK {
		t.Fatalf("metrics = %d %s", answer.Code, answer.Body)
	}
	return answer.Body.String()
}

func TestMetrics(t *testing.T) {
	h := buildHarnessWith(t, "", "team", func(b *config.Builds) { b.MachineHourUSD, b.MonthlyBudgetUSD = 0.5, 30 })
	h.app.cfg.MetricsListen = ":9090"
	h.app.now = func() time.Time { return h.clock }
	public := httptest.NewServer(h.app.observe(h.app.Handler()))
	t.Cleanup(public.Close)

	h.start(t)
	h.claim(t, "session")
	h.app.endBuild(t.Context(), h.latest(t).ID, store.BuildSucceeded, "")
	h.machines.launchErr = errors.New("no quota")
	h.start(t)
	h.clock = h.clock.Add(90 * time.Second)
	for _, path := range []string{"/healthz", "/builds/1?token=x", "/no/such/page", "/api/cloud/v1/builds/7"} {
		resp, err := http.Get(public.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	text := scrape(t, h.app)
	for _, want := range []string{
		`labic_database_up 1`, `labic_builds_open{os="linux",status="queued"} 1`, `labic_builds_open{os="macos",status="running"} 0`,
		`labic_build_queue_oldest_seconds{os="linux"} 90`, `labic_build_launches_stopped 0`,
		`labic_build_launches_total{result="started"} 1`, `labic_build_launches_total{result="failed"} 1`,
		`labic_builds_ended_total{os="linux",status="succeeded"} 1`, `labic_build_wait_seconds_count{os="linux",plan="paid"} 1`,
		`labic_build_budget_used_ratio{period="month"}`, `labic_build_machines_unneeded `,
		`labic_http_requests_total{code="200",part="health"} 1`, `labic_http_requests_total{code="404",part="none"} 1`, `labic_http_requests_total{code="401",part="api"} 1`,
		`go_goroutines `,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("no %s", want)
		}
	}
	// A name in a label would add a series for everybody who uses the service, and tell about them.
	for _, private := range []string{"acme", "alice", "/builds/1", "no quota"} {
		if strings.Contains(text, private) {
			t.Errorf("the metrics name %q", private)
		}
	}
	allowed := []string{"os", "status", "result", "plan", "period", "part", "code", "pass", "work", "le", "quantile", "version"}
	for _, match := range regexp.MustCompile(`[{,]([a-z_]+)="`).FindAllStringSubmatch(text, -1) {
		if !slices.Contains(allowed, match[1]) {
			t.Errorf("a label %q", match[1])
		}
	}

	h.app.store = brokenDatabase{h.store}
	if text = scrape(t, h.app); !strings.Contains(text, "labic_database_up 0") || strings.Contains(text, "labic_builds_open") {
		t.Error("the metrics of a server without its database do not say so")
	}
}

// TestMetricsOfWhatFails looks at a pass that has never worked and at a machine that stays.
func TestMetricsOfWhatFails(t *testing.T) {
	h := newBuildHarness(t, "", "team")
	h.app.now = func() time.Time { return h.clock }
	h.app.metrics.expect("check", h.clock)
	build := h.start(t)
	h.machines.destroyErr = errors.New("503 Service Unavailable")
	h.clock = h.clock.Add(2 * time.Hour)
	h.app.endBuild(t.Context(), build.ID, store.BuildSucceeded, "")
	h.clock = h.clock.Add(time.Minute)
	text := scrape(t, h.app)
	// The machine worked for two hours, and only the time after that is wrong.
	for _, want := range []string{"labic_build_machines_unneeded 1", "labic_build_machines_unneeded_oldest_seconds 60", `labic_pass_success_timestamp_seconds{pass="check"} `} {
		if !strings.Contains(text, want) {
			t.Errorf("no %s", want)
		}
	}
}

// brokenDatabase answers nothing.
type brokenDatabase struct{ store.Store }

func (brokenDatabase) Ping(context.Context) error { return errors.New("connection refused") }

func (brokenDatabase) OpenBuilds(context.Context) ([]store.Build, error) {
	return nil, errors.New("connection refused")
}

// TestMetricsStayPrivate asks the public listener for them.
func TestMetricsStayPrivate(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		singleUser(t, gh)
		cfg.MetricsListen = ":9090"
	})
	for _, path := range []string{"/metrics", "/metrics/", "//metrics", "/api/v1/metrics", "/static/../metrics"} {
		req, err := http.NewRequest(http.MethodGet, h.server.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.URL.Path = path
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK || bytes.Contains(body, []byte("labic_")) || bytes.Contains(body, []byte("go_goroutines")) {
			t.Errorf("%s = %d", path, resp.StatusCode)
		}
	}
}

func TestReady(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	now := time.Now()
	h.app.now = func() time.Time { return now }
	want := func(when string, status int) {
		t.Helper()
		if resp, body := h.get(t, "/readyz"); resp.StatusCode != status {
			t.Errorf("%s: /readyz = %d %q, want %d", when, resp.StatusCode, body, status)
		}
	}
	h.app.store = brokenDatabase{h.store}
	want("before the database answered", http.StatusServiceUnavailable)
	h.app.store = h.store
	want("with the database", http.StatusOK)
	h.app.store = brokenDatabase{h.store}
	now = now.Add(time.Minute)
	want("during a short failure", http.StatusOK)
	now = now.Add(2 * time.Minute)
	want("during a long failure", http.StatusServiceUnavailable)
	h.app.store = h.store
	want("after it", http.StatusOK)
	h.app.StopLaunches()
	want("while the process stops", http.StatusServiceUnavailable)
	// A process that stops, or that lost its database, is alive.
	h.app.store = brokenDatabase{h.store}
	if resp, _ := h.get(t, "/static/favicon.svg"); resp.StatusCode != http.StatusOK {
		t.Errorf("the path of the liveness probe = %d", resp.StatusCode)
	}
}

func TestRequestLog(t *testing.T) {
	logs := logTo(t, logging.JSON)
	h := newBuildHarness(t, "", "starter")
	h.app.cfg.LogFormat = logging.JSON
	server := httptest.NewServer(h.app.observe(h.app.Handler()))
	t.Cleanup(server.Close)
	build := h.start(t)
	h.machines.destroyErr = errors.New("Delete \"https://compute.test/x?access_token=ya29.secret\": refused")
	req, _ := http.NewRequest(http.MethodPost, server.URL+""+buildrunner.ClaimPath+"?signature=query-secret", strings.NewReader(fmt.Sprintf(`{"protocol":%d,"session_token":%q}`, buildrunner.Protocol, strings.Repeat("session", 5))))
	req.Header.Set("Authorization", "Bearer "+h.machines.last(t).LaunchToken)
	req.Header.Set(requestIDHeader, "chosen-by-the-caller")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	id := resp.Header.Get(requestIDHeader)
	if len(id) != 16 {
		t.Fatalf("request id = %q", id)
	}
	h.app.endBuild(t.Context(), build.ID, store.BuildFailed, "")

	text := logs.String()
	for _, secret := range []string{"query-secret", "ya29", h.machines.last(t).LaunchToken, "chosen-by-the-caller", "sessionsession"} {
		if strings.Contains(text, secret) {
			t.Errorf("the log has %q:\n%s", secret, text)
		}
	}
	found := false
	for line := range strings.Lines(text) {
		entry := map[string]any{}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("%v: %s", err, line)
		}
		if entry["msg"] == "request" && entry["request"] == id {
			found = true
			if entry["build"] != float64(build.ID) || entry["route"] != "POST "+buildrunner.ClaimPath || entry["method"] != "POST" {
				t.Errorf("the line of the request = %s", line)
			}
		}
	}
	if !found {
		t.Errorf("no line for request %s:\n%s", id, text)
	}
}

// TestSilentWithoutItsSettings is what the runner service relies on: no line, no header and no wrapper more than before.
func TestSilentWithoutItsSettings(t *testing.T) {
	logs := logTo(t, logging.Text)
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	resp, _ := h.get(t, "/healthz")
	if resp.Header.Get(requestIDHeader) != "" || logs.String() != "" {
		t.Errorf("headers %v, log %q", resp.Header, logs.String())
	}
	inner := http.NewServeMux()
	if got := h.app.observe(inner); got != http.Handler(inner) {
		t.Errorf("requests pass through %T", got)
	}
}

// TestObservedConnections keeps the connection within reach of WebSockets and streams.
func TestObservedConnections(t *testing.T) {
	logs := logTo(t, logging.JSON)
	s := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		singleUser(t, gh)
		cfg.LogFormat, cfg.MetricsListen = logging.JSON, ":9090"
	}).app
	mux := http.NewServeMux()
	mux.HandleFunc("GET /socket", func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		conn.Write(r.Context(), websocket.MessageText, []byte("hello"))
		conn.Close(websocket.StatusNormalClosure, "")
	})
	mux.HandleFunc("GET /stream", func(w http.ResponseWriter, r *http.Request) {
		if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Minute)); err != nil {
			t.Error(err)
		}
		io.WriteString(w, "part")
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
		}
	})
	mux.HandleFunc("GET /panic", func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	server := httptest.NewServer(s.observe(mux))
	t.Cleanup(server.Close)

	conn, _, err := websocket.Dial(t.Context(), strings.Replace(server.URL, "http", "ws", 1)+"/socket", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, message, err := conn.Read(t.Context()); err != nil || string(message) != "hello" {
		t.Errorf("message = %q, %v", message, err)
	}
	conn.CloseNow()
	resp, err := http.Get(server.URL + "/stream")
	if err != nil {
		t.Fatal(err)
	}
	if body, err := io.ReadAll(resp.Body); err != nil || string(body) != "part" {
		t.Errorf("stream = %q, %v", body, err)
	}
	resp.Body.Close()
	if _, err := http.Get(server.URL + "/panic"); err == nil {
		t.Error("an aborted answer arrived")
	}
	for _, want := range []string{`"route":"GET /socket","status":101`, `"route":"GET /stream","status":200`, `"route":"GET /panic","status":500`} {
		for deadline := time.Now().Add(5 * time.Second); !strings.Contains(logs.String(), want); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("no %s in\n%s", want, logs.String())
			}
		}
	}
}
