package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/logging"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	// launchesAtOnce is how many machines this process asks for at the same time, so a slow answer holds up only its own build.
	launchesAtOnce = 8
	// scheduleInterval is the safety net for what no event reports, such as a plan that an operator changed with the command line tool.
	scheduleInterval = 10 * time.Second
	// chooseTime is how long the database may take to choose a build.
	chooseTime = 30 * time.Second
)

// buildScheduler lets one goroutine at a time choose builds, and says how many machines are being asked for.
type buildScheduler struct {
	mu             sync.Mutex
	running, again bool
	launching      int
}

// scheduleBuilds starts the queued builds that have a free slot. Everything that frees a slot or adds a build calls it. A call while builds are being chosen makes the scheduler look again, so no event is lost.
func (s *Server) scheduleBuilds() {
	if s.launcher == nil || s.stopping.Load() {
		return
	}
	q := &s.scheduler
	q.mu.Lock()
	q.again = q.running
	start := !q.running
	q.running = true
	q.mu.Unlock()
	if !start {
		return
	}
	s.background(func() {
		for more := true; more; {
			s.guard("scheduler", s.startQueuedBuilds)
			q.mu.Lock()
			more = q.again
			q.again, q.running = false, more
			q.mu.Unlock()
		}
	})
}

// scheduleAt schedules builds when something that delays them is over.
func (s *Server) scheduleAt(at time.Time) {
	wait := at.Sub(s.now())
	if wait <= 0 {
		s.scheduleBuilds()
		return
	}
	time.AfterFunc(wait, s.scheduleBuilds)
}

// takeLaunch takes one of the places for launches. After a failed launch none starts for a while, and then a single one shows whether machines start again.
func (s *Server) takeLaunch() bool {
	if s.stopping.Load() || s.machines.waiting(buildLaunches, s.now()) {
		return false
	}
	failing := s.machines.failures(buildLaunches) > 0
	q := &s.scheduler
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.launching >= launchesAtOnce || failing && q.launching > 0 {
		return false
	}
	q.launching++
	return true
}

func (s *Server) endLaunch() {
	q := &s.scheduler
	q.mu.Lock()
	defer q.mu.Unlock()
	q.launching--
}

// startQueuedBuilds chooses builds one after another and asks for each machine in the background. The store decides whose turn it is, so two processes on one database never start the same build.
func (s *Server) startQueuedBuilds() {
	ctx := context.Background()
	loading, cancel := context.WithTimeout(ctx, chooseTime)
	defer cancel()
	held, err := s.heldBuilds(loading, store.OSLinux, store.PoolPlatform, 0)
	if err != nil {
		slog.Error("load builds that wait to sign failed", "error", err)
		return
	}
	for s.takeLaunch() {
		build, token, plan, err := s.chooseBuild(ctx, held)
		if err != nil {
			if !errors.Is(err, store.ErrNotFound) {
				slog.Error("start queued build failed", "error", err)
			}
			return
		}
		s.background(func() {
			// Its place is free for the next build, also after a panic.
			defer s.scheduleBuilds()
			defer s.endLaunch()
			s.launchBuild(logging.WithBuild(ctx, build.ID), build, token, plan)
		})
	}
}

