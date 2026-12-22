package server

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const reservationTestLabels = "self-hosted,linux,labic-linux-x64"

func reservationRepo(t *testing.T, h *harness) store.Repository {
	t.Helper()
	repos, err := h.store.RepositoriesByUser(context.Background(), 1)
	if err != nil || len(repos) == 0 {
		t.Fatalf("repos = %+v err = %v", repos, err)
	}
	return repos[0]
}

// createReservationJob inserts a job directly to set up scheduler states
// without going through webhooks.
func createReservationJob(t *testing.T, h *harness, githubID int64, state store.JobState, agentID *int64) store.Job {
	t.Helper()
	ctx := context.Background()
	repo := reservationRepo(t, h)
	now := h.app.now()
	job, err := h.store.UpsertJob(ctx, store.Job{
		GitHubJobID: githubID, RunID: githubID - 1, UserID: 1, RepositoryID: repo.ID,
		InstallationGitHubID: 10, WorkflowName: "CI", JobName: "build",
		Labels: reservationTestLabels,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if state == store.JobPending {
		if agentID != nil {
			if err := h.store.SetJobAgent(ctx, job.ID, *agentID); err != nil {
				t.Fatal(err)
			}
		}
		return job
	}
	if agentID == nil {
		t.Fatal("non-pending job needs an agent")
	}
	if _, ok, err := h.store.AcceptJob(ctx, job.ID, *agentID, now); err != nil || !ok {
		t.Fatalf("accept job %d = %v err = %v", githubID, ok, err)
	}
	if state == store.JobRunning {
		if _, err := h.store.StartJob(ctx, githubID, "labic-runner", now); err != nil {
			t.Fatal(err)
		}
	}
	return job
}

func reservationKey() string {
	return poolKey("acme/one", []string{"self-hosted", "linux", "labic-linux-x64"})
}

func TestPlatformCapacityReservesInFlightCredits(t *testing.T) {
	h := capacityHarness(t)
	ctx := context.Background()
	h.seedCredits(t, 3)
	operator, err := h.store.UpsertUser(ctx, 910, "operator", "Operator", "")
	if err != nil {
		t.Fatal(err)
	}
	agent := enrollPlatformAgent(t, h, operator.ID, []string{"labic-linux-x64"}, 4)
	conn, _, err := h.dialAgent(t, agent.AgentToken)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.CloseNow()

	agentID := agent.AgentID
	createReservationJob(t, h, 7101, store.JobAccepted, &agentID)
	for i := int64(0); i < 3; i++ {
		createReservationJob(t, h, 7111+i, store.JobPending, nil)
	}
	reserved, err := h.store.ReservedPlatformCredits(ctx, 1, h.cfg.RateForOS)
	if err != nil || reserved != 1 {
		t.Fatalf("reserved = %d err = %v", reserved, err)
	}
	h.app.scheduleUserJobs(1)
	req := readCapacityRequest(t, conn)
	if req.Repository != "acme/one" || req.Desired != 2 {
		t.Fatalf("capacity request = %+v, want 2 slots after one reserved minute", req)
	}
	key := reservationKey()
	waitAllocation(t, h, agent.AgentID, key, 2)

	// Acknowledging and rescheduling must not spend the same credits again.
	sendAgentMessage(t, conn, "capacity.accepted", capacityAckPayload{
		Repository: req.Repository, Labels: req.Labels, Count: req.Desired,
	})
	h.app.scheduleUserJobs(1)
	waitAllocation(t, h, agent.AgentID, key, 2)
}

func TestPlatformCapacityBlockedWhenReservationConsumesBalance(t *testing.T) {
	h := capacityHarness(t)
	ctx := context.Background()
	h.seedCredits(t, 1)
	operator, err := h.store.UpsertUser(ctx, 911, "operator", "Operator", "")
	if err != nil {
		t.Fatal(err)
	}
	agent := enrollPlatformAgent(t, h, operator.ID, []string{"labic-linux-x64"}, 1)
	conn, _, err := h.dialAgent(t, agent.AgentToken)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.CloseNow()

	agentID := agent.AgentID
	createReservationJob(t, h, 7121, store.JobRunning, &agentID)
	createReservationJob(t, h, 7122, store.JobPending, nil)
	h.app.scheduleUserJobs(1)

	time.Sleep(50 * time.Millisecond)
	if h.app.allocationFor(agent.AgentID, reservationKey()) {
		t.Fatal("platform agent received capacity while its full balance was reserved")
	}
	reserved, err := h.store.ReservedPlatformCredits(ctx, 1, h.cfg.RateForOS)
	if err != nil || reserved != 1 {
		t.Fatalf("reserved = %d err = %v", reserved, err)
	}
}

func TestPlatformCapacitySharesAvailableBalanceAcrossAgents(t *testing.T) {
	h := capacityHarness(t)
	ctx := context.Background()
	h.seedCredits(t, 2)
	operator, err := h.store.UpsertUser(ctx, 912, "operator", "Operator", "")
	if err != nil {
		t.Fatal(err)
	}
	first := enrollPlatformAgent(t, h, operator.ID, []string{"labic-linux-x64"}, 2)
	second := enrollPlatformAgent(t, h, operator.ID, []string{"labic-linux-x64"}, 2)
	conn1, _, err := h.dialAgent(t, first.AgentToken)
	if err != nil {
		t.Fatalf("dial first: %v", err)
	}
	defer conn1.CloseNow()
	conn2, _, err := h.dialAgent(t, second.AgentToken)
	if err != nil {
		t.Fatalf("dial second: %v", err)
	}
	defer conn2.CloseNow()

	for i := int64(0); i < 4; i++ {
		createReservationJob(t, h, 7131+i, store.JobPending, nil)
	}
	h.app.scheduleUserJobs(1)
	req := readCapacityRequest(t, conn1)
	if req.Desired != 2 {
		t.Fatalf("first agent capacity = %+v, want 2", req)
	}
	key := reservationKey()
	waitAllocation(t, h, first.AgentID, key, 2)
	h.app.jobMu.Lock()
	secondAllocation := h.app.allocations[second.AgentID][key]
	h.app.jobMu.Unlock()
	if secondAllocation != 0 {
		t.Fatalf("second agent got %d slots from the same balance", secondAllocation)
	}
	// Rescheduling after an acknowledgement still cannot allocate more slots.
	sendAgentMessage(t, conn1, "capacity.accepted", capacityAckPayload{
		Repository: req.Repository, Labels: req.Labels, Count: req.Desired,
	})
	h.app.scheduleUserJobs(1)
	waitAllocation(t, h, first.AgentID, key, 2)
	h.app.jobMu.Lock()
	secondAllocation = h.app.allocations[second.AgentID][key]
	h.app.jobMu.Unlock()
	if secondAllocation != 0 {
		t.Fatalf("second agent got %d slots after reschedule", secondAllocation)
	}
}

func TestFreeAgentsIgnorePlatformCreditReservation(t *testing.T) {
	h := capacityHarness(t)
	ctx := context.Background()
	operator, err := h.store.UpsertUser(ctx, 913, "operator", "Operator", "")
	if err != nil {
		t.Fatal(err)
	}
	platform := enrollPlatformAgent(t, h, operator.ID, []string{"labic-linux-x64"}, 1)
	userAgent := h.enrollPoolAgent(t, []string{"labic-linux-x64"}, 1)
	cloudToken := "cloud-agent-token"
	cloudAgent, err := h.store.CreateAgent(ctx, store.Agent{
		UserID: 1, Name: "cloud-box", Labels: "labic-linux-x64",
		MaxJobs: 1, OS: "linux", Arch: "amd64", Source: "cloud",
	}, hashToken(cloudToken))
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{platform.AgentToken, userAgent.AgentToken, cloudToken} {
		conn, _, err := h.dialAgent(t, token)
		if err != nil {
			t.Fatalf("dial %s: %v", token, err)
		}
		defer conn.CloseNow()
	}

	for i := int64(0); i < 3; i++ {
		createReservationJob(t, h, 7141+i, store.JobPending, nil)
	}
	h.app.scheduleUserJobs(1)
	key := reservationKey()
	waitAllocation(t, h, userAgent.AgentID, key, 1)
	waitAllocation(t, h, cloudAgent.ID, key, 1)
	h.app.jobMu.Lock()
	platformAllocation := h.app.allocations[platform.AgentID][key]
	h.app.jobMu.Unlock()
	if platformAllocation != 0 {
		t.Fatalf("platform agent got %d slots without credits", platformAllocation)
	}
}

func TestPlatformReservationReleasedAfterJobSettlement(t *testing.T) {
	h := capacityHarness(t)
	ctx := context.Background()
	h.seedCredits(t, 3)
	operator, err := h.store.UpsertUser(ctx, 914, "operator", "Operator", "")
	if err != nil {
		t.Fatal(err)
	}
	agent := enrollPlatformAgent(t, h, operator.ID, []string{"labic-linux-x64"}, 2)
	conn, _, err := h.dialAgent(t, agent.AgentToken)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.CloseNow()

	agentID := agent.AgentID
	createReservationJob(t, h, 7151, store.JobRunning, &agentID)
	createReservationJob(t, h, 7152, store.JobPending, nil)
	h.app.scheduleUserJobs(1)
	req := readCapacityRequest(t, conn)
	if req.Desired != 1 {
		t.Fatalf("initial capacity = %+v, want 1", req)
	}
	key := reservationKey()
	waitAllocation(t, h, agent.AgentID, key, 1)

	finished := webhookJob("completed", 7151, nil, "success", "")
	finished["workflow_job"].(map[string]any)["completed_at"] = h.app.now().Format(time.RFC3339)
	if resp, body := h.postWebhook(t, "workflow_job", "reservation-finish", finished); resp.StatusCode != 202 {
		t.Fatalf("completed webhook = %d: %s", resp.StatusCode, body)
	}
	balance, err := h.store.Balance(ctx, 1)
	if err != nil || balance != 2 {
		t.Fatalf("balance after settlement = %d err = %v, want 2", balance, err)
	}
	reserved, err := h.store.ReservedPlatformCredits(ctx, 1, h.cfg.RateForOS)
	if err != nil || reserved != 0 {
		t.Fatalf("reserved after settlement = %d err = %v", reserved, err)
	}

	createReservationJob(t, h, 7153, store.JobPending, nil)
	h.app.scheduleUserJobs(1)
	req = readCapacityRequest(t, conn)
	if req.Desired != 2 {
		t.Fatalf("capacity after settlement = %+v, want 2", req)
	}
	waitAllocation(t, h, agent.AgentID, key, 2)
}

// pausedStore holds the first read of the queue until resume is closed.
type pausedStore struct {
	store.Store
	paused       atomic.Bool
	read, resume chan struct{}
}

func (p *pausedStore) PendingJobs(ctx context.Context, userID int64) ([]store.Job, error) {
	jobs, err := p.Store.PendingJobs(ctx, userID)
	if p.paused.CompareAndSwap(false, true) {
		close(p.read)
		<-p.resume
	}
	return jobs, err
}

// A scheduling pass that read an older queue must not take back capacity that a
// newer pass gave.
func TestSchedulingPassesTakeTurns(t *testing.T) {
	h := capacityHarness(t)
	agent := h.enrollPoolAgent(t, []string{"labic-linux-x64"}, 2)
	conn, _, err := h.dialAgent(t, agent.AgentToken)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	createReservationJob(t, h, 7161, store.JobPending, nil)
	h.app.scheduleUserJobs(1)
	waitAllocation(t, h, agent.AgentID, reservationKey(), 1)

	paused := &pausedStore{Store: h.app.store, read: make(chan struct{}), resume: make(chan struct{})}
	older, newer := make(chan struct{}), make(chan struct{})
	h.app.scheduleMu.Lock()
	h.app.store = paused
	h.app.scheduleMu.Unlock()
	go func() {
		defer close(older)
		h.app.scheduleUserJobs(1)
	}()
	<-paused.read
	createReservationJob(t, h, 7162, store.JobPending, nil)
	go func() {
		defer close(newer)
		h.app.scheduleUserJobs(1)
	}()
	// Without turns, the newer pass would finish here.
	select {
	case <-newer:
	case <-time.After(200 * time.Millisecond):
	}
	close(paused.resume)
	<-older
	<-newer
	h.app.jobMu.Lock()
	got := h.app.allocations[agent.AgentID][reservationKey()]
	h.app.jobMu.Unlock()
	if got != 2 {
		t.Fatalf("allocation = %d, want 2", got)
	}
}
