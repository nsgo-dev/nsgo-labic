package server

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
)

const (
	validSpecs = `{"os":"linux","arch":"amd64","cpu_model":"AMD EPYC 7B12","cpu_threads":8,` +
		`"mem_bytes":17179869184,"mem_type":"ddr4","disk_bytes":549755813888,` +
		`"disk_type":"ssd","agent_version":"test"}`
	validTelemetry = `{"cpu_percent":37.5,"mem_used_bytes":1073741824,"disk_used_bytes":2147483648}`
)

func agentPost(t *testing.T, h *harness, path, token, body string, headers map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, h.server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	resp.Body.Close()
	return resp
}

func dialStream(t *testing.T, h *harness, token string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	endpoint := strings.Replace(h.server.URL, "http://", "ws://", 1) + "/api/v1/machines/stream"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return websocket.Dial(ctx, endpoint, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + token}},
	})
}

func readMessage(t *testing.T, conn *websocket.Conn) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read stream: %v", err)
	}
	return string(data)
}

func TestAgentEndpointsRequireValidToken(t *testing.T) {
	h, token, machineID := machineHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })

	for _, path := range []string{"/api/v1/machines/specs", "/api/v1/machines/telemetry"} {
		if resp := agentPost(t, h, path, "", "{}", nil); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s without a token = %d", path, resp.StatusCode)
		}
		if resp := agentPost(t, h, path, "forged-token", "{}", nil); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s with a forged token = %d", path, resp.StatusCode)
		}
	}
	if conn, _, err := dialStream(t, h, "forged-token"); err == nil {
		conn.Close(websocket.StatusNormalClosure, "")
		t.Fatal("the stream accepted a forged token")
	}

	form := url.Values{"csrf": {h.cookie(t, csrfCookie)}}
	resp, _ := h.postFormBody(t, "/machines/"+strconv.FormatInt(machineID, 10)+"/revoke", form)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("revoke = %d", resp.StatusCode)
	}
	if resp := agentPost(t, h, "/api/v1/machines/specs", token, validSpecs, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked specs = %d", resp.StatusCode)
	}
	if resp := agentPost(t, h, "/api/v1/machines/telemetry", token, validTelemetry, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked telemetry = %d", resp.StatusCode)
	}
	if conn, _, err := dialStream(t, h, token); err == nil {
		conn.Close(websocket.StatusNormalClosure, "")
		t.Fatal("the stream accepted a revoked machine")
	}
}

func TestAgentSpecsAreStoredAndRendered(t *testing.T) {
	h, token, _ := machineHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		singleUser(t, gh)
		cfg.Limits.TelemetryMinInterval = time.Millisecond
	})
	if resp := agentPost(t, h, "/api/v1/machines/specs", token, validSpecs, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("specs = %d", resp.StatusCode)
	}
	machine, err := h.store.MachineByTokenHash(context.Background(), hashToken(token))
	if err != nil {
		t.Fatal(err)
	}
	if machine.OS != "linux" || machine.Arch != "amd64" || machine.CPUThreads != 8 ||
		machine.MemBytes != 17179869184 || machine.MemType != "ddr4" ||
		machine.DiskBytes != 549755813888 || machine.DiskType != "ssd" || machine.SpecsReportedAt == nil {
		t.Fatalf("stored specs = %+v", machine)
	}
	_, body := h.get(t, "/dashboard")
	for _, want := range []string{"x86", "16g", "16.0 GiB", "ddr4", "ssd", "AMD EPYC 7B12"} {
		if !strings.Contains(body, want) {
			t.Fatalf("dashboard does not show %q", want)
		}
	}

	time.Sleep(2 * time.Millisecond)
	updated := `{"os":"linux","arch":"arm64","cpu_model":"Neoverse","cpu_threads":4,` +
		`"mem_bytes":8589934592,"mem_type":"xdimm","disk_bytes":274877906944,` +
		`"disk_type":"nvme","agent_version":"test"}`
	if resp := agentPost(t, h, "/api/v1/machines/specs", token, updated, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("second specs = %d", resp.StatusCode)
	}
	machine, err = h.store.MachineByTokenHash(context.Background(), hashToken(token))
	if err != nil {
		t.Fatal(err)
	}
	if machine.Arch != "arm64" || machine.MemBytes != 8589934592 || machine.DiskType != "nvme" {
		t.Fatalf("specs were not replaced: %+v", machine)
	}
	_, body = h.get(t, "/dashboard")
	for _, want := range []string{"arm", "8g", "nvme"} {
		if !strings.Contains(body, want) {
			t.Fatalf("dashboard does not show %q after the update", want)
		}
	}
}

