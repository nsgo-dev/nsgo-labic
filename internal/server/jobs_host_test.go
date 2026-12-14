package server

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	agentpkg "github.com/nsgo-dev/nsgo-labic/internal/agent"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

type runnerRecorder struct {
	mu             sync.Mutex
	configureCalls int
	runCalls       int
}

type recordingRunner struct {
	recorder *runnerRecorder
	dir      string
}

func (r *recordingRunner) Configure(context.Context, string, string, string) error {
	r.recorder.mu.Lock()
	defer r.recorder.mu.Unlock()
	r.recorder.configureCalls++
	return nil
}

func (r *recordingRunner) Run(ctx context.Context) error {
	r.recorder.mu.Lock()
	r.recorder.runCalls++
	run := r.recorder.runCalls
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

func waitAgentOnline(t *testing.T, h *harness) int64 {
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

func waitJobLedgerEvent(t *testing.T, h *harness, userID, jobID int64, event string) store.Job {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		jobs, err := h.store.JobsByUser(context.Background(), userID, 50)
		if err != nil {
			t.Fatal(err)
		}
		for _, job := range jobs {
			if job.ID == jobID && job.LastLedger == event {
				return job
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %d never reported ledger %q", jobID, event)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestHostAgentExecutesQueuedJobsAndReusesRunner(t *testing.T) {
	h := jobHarness(t)
	recorder := &runnerRecorder{}
	stateDir := t.TempDir()
	runnerDir := t.TempDir()
	logs := &lockedBuffer{}
	host := &agentpkg.HostRunner{
		Client: &agentpkg.HostClient{
			BaseURL: h.server.URL,
			Labels:  []string{"labic-linux-x64"},
			MaxJobs: 1,
		},
		StateDir:        stateDir,
		RegisterToken:   h.createAgentToken(t),
		RunnerDir:       runnerDir,
		Labels:          []string{"labic-linux-x64"},
		MaxJobs:         1,
		JobPoll:         20 * time.Millisecond,
		JobStartTimeout: 3 * time.Second,
		Out:             io.Discard,
		Log:             slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		RunnerFactory: func(dir string) agentpkg.Runner {
			return &recordingRunner{recorder: recorder, dir: dir}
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

	agentID := waitAgentOnline(t, h)

	postJob := func(jobID int64, delivery string) int64 {
		if resp, _ := h.postWebhook(t, "workflow_job", delivery,
			webhookJob("queued", jobID, []string{"self-hosted", "darwin", "arm64", "labic-linux-x64"}, "", "")); resp.StatusCode != 202 {
			t.Fatalf("queued %d = %d", jobID, resp.StatusCode)
		}
		deadline := time.Now().Add(5 * time.Second)
		for {
			jobs, _ := h.store.JobsByUser(context.Background(), 1, 50)
			for _, job := range jobs {
				if job.GitHubJobID == jobID {
					return job.ID
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("job %d was not stored", jobID)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	firstID := postJob(9201, "host-job-1")
	first := waitJobLedgerEvent(t, h, 1, firstID, "finished")
	if first.RunnerName == "" {
		t.Fatalf("first job has no runner: %+v", first)
	}
	if first.AgentID == nil || *first.AgentID != agentID {
		t.Fatalf("first job agent = %+v, agent %d", first.AgentID, agentID)
	}
	if resp, _ := h.postWebhook(t, "workflow_job", "host-start-1",
		webhookJob("in_progress", 9201, nil, "", first.RunnerName)); resp.StatusCode != 202 {
		t.Fatalf("in_progress = %d", resp.StatusCode)
	}
	if resp, _ := h.postWebhook(t, "workflow_job", "host-done-1",
		webhookJob("completed", 9201, nil, "success", first.RunnerName)); resp.StatusCode != 202 {
		t.Fatalf("completed = %d", resp.StatusCode)
	}
	waitJobState(t, h, 1, firstID, store.JobCompleted)

	secondID := postJob(9202, "host-job-2")
	second := waitJobLedgerEvent(t, h, 1, secondID, "finished")
	if second.RunnerName != first.RunnerName {
		t.Fatalf("runner changed: %q vs %q", second.RunnerName, first.RunnerName)
	}
	if resp, _ := h.postWebhook(t, "workflow_job", "host-done-2",
		webhookJob("completed", 9202, nil, "success", second.RunnerName)); resp.StatusCode != 202 {
		t.Fatalf("completed second = %d", resp.StatusCode)
	}
	waitJobState(t, h, 1, secondID, store.JobCompleted)

	recorder.mu.Lock()
	configureCalls := recorder.configureCalls
	runCalls := recorder.runCalls
	recorder.mu.Unlock()
	if configureCalls != 1 {
		t.Fatalf("runner configured %d times, want 1", configureCalls)
	}
	if runCalls != 2 {
		t.Fatalf("runner started %d times, want 2", runCalls)
	}

	ledger, err := h.store.JobLedger(context.Background(), firstID)
	if err != nil || len(ledger) != 4 {
		t.Fatalf("first ledger = %+v %v", ledger, err)
	}
	events := map[string]bool{}
	for _, entry := range ledger {
		events[entry.Event] = true
	}
	for _, want := range []string{"accepted", "prepared", "started", "finished"} {
		if !events[want] {
			t.Fatalf("ledger is missing %q: %+v", want, ledger)
		}
	}
	logText := logs.String()
	if strings.Contains(logText, "reg-acme/one") {
		t.Fatal("host log contains the registration token")
	}
}
