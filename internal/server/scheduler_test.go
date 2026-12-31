package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/buildhost"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/launcher"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// slowCloud is a launcher whose calls take as long as a test wants. A nil function answers at once.
type slowCloud struct {
	fakeLauncher
	launch  func(ctx context.Context, req launcher.Request) error
	destroy func(ctx context.Context, name string) error

	times map[string]time.Time
}

func (c *slowCloud) Launch(ctx context.Context, req launcher.Request) error {
	c.mu.Lock()
	launch := c.launch
	c.mu.Unlock()
	if launch != nil {
		if err := launch(ctx, req); err != nil {
			return err
		}
	}
	c.mu.Lock()
	c.times[req.RunnerID] = time.Now()
	c.mu.Unlock()
	return c.fakeLauncher.Launch(ctx, req)
}

func (c *slowCloud) Destroy(ctx context.Context, name, zone string) (bool, error) {
	if c.destroy != nil {
		if err := c.destroy(ctx, name); err != nil {
			return false, err
		}
	}
	return c.fakeLauncher.Destroy(ctx, name, zone)
}

func hang(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

// schedulerCase runs the loops of a server in the time of a synctest bubble.
type schedulerCase struct {
	*apiHarness
	*testing.T
	cloud *slowCloud
}

// schedule runs a test in a bubble. The loops start with it, and it begins a few seconds later, so that no pass is due at the moment that it looks at.
func schedule(t *testing.T, machines int, before func(*schedulerCase), test func(*schedulerCase)) {
	t.Helper()
	h := newAPIHarness(t, func(b *config.Builds) { b.MaxRunners = machines })
	synctest.Test(t, func(t *testing.T) {
		c := &schedulerCase{apiHarness: h, T: t, cloud: &slowCloud{times: map[string]time.Time{}}}
		h.clock = time.Now()
		h.app.now, h.app.started, h.app.launcher, h.app.background = time.Now, time.Now(), c.cloud, h.app.inGoroutine
		if before != nil {
			before(c)
		}
		ctx, stop := context.WithCancel(t.Context())
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			h.app.RunBuilds(ctx)
		}()
		time.Sleep(3*time.Second + 300*time.Millisecond)
		test(c)
		stop()
		<-stopped
		h.app.StopLaunches()
		// Whatever still hangs has a limit.
		idle, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()
		if !h.app.WaitIdle(idle) {
			t.Error("work in the background does not end")
		}
	})
}

// add queues builds of a workspace without telling the scheduler.
func (c *schedulerCase) add(w store.Workspace, builds int) []store.Build {
	c.Helper()
	team, out := c.team, []store.Build{}
	defer func() { c.team = team }()
	c.team = w
	c.clock = time.Now()
	for range builds {
		out = append(out, c.newBuild(c.T))
	}
	return out
}

func (c *schedulerCase) queue(w store.Workspace, builds int) []store.Build {
	c.Helper()
	out := c.add(w, builds)
	c.app.scheduleBuilds()
	return out
}

func (c *schedulerCase) build(b store.Build) store.Build {
	c.Helper()
	build, err := c.store.BuildByID(c.Context(), b.WorkspaceID, b.ID)
	c.must(c.T, err)
	return build
}

// startsWithin fails unless a build has a machine after that time.
func (c *schedulerCase) startsWithin(what string, b store.Build, limit time.Duration) {
	c.Helper()
	for began := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		build := c.build(b)
		c.cloud.mu.Lock()
		_, started := c.cloud.times[build.RunnerID]
		c.cloud.mu.Unlock()
		if started {
			return
		}
		if time.Since(began) > limit {
			c.Fatalf("%s: build %d is %s after %s", what, b.ID, build.Status, limit)
		}
	}
}

func TestFreedSlotStartsAnotherWorkspace(t *testing.T) {
	schedule(t, 1, nil, func(c *schedulerCase) {
		other := c.newTeam(c.T, "Other")
		first := c.queue(c.team, 3)
		c.startsWithin("the first build", first[0], time.Second)
		waiting := c.queue(other, 1)[0]
		time.Sleep(4 * time.Second)
		if got := c.build(waiting); got.Status != store.BuildQueued {
			c.Fatalf("a build started on the only machine: %+v", got)
		}
		if !c.app.endBuild(c.Context(), first[0].ID, store.BuildFailed, "") {
			c.Fatal("the build did not end")
		}
		c.startsWithin("the build of the other workspace", waiting, time.Second)
		if got := c.build(first[1]); got.Status != store.BuildQueued {
			c.Fatalf("the workspace with more builds went first: %+v", got)
		}
		// A cancelled build frees its place as well.
		if _, err := c.app.cancelBuild(c.Context(), c.alice, apiID(waiting.ID)); err != nil {
			c.Fatal(err)
		}
		c.startsWithin("the next build", first[1], time.Second)
	})
}

