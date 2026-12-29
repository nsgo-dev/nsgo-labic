package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// fakeHook is GitHub's list of the deliveries to the App's webhook.
type fakeHook struct {
	// deliveries has the newest first.
	deliveries []githubclient.WebhookDelivery
	// send delivers an event again and returns the answer.
	send     func(guid string) int
	now      func() time.Time
	listErr  error
	sendErrs map[string]error
	lists    atomic.Int64
	asked    []string
}

func (f *fakeHook) WebhookDeliveries(_ context.Context, since time.Time, pages int) ([]githubclient.WebhookDelivery, error) {
	f.lists.Add(1)
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := []githubclient.WebhookDelivery{}
	for _, delivery := range f.deliveries {
		if !delivery.DeliveredAt.Before(since) && len(out) < pages*100 {
			out = append(out, delivery)
		}
	}
	return out, nil
}

func (f *fakeHook) RedeliverWebhook(_ context.Context, id int64) error {
	index := slices.IndexFunc(f.deliveries, func(d githubclient.WebhookDelivery) bool { return d.ID == id })
	if index < 0 {
		return githubclient.ErrGone
	}
	guid := f.deliveries[index].GUID
	f.asked = append(f.asked, guid)
	if err := f.sendErrs[guid]; err != nil {
		return err
	}
	f.add(guid, f.deliveries[index].Event, f.now(), f.send(guid))
	f.deliveries[0].Redelivery = true
	return nil
}

// add lists the first attempt for an event.
func (f *fakeHook) add(guid, event string, at time.Time, code int) {
	delivery := githubclient.WebhookDelivery{ID: int64(len(f.deliveries) + 1), GUID: guid, DeliveredAt: at, StatusCode: code, Event: event}
	f.deliveries = append([]githubclient.WebhookDelivery{delivery}, f.deliveries...)
}

func (h *machineHarness) hook(send func(guid string) int) *fakeHook {
	h.github.fakeHook.send, h.github.fakeHook.now = send, func() time.Time { return h.clock }
	return &h.github.fakeHook
}

func (h *machineHarness) redeliver(t *testing.T, want int) {
	t.Helper()
	if sent, err := h.app.RedeliverWebhooks(context.Background()); err != nil || sent != want {
		t.Fatalf("asked for %d deliveries instead of %d: %v", sent, want, err)
	}
}

// TestEventsOfAPauseComeAgain loses all events of three jobs while the control plane is replaced.
func TestEventsOfAPauseComeAgain(t *testing.T) {
	h := newMachineHarness(t, nil)
	machine, agent := []string{"labic-linux"}, []string{"self-hosted", "linux"}
	payloads := map[string]map[string]any{
		"queued-501":    webhookJob("queued", 501, machine, "", ""),
		"queued-502":    webhookJob("queued", 502, agent, "", ""),
		"queued-503":    webhookJob("queued", 503, machine, "", ""),
		"completed-503": webhookJob("completed", 503, machine, "cancelled", ""),
	}
	hook := h.hook(func(guid string) int {
		resp, _ := h.postWebhook(t, "workflow_job", guid, payloads[guid])
		return resp.StatusCode
	})
	for _, guid := range []string{"queued-501", "queued-502", "queued-503", "completed-503"} {
		createdAt(h.clock)(payloads[guid])
		hook.add(guid, "workflow_job", h.clock, 502)
	}
	h.github.jobs = map[int64]githubclient.WorkflowJob{501: {Status: "queued"}, 502: {Status: "queued"}, 503: {Status: "completed", Conclusion: "cancelled"}}

	h.clock = h.clock.Add(2 * time.Minute)
	h.redeliver(t, 4)
	h.expect(t, "after the pause", 1)
	if h.github.repositories[0] != "10:acme/one" || len(h.compute.tries) != 1 {
		t.Fatalf("machines = %v for %v", h.compute.tries, h.github.repositories)
	}
	for job, want := range map[int64]store.JobState{501: store.JobPending, 502: store.JobPending, 503: store.JobCancelled} {
		if got := jobByGitHubID(t, h.harness, 1, job); got.State != want {
			t.Errorf("job %d = %s instead of %s", job, got.State, want)
		}
	}
	h.clock = h.clock.Add(time.Hour)
	h.redeliver(t, 0)
}

