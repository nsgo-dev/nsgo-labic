package server

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func (h *harness) seedCredits(t *testing.T, credits int64) {
	t.Helper()
	if err := h.store.AddCredits(context.Background(), 1, credits, "", 0, 0, "test seed", nil); err != nil {
		t.Fatal(err)
	}
}

func (h *harness) addSystemMachine(t *testing.T, name, osName string) string {
	t.Helper()
	raw, err := randomToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.CreateSystemMachine(context.Background(), name, osName, osName, hashToken(raw)); err != nil {
		t.Fatal(err)
	}
	return raw
}

func (h *harness) createPlatformRunner(t *testing.T, osName, label string) *http.Response {
	t.Helper()
	resp, _ := h.postFormBody(t, "/runners", url.Values{
		"csrf":          {h.cookie(t, csrfCookie)},
		"repository_id": {"101"},
		"label":         {label},
		"machine_id":    {"platform:" + osName},
	})
	return resp
}

func TestPlatformRunnerBillsMinutes(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")
	h.connect(t, "10")
	h.seedCredits(t, 100)
	machineToken := h.addSystemMachine(t, "platform-linux-1", "linux")

	if resp := h.createPlatformRunner(t, "linux", "labic-linux-x64"); resp.StatusCode != http.StatusFound {
		t.Fatalf("create platform runner = %d", resp.StatusCode)
	}
	code, job := claimJob(t, h.server.URL, machineToken)
	if code != http.StatusOK {
		t.Fatalf("claim = %d", code)
	}
	if code := heartbeat(t, h.server.URL, job.RunnerID, job.AgentToken, "running"); code != http.StatusNoContent {
		t.Fatalf("running = %d", code)
	}
	if code := heartbeat(t, h.server.URL, job.RunnerID, job.AgentToken, "completed"); code != http.StatusNoContent {
		t.Fatalf("completed = %d", code)
	}

	balance, err := h.store.Balance(context.Background(), 1)
	if err != nil || balance != 99 {
		t.Fatalf("balance = %d %v, want 99", balance, err)
	}
	runner, err := h.store.RunnerByID(context.Background(), 1, job.RunnerID)
	if err != nil || runner.BilledMinutes != 1 || runner.BilledCredits != 1 {
		t.Fatalf("runner billing = %+v %v", runner, err)
	}
	entries, err := h.store.Ledger(context.Background(), 1, 10)
	if err != nil || len(entries) != 2 {
		t.Fatalf("ledger = %v %v", entries, err)
	}
	if entries[0].DeltaCredits != -1 || entries[0].CreditsPerMinute != 1 || entries[0].OS != "linux" {
		t.Fatalf("charge entry = %+v", entries[0])
	}
}

func TestPlatformRatesDifferByOS(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")
	h.connect(t, "10")
	h.seedCredits(t, 100)

	for _, osName := range []string{"linux", "windows", "macos"} {
		token := h.addSystemMachine(t, "platform-"+osName, osName)
		if resp := h.createPlatformRunner(t, osName, "labic-"+osName); resp.StatusCode != http.StatusFound {
			t.Fatalf("%s create = %d", osName, resp.StatusCode)
		}
		code, job := claimJob(t, h.server.URL, token)
		if code != http.StatusOK {
			t.Fatalf("%s claim = %d", osName, code)
		}
		heartbeat(t, h.server.URL, job.RunnerID, job.AgentToken, "running")
		heartbeat(t, h.server.URL, job.RunnerID, job.AgentToken, "completed")
	}

	balance, _ := h.store.Balance(context.Background(), 1)
	if balance != 100-1-2-6 {
		t.Fatalf("balance = %d, want %d", balance, 100-9)
	}
}

func TestBYOCRunnerIsNotCharged(t *testing.T) {
	h, token, machineID := machineHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.seedCredits(t, 50)
	h.createMachineRunner(t, 101, machineID)

	code, job := claimJob(t, h.server.URL, token)
	if code != http.StatusOK {
		t.Fatalf("claim = %d", code)
	}
	heartbeat(t, h.server.URL, job.RunnerID, job.AgentToken, "running")
	heartbeat(t, h.server.URL, job.RunnerID, job.AgentToken, "completed")

	balance, _ := h.store.Balance(context.Background(), 1)
	if balance != 50 {
		t.Fatalf("balance = %d, BYOC runner was charged", balance)
	}
	entries, _ := h.store.Ledger(context.Background(), 1, 10)
	if len(entries) != 1 {
		t.Fatalf("ledger = %v", entries)
	}
}

func TestPlatformRunnerNeedsCredits(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")
	h.connect(t, "10")
	h.addSystemMachine(t, "platform-linux-1", "linux")

	if resp := h.createPlatformRunner(t, "linux", "labic-linux-x64"); resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("no credits = %d", resp.StatusCode)
	}
}

func TestClaimBlockedWithoutCredits(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")
	h.connect(t, "10")
	h.seedCredits(t, 1)
	machineToken := h.addSystemMachine(t, "platform-linux-1", "linux")
	if resp := h.createPlatformRunner(t, "linux", "labic-linux-x64"); resp.StatusCode != http.StatusFound {
		t.Fatalf("create = %d", resp.StatusCode)
	}
	if err := h.store.AddCredits(context.Background(), 1, -1, "", 0, 0, "spend", nil); err != nil {
		t.Fatal(err)
	}
	if code, _ := claimJob(t, h.server.URL, machineToken); code != http.StatusPaymentRequired {
		t.Fatalf("claim without credits = %d", code)
	}
	machines, _ := h.store.MachinesByUser(context.Background(), 1)
	_ = machines
	runners, _ := h.store.RunnersByUser(context.Background(), 1)
	if len(runners) != 1 || runners[0].State != store.RunnerPending {
		t.Fatalf("runner after refused claim = %+v", runners)
	}
}

func TestSystemMachinesAreHidden(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")
	h.connect(t, "10")
	h.addSystemMachine(t, "secret-platform", "linux")

	resp, body := h.get(t, "/dashboard")
	if resp.StatusCode != http.StatusOK || bytes.Contains([]byte(body), []byte("secret-platform")) {
		t.Fatal("dashboard exposes a system machine")
	}
	machines, _ := h.store.MachinesByUser(context.Background(), 1)
	if len(machines) != 0 {
		t.Fatalf("user sees system machines: %+v", machines)
	}
	system, _ := h.store.SystemMachines(context.Background())
	if len(system) != 1 {
		t.Fatalf("system machines = %v", system)
	}
	form := url.Values{"csrf": {h.cookie(t, csrfCookie)}}
	resp, _ = h.postFormBody(t, "/machines/"+strconv.FormatInt(system[0].ID, 10)+"/revoke", form)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("user revoked a system machine: %d", resp.StatusCode)
	}
}