func TestHangingDeleteDelaysNoLaunch(t *testing.T) {
	schedule(t, 7, func(c *schedulerCase) {
		c.cloud.destroy = func(ctx context.Context, _ string) error { return hang(ctx) }
	}, func(c *schedulerCase) {
		// The plan has a free place as soon as its build ends, and not when the machine is gone.
		c.must(c.T, c.store.SetWorkspacePlan(c.Context(), c.team.ID, ""))
		single := c.queue(c.team, 2)
		c.startsWithin("the only build of the plan", single[0], time.Second)
		c.app.endBuild(c.Context(), single[0].ID, store.BuildFailed, "")
		c.startsWithin("the next build of the plan", single[1], time.Second)
		c.app.endBuild(c.Context(), single[1].ID, store.BuildFailed, "")
		c.must(c.T, c.store.SetWorkspacePlan(c.Context(), c.team.ID, "enterprise"))

		ended := c.queue(c.team, 3)
		for _, b := range ended {
			c.startsWithin("a build", b, time.Second)
			c.app.endBuild(c.Context(), b.ID, store.BuildFailed, "")
		}
		// Every pass has begun to delete them again by now.
		time.Sleep(time.Minute)
		c.startsWithin("a new build", c.queue(c.team, 1)[0], time.Second)
		time.Sleep(10 * time.Minute)
		c.startsWithin("a build after ten minutes", c.queue(c.team, 1)[0], time.Second)
	})
}

// TestHangingDeletesDelayNoOther has more machines that hang than a pass has time for one after another.
func TestHangingDeletesDelayNoOther(t *testing.T) {
	schedule(t, 20, nil, func(c *schedulerCase) {
		builds := c.queue(c.team, 5)
		last, tries := builds[4], 0
		for _, b := range builds {
			c.startsWithin("a build", b, time.Second)
		}
		var mu sync.Mutex
		c.cloud.destroy = func(ctx context.Context, name string) error {
			if name != c.build(last).RunnerID {
				return hang(ctx)
			}
			mu.Lock()
			defer mu.Unlock()
			if tries++; tries == 1 {
				return errors.New("503 Service Unavailable")
			}
			return nil
		}
		for _, b := range builds {
			c.app.endBuild(c.Context(), b.ID, store.BuildFailed, "")
		}
		time.Sleep(2 * time.Minute)
		if machine, err := c.store.BuildMachine(c.Context(), c.build(last).RunnerID); err != nil || machine.DeletedAt == nil {
			c.Fatalf("machine = %+v, %v", machine, err)
		}
	})
}

func TestHangingLaunchDelaysNoOther(t *testing.T) {
	schedule(t, 20, nil, func(c *schedulerCase) {
		slow := c.add(c.team, 1)[0]
		c.cloud.launch = func(ctx context.Context, req launcher.Request) error {
			if strings.HasPrefix(req.RunnerID, fmt.Sprintf("labic-build-%d-", slow.ID)) {
				return hang(ctx)
			}
			return nil
		}
		c.app.scheduleBuilds()
		time.Sleep(time.Second)
		c.startsWithin("another build", c.queue(c.team, 1)[0], time.Second)
		if got := c.build(slow); got.Status != store.BuildLaunching {
			c.Fatalf("the slow build is %s", got.Status)
		}
		// Its launch ends at its limit, and the next one works.
		c.cloud.mu.Lock()
		c.cloud.launch = nil
		c.cloud.mu.Unlock()
		c.startsWithin("the slow build", slow, buildLaunchTime+2*time.Minute)
	})
}

// slowDatabase hangs in the queries of single passes.
type slowDatabase struct {
	store.Store
	mu   sync.Mutex
	hang bool
	// panics and choices are how many checks and choices of a build panic.
	panics, choices int
}

func (d *slowDatabase) is(what func() bool) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return what()
}

func (d *slowDatabase) ExpiredBuildArtifacts(ctx context.Context, now time.Time) ([]store.BuildArtifact, error) {
	if d.is(func() bool { return d.hang }) {
		return nil, hang(ctx)
	}
	return d.Store.ExpiredBuildArtifacts(ctx, now)
}

func (d *slowDatabase) UnneededBuildMachines(ctx context.Context) ([]store.BuildMachine, error) {
	if d.is(func() bool { return d.hang }) {
		return nil, hang(ctx)
	}
	return d.Store.UnneededBuildMachines(ctx)
}

