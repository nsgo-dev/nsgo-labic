package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type capacityRunner struct {
	mu        sync.Mutex
	configure int
	runs      int
	dir       string
}

func (r *capacityRunner) Configure(context.Context, string, string, string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.configure++
	return nil
}

func (r *capacityRunner) Run(ctx context.Context) error {
	r.mu.Lock()
	r.runs++
	r.mu.Unlock()
	<-ctx.Done()
	return nil
}

func TestRunnerJobLogMarkers(t *testing.T) {
	started, ok := runnerJobStarted("2026-01-01T00:00:00Z Running job: build")
	if !ok || started != "build" {
		t.Fatalf("started = %q %v", started, ok)
	}
	if _, ok := runnerJobStarted("no job line"); ok {
		t.Fatal("plain line matched a job start")
	}
	for line, want := range map[string]string{
		"Job build completed with result: Succeeded": "success",
		"Job build completed with result: Failed":    "failed",
		"Job build completed with result: Cancelled": "cancelled",
	} {
		result, ok := runnerJobFinished(line)
		if !ok || result != want {
			t.Fatalf("%q = %q %v", line, result, ok)
		}
	}
	if _, ok := runnerJobFinished("Job build started"); ok {
		t.Fatal("start line matched a completion")
	}
}

func TestHostRunnerCapacityStartsAndReusesSlots(t *testing.T) {
	prepares := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/agents/runners/prepare":
			prepares++
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(RunnerPrepare{
				Repository: "acme/one", RepositoryURL: "https://github.com/acme/one",
				Labels: []string{"self-hosted"}, RegistrationToken: "token-" + r.URL.Path,
			})
		case "/api/v1/agents/runners/events", "/api/v1/agents/runners/jobs":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	recorder := &capacityRunner{dir: t.TempDir()}
	host := &HostRunner{
		Client:     &HostClient{BaseURL: server.URL},
		StateDir:   t.TempDir(),
		RunnerDir:  recorder.dir,
		MaxJobs:    2,
		agentToken: "agent-token",
		RunnerFactory: func(string) Runner {
			return recorder
		},
	}
	if err := host.initJobPool(7); err != nil {
		t.Fatal(err)
	}
	defer host.stopAllSlots()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ack := host.applyCapacity(ctx, CapacityRequest{
		Repository: "acme/one", Labels: []string{"self-hosted"}, Desired: 2,
	})
	if ack.Count != 2 || len(ack.Runners) != 2 {
		t.Fatalf("ack = %+v", ack)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		recorder.mu.Lock()
		runs := recorder.runs
		configures := recorder.configure
		recorder.mu.Unlock()
		if runs == 2 && configures == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("runs=%d configures=%d", runs, configures)
		}
		time.Sleep(10 * time.Millisecond)
	}

	ack = host.applyCapacity(ctx, CapacityRequest{
		Repository: "acme/one", Labels: []string{"self-hosted"}, Desired: 0,
	})
	if ack.Count != 0 {
		t.Fatalf("scale down ack = %+v", ack)
	}
	ack = host.applyCapacity(ctx, CapacityRequest{
		Repository: "acme/one", Labels: []string{"self-hosted"}, Desired: 2,
	})
	if ack.Count != 2 {
		t.Fatalf("scale up ack = %+v", ack)
	}
	recorder.mu.Lock()
	configured := recorder.configure
	recorder.mu.Unlock()
	if configured != 2 {
		t.Fatalf("runner configured %d times, want 2", configured)
	}
	if prepares != 2 {
		t.Fatalf("prepare calls = %d, want 2", prepares)
	}
}

func TestHostRunnerCapacityRejectsUnservedLabels(t *testing.T) {
	host := &HostRunner{
		StateDir:  t.TempDir(),
		RunnerDir: t.TempDir(),
		MaxJobs:   1,
		Labels:    []string{"labic-linux-x64"},
	}
	if err := host.initJobPool(7); err != nil {
		t.Fatal(err)
	}
	ack := host.applyCapacity(context.Background(), CapacityRequest{
		Repository: "acme/one", Labels: []string{"self-hosted", "gpu"}, Desired: 1,
	})
	if ack.Count != 0 || ack.Reason == "" {
		t.Fatalf("unserved labels = %+v", ack)
	}
}

