package server

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// failingStore refuses some writes, as a database that goes away while a webhook is handled.
type failingStore struct {
	store.Store
	upsert, start, finish, charge, record error
}

func (b *failingStore) UpsertJob(ctx context.Context, job store.Job, now time.Time) (store.Job, error) {
	if b.upsert != nil {
		return store.Job{}, b.upsert
	}
	return b.Store.UpsertJob(ctx, job, now)
}

func (b *failingStore) StartJob(ctx context.Context, id int64, runner string, now time.Time) (store.Job, error) {
	if b.start != nil {
		return store.Job{}, b.start
	}
	return b.Store.StartJob(ctx, id, runner, now)
}

func (b *failingStore) FinishJob(ctx context.Context, id int64, state store.JobState, conclusion string, now time.Time) (store.Job, error) {
	if b.finish != nil {
		return store.Job{}, b.finish
	}
	return b.Store.FinishJob(ctx, id, state, conclusion, now)
}

func (b *failingStore) ChargeJobUsage(ctx context.Context, job, user, delta, minutes, rate int64, os string) (bool, error) {
	if b.charge != nil {
		return false, b.charge
	}
	return b.Store.ChargeJobUsage(ctx, job, user, delta, minutes, rate, os)
}

func (b *failingStore) InsertWebhookDelivery(ctx context.Context, id, event string, now time.Time) (bool, error) {
	if b.record != nil {
		return false, b.record
	}
	return b.Store.InsertWebhookDelivery(ctx, id, event, now)
}

func createdAt(at time.Time) func(map[string]any) {
	return func(payload map[string]any) {
		payload["workflow_job"].(map[string]any)["created_at"] = at.UTC().Format(time.RFC3339)
	}
}

func TestFailedWebhookWorksWhenItComesAgain(t *testing.T) {
	h := newMachineHarness(t, nil)
	broken, down := &failingStore{Store: h.store}, errors.New("the database is away")
	h.app.store = broken
	post := func(delivery, action, conclusion, runner string) int {
		t.Helper()
		resp, _ := h.postWebhook(t, "workflow_job", delivery, webhookJob(action, 501, []string{"labic-linux"}, conclusion, runner))
		return resp.StatusCode
	}
	// again sends one delivery twice, the first time while the store fails.
	again := func(failure *error, delivery, action, conclusion, runner string) {
		t.Helper()
		*failure = down
		if code := post(delivery, action, conclusion, runner); code != 500 {
			t.Fatalf("%s with a failing store = %d", action, code)
		}
		*failure = nil
		if code := post(delivery, action, conclusion, runner); code != 202 {
			t.Fatalf("%s again = %d", action, code)
		}
	}
	state := func() store.JobState { return jobByGitHubID(t, h.harness, 1, 501).State }

	again(&broken.upsert, "one", "queued", "", "")
	h.expect(t, "a queued event that came again", 1)
	machine := h.recent(t)[0].Name
	again(&broken.start, "two", "in_progress", "", machine)
	if state() != store.JobRunning {
		t.Fatalf("started job = %s", state())
	}
	again(&broken.finish, "three", "completed", "success", machine)
	if state() != store.JobCompleted {
		t.Fatalf("completed job = %s", state())
	}
	h.expectClean(t, "a completed job")

	// The process can end after the work and before the record.
	again(&broken.record, "four", "completed", "success", machine)
	if post("four", "completed", "failure", machine); state() != store.JobCompleted {
		t.Fatal("a delivery that worked was applied again")
	}
	h.expectClean(t, "the same event again")
}

func TestFailedChargeIsTriedAgain(t *testing.T) {
	h := capacityHarness(t)
	h.seedCredits(t, 100)
	operator, err := h.store.UpsertUser(context.Background(), 950, "operator", "Operator", "")
	if err != nil {
		t.Fatal(err)
	}
	agent := enrollPlatformAgent(t, h, operator.ID, []string{"labic-linux-x64"}, 1)
	broken := &failingStore{Store: h.store, charge: errors.New("the database is away")}
	h.app.store = broken
	labels := []string{"self-hosted", "linux"}
	h.postWebhook(t, "workflow_job", "one", webhookJob("queued", 501, labels, "", ""))
	job := jobByGitHubID(t, h, 1, 501)
	if err := h.store.SetJobAgent(context.Background(), job.ID, agent.AgentID); err != nil {
		t.Fatal(err)
	}
	h.postWebhook(t, "workflow_job", "two", webhookJob("in_progress", 501, labels, "", "runner"))
	for _, want := range []int{500, 202, 202} {
		if resp, _ := h.postWebhook(t, "workflow_job", "three", webhookJob("completed", 501, labels, "success", "runner")); resp.StatusCode != want {
			t.Fatalf("completed = %d instead of %d", resp.StatusCode, want)
		}
		broken.charge = nil
	}
	if job = jobByGitHubID(t, h, 1, 501); job.BilledMinutes != 1 || job.BilledCredits >= 0 {
		t.Fatalf("job = %+v", job)
	}
	if balance, _ := h.store.Balance(context.Background(), 1); balance != 100+job.BilledCredits {
		t.Fatalf("balance = %d after %d", balance, job.BilledCredits)
	}
}