func TestAgentTelemetryIsStoredRenderedAndRateLimited(t *testing.T) {
	h, _, _ := machineHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	token, _ := h.createMachine(t, "telemetry-box", "linux,x64")

	if resp := agentPost(t, h, "/api/v1/machines/telemetry", token, validTelemetry, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("telemetry = %d", resp.StatusCode)
	}
	machine, err := h.store.MachineByTokenHash(context.Background(), hashToken(token))
	if err != nil {
		t.Fatal(err)
	}
	if machine.CPUPercent != 37.5 || machine.MemUsedBytes != 1073741824 || machine.UsageReportedAt == nil {
		t.Fatalf("stored usage = %+v", machine)
	}
	if _, body := h.get(t, "/dashboard"); !strings.Contains(body, "37%") {
		t.Fatal("dashboard does not show the cpu percent")
	}

	resp := agentPost(t, h, "/api/v1/machines/telemetry", token,
		`{"cpu_percent":99,"mem_used_bytes":4,"disk_used_bytes":4}`, nil)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("second telemetry = %d", resp.StatusCode)
	}
	machine, err = h.store.MachineByTokenHash(context.Background(), hashToken(token))
	if err != nil {
		t.Fatal(err)
	}
	if machine.CPUPercent != 37.5 {
		t.Fatalf("a rate limited report changed the stored usage: %+v", machine)
	}
}

func TestAgentTelemetryRejectsBadInput(t *testing.T) {
	h, _, _ := machineHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	cases := []struct {
		name string
		body string
		want int
	}{
		{"invalid json", `{`, http.StatusBadRequest},
		{"negative cpu", `{"cpu_percent":-1,"mem_used_bytes":1,"disk_used_bytes":1}`, http.StatusBadRequest},
		{"cpu above 100", `{"cpu_percent":101,"mem_used_bytes":1,"disk_used_bytes":1}`, http.StatusBadRequest},
		{"negative usage", `{"cpu_percent":1,"mem_used_bytes":-1,"disk_used_bytes":1}`, http.StatusBadRequest},
		{"oversized body", `{"cpu_percent":1,"mem_used_bytes":` + strings.Repeat("1", 9000) + `}`, http.StatusRequestEntityTooLarge},
	}
	for i, tc := range cases {
		token, _ := h.createMachine(t, "bad-input-"+strconv.Itoa(i), "linux,x64")
		resp := agentPost(t, h, "/api/v1/machines/telemetry", token, tc.body, nil)
		if resp.StatusCode != tc.want {
			t.Fatalf("%s = %d, want %d", tc.name, resp.StatusCode, tc.want)
		}
	}
}

func TestAgentSpecsRejectsBadInput(t *testing.T) {
	h, _, _ := machineHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	token, _ := h.createMachine(t, "bad-specs", "linux,x64")
	resp := agentPost(t, h, "/api/v1/machines/specs", token,
		`{"os":"plan9","arch":"amd64","mem_bytes":1,"disk_bytes":1}`, nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown os = %d", resp.StatusCode)
	}
}

func TestAuthFailureBudgetAndRecovery(t *testing.T) {
	base := time.Now()
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		singleUser(t, gh)
		cfg.Limits.AuthFailuresPerMinute = 2
		cfg.Limits.TrustForwardedFor = true
	})
	h.login(t, "alice-code")
	h.connect(t, "10")
	h.app.now = func() time.Time { return base }
	token, _ := h.createMachine(t, "budget-box", "linux,x64")

	attacker := map[string]string{"X-Forwarded-For": "203.0.113.9"}
	for i := 0; i < 2; i++ {
		if resp := agentPost(t, h, "/api/v1/machines/specs", "forged", "{}", attacker); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("failure %d = %d", i+1, resp.StatusCode)
		}
	}
	if resp := agentPost(t, h, "/api/v1/machines/specs", "forged", "{}", attacker); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("third failure = %d", resp.StatusCode)
	}
	if resp := agentPost(t, h, "/api/v1/machines/specs", token, validSpecs, attacker); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("valid request from the blocked address = %d", resp.StatusCode)
	}
	other := map[string]string{"X-Forwarded-For": "203.0.113.10"}
	if resp := agentPost(t, h, "/api/v1/machines/specs", token, validSpecs, other); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("valid request from another address = %d", resp.StatusCode)
	}
	h.app.now = func() time.Time { return base.Add(61 * time.Second) }
	if resp := agentPost(t, h, "/api/v1/machines/specs", token, validSpecs, attacker); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("request after the window = %d", resp.StatusCode)
	}
}