// chooseBuild takes the build whose turn it is from the queue. The error is store.ErrNotFound when none may start. The place that takeLaunch took is free again unless it returns a build.
func (s *Server) chooseBuild(ctx context.Context, held []int64) (build store.Build, token string, plan plans.Plan, err error) {
	chosen := false
	defer func() {
		if !chosen {
			s.endLaunch()
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, chooseTime)
	defer cancel()
	if token, err = randomToken(); err != nil {
		return store.Build{}, "", plans.Plan{}, err
	}
	used := map[int64]plans.Plan{}
	build, err = s.store.LaunchNextBuild(ctx, 0, store.Launch{
		TokenHash: hashToken(token), RunnerSuffix: randomSuffix(4), Held: held,
		LimitsOf: func(w store.Workspace) store.LaunchLimits {
			used[w.ID] = runningPlan(w)
			return s.launchLimits(w)
		},
	}, s.now())
	chosen = err == nil
	return build, token, used[build.WorkspaceID], err
}

// launchLimits are what the machines of the platform and the plan allow the builds of a workspace.
func (s *Server) launchLimits(w store.Workspace) store.LaunchLimits {
	plan := runningPlan(w)
	return store.LaunchLimits{Paid: plan.Paid(), Workspace: plan.Concurrency, Platform: s.machinesFor(plan), Budget: s.budgetFor(plan)}
}

// queueWait says what a queued build waits for that nothing holds back. It is empty when the scheduler starts it now.
func (s *Server) queueWait(ctx context.Context, workspace store.Workspace, build store.Build) (string, error) {
	turn, err := s.queueLines().turn(ctx, workspace, build)
	if err != nil {
		return "", err
	}
	busy := "All build machines for this target are busy."
	if build.Pool == store.PoolSelf {
		busy = "No build host of this workspace is free."
	}
	switch turn.waits {
	case waitsForRetry:
		return fmt.Sprintf("The build machine did not start. The next try is at %s (UTC).", turn.retry.UTC().Format("15:04")), nil
	case waitsForPlan:
		return fmt.Sprintf("This build waits until another one ends. The plan runs %s at the same time.", count(turn.limit, "build", "builds")), nil
	case waitsForProvider:
		return "No new build machine can start at the moment. NSGo Cloud tries again within a few minutes.", nil
	case waitsForMachine:
		if turn.ahead == 0 {
			return busy + " This build is next.", nil
		}
		return fmt.Sprintf("%s %s before this one.", busy, count(turn.ahead, "build starts", "builds start")), nil
	}
	return "", nil
}

// The reasons that a queued build waits for its turn.
const (
	waitsForNothing = iota
	// waitsForRetry is a build whose machine did not start, until the time in retry.
	waitsForRetry
	// waitsForPlan is a build of a workspace that runs as many as its plan allows, which limit has.
	waitsForPlan
	// waitsForProvider is a build while no new machine can start.
	waitsForProvider
	// waitsForMachine is a build with ahead others before it.
	waitsForMachine
)

type queueTurn struct {
	waits, limit, ahead int
	retry               time.Time
}

// queueLines are the queues that the builds of one page wait in. Each is loaded once.
type queueLines struct {
	server *Server
	loaded map[string]*queueLine
}

type queueLine struct {
	store.BuildQueue
	held      []int64
	heldKnown bool
}

func (s *Server) queueLines() *queueLines {
	return &queueLines{server: s, loaded: map[string]*queueLine{}}
}

// turn says when the scheduler gives a machine to a queued build that nothing holds back.
func (q *queueLines) turn(ctx context.Context, workspace store.Workspace, build store.Build) (queueTurn, error) {
	s := q.server
	now := s.now()
	if build.NotBefore != nil && build.NotBefore.After(now) {
		return queueTurn{waits: waitsForRetry, retry: *build.NotBefore}, nil
	}
	only := int64(0)
	if build.Pool == store.PoolSelf {
		only = build.WorkspaceID
	}
	key := fmt.Sprint(build.HostOS, build.Pool, only)
	queue := q.loaded[key]
	if queue == nil {
		waiting, err := s.store.BuildQueue(ctx, build.HostOS, build.Pool, only)
		if err != nil {
			return queueTurn{}, err
		}
		queue = &queueLine{BuildQueue: waiting}
		q.loaded[key] = queue
	}
	at := slices.IndexFunc(queue.Workspaces, func(w store.WaitingWorkspace) bool { return w.ID == build.WorkspaceID })
	if at < 0 {
		return queueTurn{}, nil // It started in the meantime.
	}
	limits := s.launchLimits(workspace)
	if queue.Workspaces[at].Running >= limits.Workspace {
		return queueTurn{waits: waitsForPlan, limit: limits.Workspace}, nil
	}
	launched := s.launcher != nil && build.Pool == store.PoolPlatform && build.HostOS == store.OSLinux
	if launched && s.machines.waiting(buildLaunches, now) {
		return queueTurn{waits: waitsForProvider}, nil
	}
	if launched && queue.Machines < limits.Platform {
		return queueTurn{}, nil
	}
	if !queue.heldKnown {
		held, err := s.heldIn(ctx, queue.BuildQueue)
		if err != nil {
			return queueTurn{}, err
		}
		queue.held, queue.heldKnown = held, true
	}
	return queueTurn{waits: waitsForMachine, ahead: queue.Ahead(build.ID, queue.held, s.launchLimits)}, nil
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