func TestLateQueuedEventStartsNothingForAnEndedJob(t *testing.T) {
	for name, test := range map[string]struct {
		jobs   map[int64]githubclient.WorkflowJob
		err    error
		age    time.Duration
		code   int
		tries  int
		checks int
		state  store.JobState
	}{
		"completed": {jobs: map[int64]githubclient.WorkflowJob{501: {Status: "completed", Conclusion: "success", RunnerName: "elsewhere"}}, age: time.Hour, code: 202, checks: 1, state: store.JobCompleted},
		"cancelled": {jobs: map[int64]githubclient.WorkflowJob{501: {Status: "completed", Conclusion: "cancelled"}}, age: time.Hour, code: 202, checks: 1, state: store.JobCancelled},
		"running":   {jobs: map[int64]githubclient.WorkflowJob{501: {Status: "in_progress", RunnerName: "elsewhere"}}, age: time.Hour, code: 202, checks: 1, state: store.JobRunning},
		"deleted":   {age: time.Hour, code: 202, checks: 1, state: store.JobCancelled},
		"queued":    {jobs: map[int64]githubclient.WorkflowJob{501: {Status: "queued"}}, age: time.Hour, code: 202, checks: 1, tries: 1, state: store.JobPending},
		"unknown":   {err: errors.New("github is away"), age: time.Hour, code: 500, checks: 1},
		"new":       {err: errors.New("github is away"), age: 5 * time.Second, code: 202, tries: 1, state: store.JobPending},
	} {
		for kind, labels := range map[string][]string{"machine": {"labic-linux"}, "agent": {"self-hosted", "linux"}} {
			t.Run(name+" "+kind, func(t *testing.T) {
				h := newMachineHarness(t, nil)
				h.github.jobs, h.github.jobErr = test.jobs, test.err
				payload := webhookJob("queued", 501, labels, "", "")
				createdAt(h.clock.Add(-test.age))(payload)
				if resp, _ := h.postWebhook(t, "workflow_job", "late", payload); resp.StatusCode != test.code {
					t.Fatalf("webhook = %d", resp.StatusCode)
				}
				tries := test.tries
				if kind == "agent" {
					tries = 0
				}
				if len(h.compute.tries) != tries || h.github.jobChecks != test.checks {
					t.Fatalf("machines = %v, checks = %d", h.compute.tries, h.github.jobChecks)
				}
				job, err := h.store.JobByGitHubID(context.Background(), 501)
				if test.state == "" {
					if !errors.Is(err, store.ErrNotFound) {
						t.Fatalf("job = %+v, %v", job, err)
					}
				} else if err != nil || job.State != test.state {
					t.Fatalf("job = %+v, %v", job, err)
				}
			})
		}
	}
}

func TestEventsInTheWrongOrder(t *testing.T) {
	for kind, labels := range map[string][]string{"machine": {"labic-linux"}, "agent": {"self-hosted", "linux"}} {
		t.Run(kind, func(t *testing.T) {
			h := newMachineHarness(t, nil)
			state := func(job int64, want store.JobState) {
				t.Helper()
				if got := jobByGitHubID(t, h.harness, 1, job); got.State != want {
					t.Fatalf("job %d = %+v", job, got)
				}
			}
			// The job ran and ended before its first event came.
			h.event(t, "completed", 501, labels, "success", "elsewhere")
			h.event(t, "in_progress", 501, labels, "", "elsewhere")
			h.event(t, "queued", 501, labels, "", "")
			state(501, store.JobCompleted)
			h.event(t, "in_progress", 502, labels, "", "elsewhere")
			h.event(t, "queued", 502, labels, "", "")
			state(502, store.JobRunning)
			if len(h.compute.tries) != 0 {
				t.Fatalf("machines = %v", h.compute.tries)
			}
			if pending, _ := h.store.PendingJobs(context.Background(), 1); len(pending) != 0 {
				t.Fatalf("pending = %+v", pending)
			}
		})
	}
	h := newMachineHarness(t, nil)
	h.event(t, "completed", 503, []string{"labic-linux"}, "skipped", "")
	h.event(t, "completed", 504, []string{"ubuntu-latest"}, "success", "GitHub Actions 1")
	h.event(t, "completed", 505, []string{"labic-linux"}, "success", "elsewhere", inRepository("acme/unknown", 10))
	if jobs, _ := h.store.JobsByUser(context.Background(), 1, 10); len(jobs) != 0 {
		t.Fatalf("jobs that never waited here = %+v", jobs)
	}
	if ignored, _ := h.store.IgnoredJobsByUser(context.Background(), 1, 10); len(ignored) != 0 {
		t.Fatalf("ignored = %+v", ignored)
	}
}