func (d *slowDatabase) OpenBuilds(ctx context.Context) ([]store.Build, error) {
	if d.is(func() bool { d.panics--; return d.panics >= 0 }) {
		panic("broken build")
	}
	return d.Store.OpenBuilds(ctx)
}

func (d *slowDatabase) LaunchNextBuild(ctx context.Context, workspaceID int64, l store.Launch, now time.Time) (store.Build, error) {
	if d.is(func() bool { d.choices--; return d.choices >= 0 }) {
		panic("broken queue")
	}
	return d.Store.LaunchNextBuild(ctx, workspaceID, l, now)
}

func TestHangingPassDelaysNoOther(t *testing.T) {
	schedule(t, 20, func(c *schedulerCase) {
		c.app.store = &slowDatabase{Store: c.store, hang: true}
	}, func(c *schedulerCase) {
		lost := c.queue(c.team, 1)[0]
		c.startsWithin("a build", lost, time.Second)
		time.Sleep(buildLaunchTimeout + 3*time.Minute)
		c.startsWithin("a build beside passes that hang", c.queue(c.team, 1)[0], time.Second)
		if got := c.build(lost); got.LaunchAttempts != 1 {
			c.Fatalf("the check did not notice the lost machine: %+v", got)
		}
	})
}

func TestPanicStopsNoLoop(t *testing.T) {
	schedule(t, 20, func(c *schedulerCase) {
		c.app.store = &slowDatabase{Store: c.store, panics: 1}
	}, func(c *schedulerCase) {
		var once sync.Once
		c.cloud.launch = func(context.Context, launcher.Request) error {
			once.Do(func() { panic("broken launcher") })
			return nil
		}
		broken := c.queue(c.team, 1)[0]
		time.Sleep(time.Second)
		c.startsWithin("the build after a panic", c.queue(c.team, 1)[0], time.Second)
		// The first check panics, and a later one gives the build another machine.
		time.Sleep(buildLaunchTimeout + 4*time.Minute)
		c.startsWithin("the build whose launch panicked", broken, time.Second)
		for work, want := range map[string]float64{"background": 1, "check": 1} {
			if got := testutil.ToFloat64(c.app.metrics.panics.WithLabelValues(work)); got != want {
				c.Errorf("%s panicked %v times, want %v", work, got, want)
			}
		}
		if failed, ok := testutil.ToFloat64(c.app.metrics.passes.WithLabelValues("check", "failed")), testutil.ToFloat64(c.app.metrics.passes.WithLabelValues("check", "ok")); failed != 1 || ok < 10 {
			c.Errorf("the check failed %v times and worked %v times", failed, ok)
		}
	})
}

// TestPanicInChoiceKeepsPlaces counts the places for launches, which a panic must not use up.
func TestPanicInChoiceKeepsPlaces(t *testing.T) {
	schedule(t, 20, func(c *schedulerCase) {
		c.app.store = &slowDatabase{Store: c.store, choices: launchesAtOnce + 1}
	}, func(c *schedulerCase) {
		c.startsWithin("a build after the panics", c.queue(c.team, 1)[0], (launchesAtOnce+2)*scheduleInterval)
	})
}

// TestFailedLaunchesProbe keeps a broken cloud from getting a request for every build at once.
func TestFailedLaunchesProbe(t *testing.T) {
	// A machine whose launch failed keeps its place for some minutes, because it may still appear.
	schedule(t, 40, nil, func(c *schedulerCase) {
		var mu sync.Mutex
		asked, broken := 0, true
		c.cloud.launch = func(context.Context, launcher.Request) error {
			time.Sleep(100 * time.Millisecond)
			mu.Lock()
			defer mu.Unlock()
			asked++
			if broken {
				return errors.New("no quota")
			}
			return nil
		}
		count := func() int {
			mu.Lock()
			defer mu.Unlock()
			n := asked
			asked = 0
			return n
		}
		builds := c.queue(c.team, 12)
		time.Sleep(time.Second)
		if n := count(); n != launchesAtOnce {
			c.Fatalf("%d launches at first, want %d", n, launchesAtOnce)
		}
		time.Sleep(30 * time.Second)
		if n := count(); n != 0 {
			c.Fatalf("%d launches right after a failure", n)
		}
		time.Sleep(30 * time.Second)
		if n := count(); n != 1 {
			c.Fatalf("%d launches as the next try, want 1", n)
		}
		if reason, err := c.app.waitReason(c.Context(), c.build(builds[0])); err != nil || !strings.HasPrefix(reason, "No new build machine can start") {
			c.Fatalf("reason = %q, %v", reason, err)
		}
		mu.Lock()
		broken = false
		mu.Unlock()
		// One that works opens the way for all.
		for _, b := range builds {
			c.startsWithin("a build after the failure", b, 2*time.Minute+time.Second)
		}
	})
}