func TestStreamDeliversReadyAndJob(t *testing.T) {
	h, token, machineID := machineHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	conn, _, err := dialStream(t, h, token)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	if message := readMessage(t, conn); !strings.Contains(message, "ready") {
		t.Fatalf("first message = %q", message)
	}
	h.createMachineRunner(t, 101, machineID)
	if message := readMessage(t, conn); !strings.Contains(message, "job") {
		t.Fatalf("job message = %q", message)
	}
}

func TestStreamConnectionLimits(t *testing.T) {
	t.Run("per machine", func(t *testing.T) {
		h, token, _ := machineHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
			singleUser(t, gh)
			cfg.Limits.MaxStreamsPerMachine = 1
		})
		conn, _, err := dialStream(t, h, token)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		readMessage(t, conn)
		second, resp, err := dialStream(t, h, token)
		if err == nil {
			second.Close(websocket.StatusNormalClosure, "")
			t.Fatal("second stream for the same machine was accepted")
		}
		if resp == nil || resp.StatusCode != http.StatusTooManyRequests {
			t.Fatalf("second stream status = %v", resp)
		}
	})

	t.Run("global", func(t *testing.T) {
		h, token, _ := machineHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
			singleUser(t, gh)
			cfg.Limits.MaxStreams = 1
			cfg.Limits.MaxStreamsPerMachine = 2
		})
		other, _ := h.createMachine(t, "second-box", "linux,x64")
		conn, _, err := dialStream(t, h, token)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		readMessage(t, conn)
		second, resp, err := dialStream(t, h, other)
		if err == nil {
			second.Close(websocket.StatusNormalClosure, "")
			t.Fatal("global stream limit was not enforced")
		}
		if resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("global limit status = %v", resp)
		}
	})
}

func TestStreamClosesOnServerClose(t *testing.T) {
	h, token, _ := machineHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	conn, _, err := dialStream(t, h, token)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	readMessage(t, conn)

	h.app.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, _, err := conn.Read(ctx); err == nil {
		t.Fatal("the stream survived server shutdown")
	}
}

func TestStreamRejectsOversizedMessages(t *testing.T) {
	h, token, _ := machineHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	conn, _, err := dialStream(t, h, token)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")
	readMessage(t, conn)

	writeCtx, cancelWrite := context.WithTimeout(context.Background(), 2*time.Second)
	_ = conn.Write(writeCtx, websocket.MessageText, bytes.Repeat([]byte("x"), 5000))
	cancelWrite()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, _, err := conn.Read(ctx); err == nil {
		t.Fatal("the server accepted an oversized message")
	}
	if resp, _ := h.get(t, "/healthz"); resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz after an oversized message = %d", resp.StatusCode)
	}
}

func TestAgentAttackSmoke(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		singleUser(t, gh)
		cfg.Limits.AuthFailuresPerMinute = 100000
		cfg.Limits.GlobalAuthFailuresPerMinute = 1000000
	})
	h.login(t, "alice-code")
	h.connect(t, "10")
	token, _ := h.createMachine(t, "smoke-box", "linux,x64")

	var unexpected atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if conn, _, err := dialStream(t, h, "forged-token"); err == nil {
				conn.Close(websocket.StatusNormalClosure, "")
				unexpected.Add(1)
			}
		}()
		go func() {
			defer wg.Done()
			req, err := http.NewRequest(http.MethodPost, h.server.URL+"/api/v1/machines/specs", strings.NewReader("{}"))
			if err != nil {
				unexpected.Add(1)
				return
			}
			req.Header.Set("Authorization", "Bearer forged-token")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				unexpected.Add(1)
				return
			}
			io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
			resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				unexpected.Add(1)
			}
		}()
	}
	wg.Wait()
	if unexpected.Load() != 0 {
		t.Fatalf("%d forged requests were not rejected", unexpected.Load())
	}
	if resp, _ := h.get(t, "/healthz"); resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz after the attack = %d", resp.StatusCode)
	}
	if resp := agentPost(t, h, "/api/v1/machines/telemetry", token, validTelemetry, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("valid telemetry after the attack = %d", resp.StatusCode)
	}
}