func TestHostRunnerCapacityWithoutRunnerDir(t *testing.T) {
	host := &HostRunner{StateDir: t.TempDir(), MaxJobs: 1}
	if err := host.initJobPool(7); err != nil {
		t.Fatal(err)
	}
	ack := host.applyCapacity(context.Background(), CapacityRequest{
		Repository: "acme/one", Labels: []string{"self-hosted"}, Desired: 1,
	})
	if ack.Count != 0 || ack.Reason == "" {
		t.Fatalf("missing runner dir = %+v", ack)
	}
}

func TestReadRunnerLogLinesResetsForNewFile(t *testing.T) {
	dir := t.TempDir()
	diag := filepath.Join(dir, "_diag")
	if err := os.MkdirAll(diag, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(diag, "Runner_01.log"), []byte("first\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var offset int64
	var partial, current string
	lines := readRunnerLogLines(dir, &offset, &partial, &current)
	if len(lines) != 1 || lines[0] != "first" {
		t.Fatalf("first lines = %+v", lines)
	}
	if err := os.WriteFile(filepath.Join(diag, "Runner_02.log"), []byte("second\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lines = readRunnerLogLines(dir, &offset, &partial, &current)
	if len(lines) != 1 || lines[0] != "second" {
		t.Fatalf("second lines = %+v", lines)
	}
}

func TestRunnerLogCursorSkipsPreviousCompletion(t *testing.T) {
	dir := t.TempDir()
	diag := filepath.Join(dir, "_diag")
	if err := os.MkdirAll(diag, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(diag, "Runner_01.log")
	old := "Running job: old\nJob old completed with result: Succeeded\n"
	if err := os.WriteFile(logPath, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	host := &HostRunner{}
	cursor := host.runnerLogCursor(dir)
	appendText := "Running job: build\nJob build completed with result: Failed\n"
	handle, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := handle.WriteString(appendText); err != nil {
		t.Fatal(err)
	}
	handle.Close()
	lines := readRunnerLogLines(dir, &cursor.offset, &cursor.partial, &cursor.path)
	if len(lines) != 2 || lines[0] != "Running job: build" || lines[1] != "Job build completed with result: Failed" {
		t.Fatalf("new lines = %+v", lines)
	}
}

func TestRunnerSlotStatePersists(t *testing.T) {
	stateDir := t.TempDir()
	runnerDir := t.TempDir()
	first := &HostRunner{StateDir: stateDir, RunnerDir: runnerDir, MaxJobs: 1, agentToken: "x", Client: &HostClient{}}
	if err := first.initJobPool(7); err != nil {
		t.Fatal(err)
	}
	first.slotsMu.Lock()
	slot := first.jobSlots[0]
	slot.Key = poolKeyAgent("acme/one", []string{"self-hosted"})
	slot.Repository = "acme/one"
	slot.Labels = []string{"self-hosted"}
	if err := first.saveSlotsLocked(); err != nil {
		t.Fatal(err)
	}
	first.slotsMu.Unlock()

	second := &HostRunner{StateDir: stateDir, RunnerDir: runnerDir, MaxJobs: 1}
	if err := second.initJobPool(7); err != nil {
		t.Fatal(err)
	}
	if second.jobSlots[0].Key != "acme/one|self-hosted" || second.jobSlots[0].Name != "labic-7-1" {
		t.Fatalf("slot = %+v", second.jobSlots[0])
	}
}

func TestRunnerSlotStateReadsLegacyKey(t *testing.T) {
	stateDir := t.TempDir()
	body := `{"slots":[{"index":0,"name":"labic-7-1","key":"acme/one|self-hosted,linux","configured":true}]}`
	if err := os.WriteFile(filepath.Join(stateDir, "runner_slots.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	host := &HostRunner{StateDir: stateDir, RunnerDir: t.TempDir(), MaxJobs: 1}
	if err := host.initJobPool(7); err != nil {
		t.Fatal(err)
	}
	slot := host.jobSlots[0]
	if slot.Repository != "acme/one" || len(slot.Labels) != 2 || slot.Labels[0] != "self-hosted" {
		t.Fatalf("legacy slot = %+v", slot)
	}
}

func TestNormalizeLabels(t *testing.T) {
	labels := normalizeLabels([]string{"Self Hosted", "self-hosted", "UBUNTU.24.04"})
	if len(labels) != 2 || labels[0] != "self-hosted" || labels[1] != "ubuntu-24-04" {
		t.Fatalf("labels = %+v", labels)
	}
}