// TestSchedulerSeesWhatNothingReports changes a plan as the command line tool does.
func TestSchedulerSeesWhatNothingReports(t *testing.T) {
	schedule(t, 20, nil, func(c *schedulerCase) {
		c.must(c.T, c.store.SetWorkspacePlan(c.Context(), c.team.ID, ""))
		builds := c.queue(c.team, 2)
		c.startsWithin("the first build", builds[0], time.Second)
		time.Sleep(time.Minute)
		if got := c.build(builds[1]); got.Status != store.BuildQueued {
			c.Fatalf("two builds run without a plan: %+v", got)
		}
		c.must(c.T, c.store.SetWorkspacePlan(c.Context(), c.team.ID, "team"))
		c.startsWithin("the second build", builds[1], 11*time.Second)
	})
}

// lateAnswer is a database whose next answer that no build may start arrives late.
type lateAnswer struct {
	store.Store
	late atomic.Bool
}

func (d *lateAnswer) LaunchNextBuild(ctx context.Context, workspaceID int64, launch store.Launch, now time.Time) (store.Build, error) {
	build, err := d.Store.LaunchNextBuild(ctx, workspaceID, launch, now)
	if errors.Is(err, store.ErrNotFound) && d.late.CompareAndSwap(true, false) {
		time.Sleep(time.Second)
	}
	return build, err
}

// TestBuildQueuedDuringAPassStarts queues a build after the scheduler read the queue and before it is done, which the next regular pass would only find much later.
func TestBuildQueuedDuringAPassStarts(t *testing.T) {
	var database *lateAnswer
	schedule(t, 20, func(c *schedulerCase) {
		database = &lateAnswer{Store: c.app.store}
		c.app.store = database
	}, func(c *schedulerCase) {
		database.late.Store(true)
		c.app.scheduleBuilds()
		time.Sleep(100 * time.Millisecond)
		if database.late.Load() {
			c.Fatal("the scheduler did not read the queue")
		}
		c.startsWithin("the build", c.queue(c.team, 1)[0], 2*time.Second)
	})
}

// TestTwoServersLaunchOnce lets the process of the next version run beside this one, as during a deployment whose lock on the database is not noticed yet.
func TestTwoServersLaunchOnce(t *testing.T) {
	schedule(t, 7, nil, func(c *schedulerCase) {
		next, err := New(c.cfg, c.store, c.github, c.app.gcp, c.app.box)
		c.must(c.T, err)
		next.UseBuilds(c.cloud, c.app.buildVault)
		other := c.newTeam(c.T, "Other")
		builds := append(c.add(c.team, 12), c.add(other, 12)...)
		requests := map[string]int{}
		var mu sync.Mutex
		c.cloud.launch = func(_ context.Context, req launcher.Request) error {
			mu.Lock()
			requests[strings.Split(req.RunnerID, "-")[2]]++
			mu.Unlock()
			time.Sleep(2 * time.Second)
			return nil
		}
		ctx, stop := context.WithCancel(c.Context())
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			next.RunBuilds(ctx)
		}()
		for left := len(builds); left > 0; {
			c.app.scheduleBuilds()
			next.scheduleBuilds()
			time.Sleep(3 * time.Second)
			left = 0
			ended := []int64{}
			for _, b := range builds {
				switch b = c.build(b); b.Status {
				case store.BuildLaunching:
					ended = append(ended, b.ID)
				case store.BuildQueued:
					left++
				}
			}
			if len(ended) > 7 {
				c.Errorf("%d machines at one time", len(ended))
			}
			for _, id := range ended {
				c.app.endBuild(c.Context(), id, store.BuildFailed, "")
			}
		}
		stop()
		<-stopped
		next.StopLaunches()
		mu.Lock()
		defer mu.Unlock()
		for _, b := range builds {
			if n := requests[apiID(b.ID)]; n != 1 {
				c.Errorf("%d machines for build %d", n, b.ID)
			}
		}
	})
}