func TestAgentGroups(t *testing.T) {
	h, _, machineID := machineHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	csrf := h.cookie(t, csrfCookie)
	ctx := context.Background()

	resp, _ := h.postFormBody(t, "/groups", url.Values{"csrf": {csrf}, "name": {"builders"}})
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("create group = %d", resp.StatusCode)
	}
	resp, _ = h.postFormBody(t, "/groups", url.Values{"csrf": {csrf}, "name": {"builders"}})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("duplicate group = %d", resp.StatusCode)
	}
	user, err := h.store.UserByLogin(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	groups, err := h.store.AgentGroupsByUser(ctx, user.ID)
	if err != nil || len(groups) != 1 || groups[0].Name != "builders" || groups[0].Members != 0 {
		t.Fatalf("groups = %+v err = %v", groups, err)
	}
	groupID := groups[0].ID

	resp, _ = h.postFormBody(t, "/machines/"+strconv.FormatInt(machineID, 10)+"/group",
		url.Values{"csrf": {csrf}, "group_id": {strconv.FormatInt(groupID, 10)}})
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("assign group = %d", resp.StatusCode)
	}
	machines, err := h.store.MachinesByUser(ctx, user.ID)
	if err != nil || len(machines) != 1 || machines[0].GroupName != "builders" {
		t.Fatalf("machine group = %+v err = %v", machines, err)
	}
	if _, body := h.get(t, "/dashboard"); !strings.Contains(body, "1 agents") {
		t.Fatal("dashboard does not show the group member count")
	}

	resp, _ = h.postFormBody(t, "/machines/"+strconv.FormatInt(machineID, 10)+"/group",
		url.Values{"csrf": {"forged"}, "group_id": {strconv.FormatInt(groupID, 10)}})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("assign without csrf = %d", resp.StatusCode)
	}

	foreign, err := h.store.CreateAgentGroup(ctx, user.ID+1000, "elsewhere")
	if err != nil {
		t.Fatal(err)
	}
	resp, _ = h.postFormBody(t, "/machines/"+strconv.FormatInt(machineID, 10)+"/group",
		url.Values{"csrf": {csrf}, "group_id": {strconv.FormatInt(foreign.ID, 10)}})
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("assign a foreign group = %d", resp.StatusCode)
	}

	resp, _ = h.postFormBody(t, "/machines/"+strconv.FormatInt(machineID, 10)+"/group",
		url.Values{"csrf": {csrf}, "group_id": {"0"}})
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("clear group = %d", resp.StatusCode)
	}
	machines, err = h.store.MachinesByUser(ctx, user.ID)
	if err != nil || machines[0].GroupID != nil {
		t.Fatalf("group was not cleared: %+v err = %v", machines, err)
	}
}

func TestDashboardShowsOfflineAfterContactWindow(t *testing.T) {
	h, token, machineID := machineHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	ctx := context.Background()
	if _, err := h.store.TouchMachine(ctx, machineID, hashToken(token), time.Now().Add(-3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	_, body := h.get(t, "/dashboard")
	if !strings.Contains(body, "state-offline") {
		t.Fatal("a stale agent is not marked offline")
	}
	if _, err := h.store.TouchMachine(ctx, machineID, hashToken(token), time.Now()); err != nil {
		t.Fatal(err)
	}
	_, body = h.get(t, "/dashboard")
	if !strings.Contains(body, "state-online") {
		t.Fatal("a fresh agent is not marked online")
	}
}

func TestFleetLabelsOnDashboard(t *testing.T) {
	// Guard against a dashboard that renders labels from stale data.
	h, token, _ := machineHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	if resp := agentPost(t, h, "/api/v1/machines/specs", token, validSpecs, nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("specs = %d", resp.StatusCode)
	}
	_, body := h.get(t, "/dashboard")
	if !strings.Contains(body, fmt.Sprintf(">%s<", "x86")) {
		t.Fatal("the x86 label is missing")
	}
}

func TestEnrollShareTheAuthFailureBudget(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		singleUser(t, gh)
		cfg.Limits.AuthFailuresPerMinute = 2
	})
	for i := 0; i < 2; i++ {
		resp := agentPost(t, h, "/api/v1/enroll", "", `{"token":"bogus"}`, nil)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("enroll %d = %d", i+1, resp.StatusCode)
		}
	}
	if resp := agentPost(t, h, "/api/v1/enroll", "", `{"token":"bogus"}`, nil); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("third enroll = %d", resp.StatusCode)
	}
}
