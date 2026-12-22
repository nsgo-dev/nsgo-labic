package agent

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type rebalanceRecorder struct {
	mu          sync.Mutex
	prepares    []string
	removes     []string
	configures  []string
	removeFail  bool
	prepareRepo string
}

func (rec *rebalanceRecorder) serve(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/agents/runners/prepare", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Repository string `json:"repository"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		rec.mu.Lock()
		rec.prepares = append(rec.prepares, req.Repository)
		rec.prepareRepo = req.Repository
		rec.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(RunnerPrepare{
			Repository: req.Repository, RepositoryURL: "https://github.com/" + req.Repository,
			RegistrationToken: "reg-" + req.Repository,
		})
	})
	mux.HandleFunc("POST /api/v1/agents/runners/remove", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			RunnerName string `json:"runner_name"`
			Repository string `json:"repository"`
			Reason     string `json:"reason"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		rec.mu.Lock()
		fail := rec.removeFail
		rec.removes = append(rec.removes, req.Repository+":"+req.RunnerName+":"+req.Reason)
		rec.mu.Unlock()
		if fail {
			http.Error(w, "github unavailable", http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	for _, path := range []string{"/api/v1/agents/runners/events", "/api/v1/agents/runners/jobs", "/api/v1/agents/runners/logs"} {
		mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusNoContent)
		})
	}
	return httptest.NewServer(mux)
}

func (r *rebalanceRecorder) snapshot() (prepares, removes, configures []string, removeFail bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.prepares...), append([]string(nil), r.removes...), append([]string(nil), r.configures...), r.removeFail
}

type rebalanceRunner struct {
	recorder *rebalanceRecorder
}

func (r *rebalanceRunner) Configure(_ context.Context, repositoryURL, _, labels string) error {
	r.recorder.mu.Lock()
	r.recorder.configures = append(r.recorder.configures, repositoryURL)
	r.recorder.mu.Unlock()
	return nil
}

func (r *rebalanceRunner) Run(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

func newRebalanceHost(t *testing.T, recorder *rebalanceRecorder, cooldown time.Duration) (*HostRunner, *httptest.Server, context.Context) {
	t.Helper()
	server := recorder.serve(t)
	host := &HostRunner{
		Client:         &HostClient{BaseURL: server.URL},
		StateDir:       t.TempDir(),
		RunnerDir:      t.TempDir(),
		MaxJobs:        1,
		JobPoll:        10 * time.Millisecond,
		RebindCooldown: cooldown,
		Log:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		RunnerFactory:  func(string) Runner { return &rebalanceRunner{recorder: recorder} },
	}
	host.agentToken = "agent-token"
	if err := host.initJobPool(7); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	host.runCtx = ctx
	t.Cleanup(func() {
		cancel()
		host.stopAllSlots()
		server.Close()
	})
	return host, server, ctx
}

func waitSlot(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("slot condition not reached")
}

func TestSlotRebalancesToWaitingPool(t *testing.T) {
	recorder := &rebalanceRecorder{}
	host, _, ctx := newRebalanceHost(t, recorder, time.Hour)
	slot := host.jobSlots[0]

	labels := []string{"self-hosted"}
	ack := host.applyCapacity(ctx, CapacityRequest{Repository: "acme/one", Labels: labels, Desired: 1})
	if ack.Count != 1 {
		t.Fatalf("first capacity = %+v", ack)
	}
	waitSlot(t, func() bool { return slotRunning(slot) })
	slot.mu.Lock()
	configured := slot.Configured
	slot.mu.Unlock()
	if !configured {
		t.Fatal("slot was not configured on first bind")
	}

	if ack := host.applyCapacity(ctx, CapacityRequest{Repository: "acme/one", Labels: labels, Desired: 0}); ack.Count != 0 {
		t.Fatalf("stop capacity = %+v", ack)
	}
	waitSlot(t, func() bool { return !slotRunning(slot) })

	// The idle slot moves to the waiting pool: removal first, then configure.
	ack = host.applyCapacity(ctx, CapacityRequest{Repository: "acme/two", Labels: labels, Desired: 1})
	if ack.Count != 1 || len(ack.Runners) != 1 {
		t.Fatalf("rebalanced capacity = %+v", ack)
	}
	waitSlot(t, func() bool { return slotRunning(slot) })
	_, removes, configures, _ := recorder.snapshot()
	if len(removes) != 1 || removes[0] != "acme/one:labic-7-1:rebalance" {
		t.Fatalf("removes = %+v", removes)
	}
	if len(configures) != 2 || !strings.Contains(configures[1], "acme/two") {
		t.Fatalf("configures = %+v", configures)
	}
	host.slotsMu.Lock()
	key := slot.Key
	repository := slot.Repository
	host.slotsMu.Unlock()
	if key != poolKeyAgent("acme/two", labels) || repository != "acme/two" {
		t.Fatalf("slot binding = %q %q", key, repository)
	}

	// Stop it and try to move to a third pool inside the cooldown window.
	host.applyCapacity(ctx, CapacityRequest{Repository: "acme/two", Labels: labels, Desired: 0})
	waitSlot(t, func() bool { return !slotRunning(slot) })
	ack = host.applyCapacity(ctx, CapacityRequest{Repository: "acme/three", Labels: labels, Desired: 1})
	if ack.Count != 0 {
		t.Fatalf("cooldown did not block rebind: %+v", ack)
	}
	_, removes, _, _ = recorder.snapshot()
	if len(removes) != 1 {
		t.Fatalf("remove happened during cooldown: %+v", removes)
	}
	// Age the last move past the cooldown instead of sleeping, so a slow machine
	// cannot expire it early.
	host.slotsMu.Lock()
	slot.lastRebind = slot.lastRebind.Add(-2 * time.Hour)
	host.slotsMu.Unlock()
	ack = host.applyCapacity(ctx, CapacityRequest{Repository: "acme/three", Labels: labels, Desired: 1})
	if ack.Count != 1 {
		t.Fatalf("rebind after cooldown = %+v", ack)
	}
	_, removes, _, _ = recorder.snapshot()
	if len(removes) != 2 || removes[1] != "acme/two:labic-7-1:rebalance" {
		t.Fatalf("second remove = %+v", removes)
	}
}

func TestSlotRebindWaitsForRunningJob(t *testing.T) {
	recorder := &rebalanceRecorder{}
	host, _, ctx := newRebalanceHost(t, recorder, time.Minute)
	slot := host.jobSlots[0]
	labels := []string{"self-hosted"}
	host.applyCapacity(ctx, CapacityRequest{Repository: "acme/one", Labels: labels, Desired: 1})
	waitSlot(t, func() bool { return slotRunning(slot) })
	slot.mu.Lock()
	slot.jobActive = true
	slot.mu.Unlock()

	// Reducing to zero while a job is active keeps the runner until the job ends.
	host.applyCapacity(ctx, CapacityRequest{Repository: "acme/one", Labels: labels, Desired: 0})
	ack := host.applyCapacity(ctx, CapacityRequest{Repository: "acme/two", Labels: labels, Desired: 1})
	if ack.Count != 0 {
		t.Fatalf("active job slot moved: %+v", ack)
	}
	if _, removes, _, _ := recorder.snapshot(); len(removes) != 0 {
		t.Fatalf("removed while a job was active: %+v", removes)
	}
	// After the job ends and the runner stops, the slot can move.
	slot.mu.Lock()
	slot.jobActive = false
	slot.mu.Unlock()
	host.stopSlot(slot, true)
	waitSlot(t, func() bool { return !slotRunning(slot) })
	ack = host.applyCapacity(ctx, CapacityRequest{Repository: "acme/two", Labels: labels, Desired: 1})
	if ack.Count != 1 {
		t.Fatalf("rebind after job = %+v", ack)
	}
}

func TestSlotRebindFailureKeepsOldBinding(t *testing.T) {
	recorder := &rebalanceRecorder{removeFail: true}
	host, _, ctx := newRebalanceHost(t, recorder, time.Minute)
	slot := host.jobSlots[0]
	labels := []string{"self-hosted"}
	host.applyCapacity(ctx, CapacityRequest{Repository: "acme/one", Labels: labels, Desired: 1})
	waitSlot(t, func() bool { return slotRunning(slot) })
	host.applyCapacity(ctx, CapacityRequest{Repository: "acme/one", Labels: labels, Desired: 0})
	waitSlot(t, func() bool { return !slotRunning(slot) })

	ack := host.applyCapacity(ctx, CapacityRequest{Repository: "acme/two", Labels: labels, Desired: 1})
	if ack.Count != 0 {
		t.Fatalf("failed rebind counted capacity: %+v", ack)
	}
	host.slotsMu.Lock()
	key, repository, configured := slot.Key, slot.Repository, slot.Configured
	host.slotsMu.Unlock()
	if key != poolKeyAgent("acme/one", labels) || repository != "acme/one" || !configured {
		t.Fatalf("binding changed on failure: %q %q %v", key, repository, configured)
	}
	// A second request during the failure backoff does not retry immediately.
	host.applyCapacity(ctx, CapacityRequest{Repository: "acme/two", Labels: labels, Desired: 1})
	if _, removes, _, _ := recorder.snapshot(); len(removes) != 1 {
		t.Fatalf("retried during backoff: %+v", removes)
	}
}