func TestOnlyLostJobEventsComeAgain(t *testing.T) {
	h := newMachineHarness(t, nil)
	hook := h.hook(func(string) int { return 202 })
	old, recent := h.clock.Add(-time.Hour), h.clock.Add(-10*time.Second)
	hook.add("too old", "workflow_job", h.clock.Add(-7*time.Hour), 502)
	hook.add("first is too old", "workflow_job", h.clock.Add(-7*time.Hour), 502)
	hook.add("first is too old", "workflow_job", old, 502)
	hook.deliveries[0].Redelivery = true
	hook.add("worked", "workflow_job", old, 202)
	hook.add("worked later", "workflow_job", old, 500)
	hook.add("worked later", "workflow_job", old, 202)
	hook.deliveries[0].Redelivery = true
	hook.add("push", "push", old, 502)
	hook.add("just now", "workflow_job", recent, 502)
	hook.add("refused", "workflow_job", old, 500)
	hook.add("no answer", "workflow_job", old, 0)
	h.redeliver(t, 2)
	if !slices.Equal(hook.asked, []string{"no answer", "refused"}) {
		t.Fatalf("asked for %v", hook.asked)
	}
}

func TestRedeliveriesAreLimited(t *testing.T) {
	t.Run("for one event", func(t *testing.T) {
		for _, listed := range []bool{true, false} {
			for _, restart := range []bool{true, false} {
				if !listed && restart {
					continue
				}
				h := newMachineHarness(t, nil)
				hook := h.hook(func(string) int { return 500 })
				hook.add("broken", "workflow_job", h.clock, 500)
				start := h.clock
				for ; h.clock.Sub(start) < 12*time.Hour; h.clock = h.clock.Add(time.Minute) {
					if restart {
						// What GitHub lists must be enough.
						h.app.redeliveries = redeliveries{}
					}
					if _, err := h.app.RedeliverWebhooks(context.Background()); err != nil {
						t.Fatal(err)
					}
					if !listed {
						hook.deliveries = hook.deliveries[len(hook.deliveries)-1:]
					}
					if h.clock.Sub(start) == 10*time.Minute && len(hook.asked) != 3 {
						t.Fatalf("%d attempts in ten minutes", len(hook.asked))
					}
				}
				if len(hook.asked) != redeliveryAttempts {
					t.Errorf("listed %v, restart %v: %d attempts", listed, restart, len(hook.asked))
				}
			}
		}
	})
	t.Run("in one pass", func(t *testing.T) {
		h := newMachineHarness(t, nil)
		hook := h.hook(func(string) int { return 202 })
		for i := range redeliveriesPerPass + 5 {
			hook.add(fmt.Sprint("event ", i), "workflow_job", h.clock.Add(-time.Hour), 502)
		}
		h.redeliver(t, redeliveriesPerPass)
		h.redeliver(t, 5)
		h.redeliver(t, 0)
	})
}

func TestRedeliveryWaitsWhenGitHubRefuses(t *testing.T) {
	h := newMachineHarness(t, nil)
	hook := h.hook(func(string) int { return 202 })
	pass := func(after time.Duration, lists int64, asked int, fails bool) {
		t.Helper()
		h.clock = h.clock.Add(after)
		if _, err := h.app.RedeliverWebhooks(context.Background()); (err != nil) != fails {
			t.Fatalf("pass = %v", err)
		}
		if hook.lists.Load() != lists || len(hook.asked) != asked {
			t.Fatalf("%d lists and %d attempts", hook.lists.Load(), len(hook.asked))
		}
	}
	for _, guid := range []string{"a", "b", "c"} {
		hook.add(guid, "workflow_job", h.clock.Add(-time.Hour), 502)
	}
	refused := errors.New("github /app/hook/deliveries: 403 Forbidden")
	hook.listErr = refused
	pass(0, 1, 0, true)
	pass(30*time.Second, 1, 0, false)
	pass(30*time.Second, 2, 0, true)
	pass(time.Minute, 2, 0, false)
	hook.listErr = nil
	// A refusal ends the pass, but a delivery that GitHub cannot send does not hold the others.
	hook.sendErrs = map[string]error{"c": githubclient.ErrGone, "b": refused}
	pass(time.Minute, 3, 2, true)
	pass(3*time.Minute, 3, 2, false)
	delete(hook.sendErrs, "b")
	pass(time.Minute, 4, 5, false)
	if !slices.Equal(hook.asked, []string{"c", "b", "c", "b", "a"}) {
		t.Fatalf("asked for %v", hook.asked)
	}
}

func TestMaintenanceRedeliversWebhooks(t *testing.T) {
	for _, secret := range []string{"", "whsec"} {
		h := capacityHarness(t)
		h.app.cfg.GitHub.WebhookSecret = secret
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			h.app.RunMaintenance(ctx, time.Millisecond)
		}()
		for deadline := time.Now().Add(100 * time.Millisecond); h.github.lists.Load() == 0 && time.Now().Before(deadline); {
			time.Sleep(time.Millisecond)
		}
		cancel()
		<-done
		if asked := h.github.lists.Load() > 0; asked != (secret != "") {
			t.Errorf("webhook secret %q: asked github = %v", secret, asked)
		}
	}
}