func TestShutdownDuringALaunch(t *testing.T) {
	schedule(t, 20, nil, func(c *schedulerCase) {
		c.cloud.launch = func(context.Context, launcher.Request) error { time.Sleep(20 * time.Second); return nil }
		running := c.queue(c.team, 1)[0]
		time.Sleep(time.Second)
		c.app.StopLaunches()
		waiting := c.queue(c.team, 1)[0]
		short, cancel := context.WithTimeout(c.Context(), time.Second)
		defer cancel()
		if c.app.WaitIdle(short) {
			c.Error("a launch that runs counts as nothing to do")
		}
		if !c.app.WaitIdle(c.Context()) {
			c.Fatal("the launch does not end")
		}
		c.startsWithin("the build whose launch had begun", running, 0)
		if got := c.build(waiting); got.Status != store.BuildQueued {
			c.Errorf("a stopping process started a build: %+v", got)
		}
	})
}

// TestQueuedBuildSaysWhatItWaitsFor compares the page with the API.
func TestQueuedBuildSaysWhatItWaitsFor(t *testing.T) {
	h := newAPIHarness(t, func(b *config.Builds) { b.MaxRunners = 2 })
	client := h.client(t, h.alice, cloudapi.AppScopes...)
	says := func(build store.Build, want string) {
		t.Helper()
		got, err := client.Build(t.Context(), apiID(build.ID))
		h.must(t, err)
		if got.Reason != want {
			t.Errorf("build %d says %q, want %q", build.ID, got.Reason, want)
		}
		if _, page := h.get(t, "/builds/"+apiID(build.ID)); want != "" && !strings.Contains(page, want) {
			t.Errorf("the page of build %d does not say %q", build.ID, want)
		}
	}
	other := h.newTeam(t, "Other")
	add := func(w store.Workspace, builds int) []store.Build {
		team, out := h.team, []store.Build{}
		defer func() { h.team = team }()
		h.team = w
		for range builds {
			out = append(out, h.newBuild(t))
		}
		h.app.scheduleBuilds()
		return out
	}
	one, two := add(h.team, 5), add(other, 2)
	const busy = "All build machines for this target are busy. "
	for i, want := range []string{"", "", busy + "2 builds start before this one.", busy + "3 builds start before this one.", busy + "4 builds start before this one."} {
		says(one[i], want)
	}
	says(two[0], busy+"This build is next.")
	says(two[1], busy+"1 build starts before this one.")

	h.must(t, h.store.SetWorkspacePlan(t.Context(), h.team.ID, "starter"))
	says(one[2], "This build waits until another one ends. The plan runs 2 builds at the same time.")
	h.must(t, h.store.SetWorkspacePlan(t.Context(), h.team.ID, "enterprise"))

	// A build whose machine did not start waits a moment.
	_, err := h.store.RequeueBuild(t.Context(), one[0].ID, buildRunnerOf(t, h, one[0]), h.clock.Add(2*time.Minute), true)
	h.must(t, err)
	says(one[0], "The build machine did not start. The next try is at 12:02 (UTC).")

	h.must(t, h.store.SuspendWorkspace(t.Context(), h.team.ID, "Unusual activity."))
	says(one[3], "Builds of this workspace are stopped: Unusual activity.")
	h.must(t, h.store.SetBuildPause(t.Context(), "We repair the machines.", h.clock))
	says(two[0], "We repair the machines.")
}

func buildRunnerOf(t *testing.T, h *apiHarness, b store.Build) string {
	t.Helper()
	build, err := h.store.BuildByID(t.Context(), h.team.ID, b.ID)
	h.must(t, err)
	return build.RunnerID
}

// TestHostsTakeTurns gives the slots of a shared Mac to the workspaces in turn, and those of a private one to its own.
func TestHostsTakeTurns(t *testing.T) {
	h := newAPIHarness(t, nil)
	_, token := h.platformHost(t)
	other := h.newTeam(t, "Other")
	add := func(w store.Workspace) store.Build {
		b, err := h.store.CreateBuild(t.Context(), store.Build{WorkspaceID: w.ID, UserID: h.alice.ID, RepositoryGitHubID: 101, Repository: "acme/one", Ref: "main", CommitSHA: "a", AppDir: ".",
			Target: "ios", HostOS: store.OSMacOS, Pool: store.PoolPlatform, CreditsPerMinute: 6}, store.BuildLimits{Credits: -1, Builds: -1, MaxMinutes: 30}, buildPeriodStart(h.clock), h.clock)
		h.must(t, err)
		return b
	}
	want := []store.Build{add(h.team)}
	add(h.team)
	want = append(want, add(other))
	resp := h.mustSync(t, token, buildhost.SyncRequest{Slots: 2})
	got := []string{}
	for _, machine := range resp.Launch {
		got = append(got, strings.Split(machine.ID, "-")[2])
	}
	if !slices.Equal(got, []string{apiID(want[0].ID), apiID(want[1].ID)}) {
		t.Fatalf("the Mac got builds %v, want one of each workspace", got)
	}
}
