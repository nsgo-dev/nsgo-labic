package server

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	agentpkg "github.com/nsgo-dev/nsgo-labic/internal/agent"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

type poolRunnerRecorder struct {
	mu        sync.Mutex
	configure int
	runs      int
}

type poolRecordingRunner struct {
	recorder *poolRunnerRecorder
	dir      string
}

func (r *poolRecordingRunner) Configure(context.Context, string, string, string) error {
	r.recorder.mu.Lock()
	defer r.recorder.mu.Unlock()
	r.recorder.configure++
	return nil
}

func (r *poolRecordingRunner) Run(ctx context.Context) error {
	r.recorder.mu.Lock()
	r.recorder.runs++
	run := r.recorder.runs
	r.recorder.mu.Unlock()
	diag := filepath.Join(r.dir, "_diag")
	if err := os.MkdirAll(diag, 0o755); err != nil {
		return err
	}
	logPath := filepath.Join(diag, fmt.Sprintf("Runner_%02d.log", run))
	body := "Running job: build\nJob build completed with result: Succeeded\n"
	if err := os.WriteFile(logPath, []byte(body), 0o644); err != nil {
		return err
	}
	<-ctx.Done()
	return nil
}

func waitAgentOnlineID(t *testing.T, h *harness) int64 {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		agents, _ := h.agentsAPI(t)
		if len(agents) == 1 && agents[0].Online {
			return agents[0].ID
		}
		if time.Now().After(deadline) {
			t.Fatalf("agent did not come online: %+v", agents)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func capacityPoolKey(repo string, labels []string) string {
	return poolKey(repo, labels)
}

func hostPlatformLabels() []string {
	// The host reports runtime.GOOS/GOARCH and the platform stores OS
	// lowercased and arch normalized (amd64 becomes x64).
	return []string{"self-hosted", strings.ToLower(runtime.GOOS), store.NormalizeArch(runtime.GOARCH), "labic-linux-x64"}
}

func TestHostAgentServesCapacityQueue(t *testing.T) {
	h := capacityHarness(t)
	recorder := &poolRunnerRecorder{}
	logs := &lockedBuffer{}
	host := &agentpkg.HostRunner{
		Client: &agentpkg.HostClient{
			BaseURL: h.server.URL,
			Labels:  []string{"labic-linux-x64"},
			MaxJobs: 1,
		},
		StateDir:      t.TempDir(),
		RegisterToken: h.createAgentToken(t),
		RunnerDir:     t.TempDir(),
		Labels:        []string{"labic-linux-x64"},
		MaxJobs:       1,
		Out:           io.Discard,
		Log:           slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		RunnerFactory: func(dir string) agentpkg.Runner {
			return &poolRecordingRunner{recorder: recorder, dir: dir}
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- host.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	})
	agentID := waitAgentOnlineID(t, h)

	labels := hostPlatformLabels()
	if resp, _ := h.postWebhook(t, "workflow_job", "capacity-host-1",
		webhookJob("queued", 9601, labels, "", "")); resp.StatusCode != 202 {
		t.Fatalf("queued = %d", resp.StatusCode)
	}
	runnerName := fmt.Sprintf("labic-%d-1", agentID)
	key := capacityPoolKey("acme/one", labels)
	waitAllocation(t, h, agentID, key, 1)
	deadline := time.Now().Add(3 * time.Second)
	for {
		recorder.mu.Lock()
		runs := recorder.runs
		recorder.mu.Unlock()
		if runs == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("runner did not start: logs=%s", logs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}

	job := jobByGitHubID(t, h, 1, 9601)
	if resp, _ := h.postWebhook(t, "workflow_job", "capacity-host-start",
		webhookJob("in_progress", 9601, nil, "", runnerName)); resp.StatusCode != 202 {
		t.Fatalf("in_progress = %d", resp.StatusCode)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		ledger, _ := h.store.JobLedger(context.Background(), job.ID)
		if len(ledger) >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job ledger = %+v, logs=%s", ledger, logs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if resp, _ := h.postWebhook(t, "workflow_job", "capacity-host-done",
		webhookJob("completed", 9601, nil, "success", runnerName)); resp.StatusCode != 202 {
		t.Fatalf("completed = %d", resp.StatusCode)
	}
	waitJobState(t, h, 1, job.ID, store.JobCompleted)
	waitAllocation(t, h, agentID, key, 0)

	recorder.mu.Lock()
	configures := recorder.configure
	runs := recorder.runs
	recorder.mu.Unlock()
	if configures != 1 || runs != 1 {
		t.Fatalf("configures=%d runs=%d", configures, runs)
	}
	if strings.Contains(logs.String(), "reg-acme/one") {
		t.Fatal("host log contains a registration token")
	}
}
