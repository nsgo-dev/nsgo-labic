package server

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/buildhost"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/gcp"
	"github.com/nsgo-dev/nsgo-labic/internal/launcher"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// cloudHarness runs builds through the real launcher on a stand-in for Compute Engine.
type cloudHarness struct {
	*buildHarness
	compute *fakeCompute
}

func newCloudHarness(t *testing.T, maxRunners int) *cloudHarness {
	t.Helper()
	h := &cloudHarness{
		buildHarness: buildHarnessWith(t, "", "team", func(b *config.Builds) { b.MaxRunners = maxRunners }),
		compute:      &fakeCompute{instances: map[string]*fakeInstance{}, refuse: map[string]error{}},
	}
	h.app.launcher = launcher.GCP{Client: h.compute, Credentials: []byte("key of p1"), Project: "p1", Zones: []string{"a", "b"}, MachineType: "e2", Deployment: "test"}
	h.app.now, h.app.started = func() time.Time { return h.clock }, h.clock
	return h
}

func (h *cloudHarness) maintain(t *testing.T, after time.Duration) {
	t.Helper()
	h.clock = h.clock.Add(after)
	if err := h.app.MaintainBuilds(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func (h *cloudHarness) addInstance(name, zone, managedBy, deployment string) {
	h.compute.mu.Lock()
	defer h.compute.mu.Unlock()
	h.compute.instances[name] = &fakeInstance{gcp.Spec{Project: "p1", Zone: zone, Name: name,
		Labels: map[string]string{"managed-by": managedBy, "labic-deployment": deployment}}, "RUNNING"}
}

func (h *cloudHarness) open(t *testing.T) []store.Build {
	t.Helper()
	builds, err := h.store.OpenBuilds(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return builds
}

var tokenInScript = regexp.MustCompile(`LABIC_LAUNCH_TOKEN='([^']+)'`)

// finishAll lets every machine claim its build and succeed.
func (h *cloudHarness) finishAll(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	for _, name := range h.compute.names() {
		token := tokenInScript.FindStringSubmatch(h.compute.instances[name].Metadata["startup-script"])[1]
		build, err := h.store.ClaimBuild(ctx, hashToken(token), "session "+name, h.clock)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if !h.app.endBuild(ctx, build.ID, store.BuildSucceeded, "") {
			t.Fatalf("build %d did not end", build.ID)
		}
	}
}

func TestOutageKeepsTheQueue(t *testing.T) {
	h := newCloudHarness(t, 2)
	down := errors.New("503 Service Unavailable")
	h.compute.refuse["a/e2"], h.compute.deleteErr = down, down
	const count = 4
	for range count {
		if build := h.start(t); build.Status != store.BuildQueued {
			t.Fatalf("build = %+v", build)
		}
	}
	for range 10 {
		h.maintain(t, time.Minute)
	}
	builds := h.open(t)
	if len(builds) != count {
		t.Fatalf("%d builds are left of %d", len(builds), count)
	}
	for _, build := range builds {
		if build.Status != store.BuildQueued || build.LaunchAttempts != 0 {
			t.Fatalf("build = %+v", build)
		}
	}
	// One launch at a time looks whether the outage is over. A lost answer never leads to a try in the next zone.
	if len(h.compute.tries) > 5 || slices.Contains(h.compute.tries, "b/e2") {
		t.Fatalf("tries = %v", h.compute.tries)
	}

	delete(h.compute.refuse, "a/e2")
	h.compute.deleteErr = nil
	for minute := 0; len(h.open(t)) > 0; minute++ {
		if minute == 30 {
			t.Fatalf("still open: %+v", h.open(t))
		}
		h.maintain(t, time.Minute)
		h.finishAll(t)
	}
	done, err := h.store.BuildsByWorkspace(context.Background(), h.workspaceID, store.BuildFilter{Limit: 10})
	if err != nil || len(done) != count {
		t.Fatalf("builds = %+v, %v", done, err)
	}
	for _, build := range done {
		if build.Status != store.BuildSucceeded {
			t.Fatalf("build = %+v", build)
		}
	}
	h.maintain(t, time.Minute)
	if names := h.compute.names(); len(names) != 0 || h.compute.most > 2 {
		t.Fatalf("machines left = %v, at most %d at once", names, h.compute.most)
	}
}

func TestRefusedLaunchesWait(t *testing.T) {
	h := newCloudHarness(t, 1)
	h.compute.refuse["a/e2"] = gcp.ErrCapacity
	first := h.start(t)
	machine, err := h.store.BuildMachine(context.Background(), first.RunnerID)
	if err != nil || first.Status != store.BuildLaunching || machine.Zone != "b" || machine.MachineType != "e2" || machine.LaunchedAt == nil {
		t.Fatalf("build = %+v on %+v, %v", first, machine, err)
	}
	h.finishAll(t)
	h.maintain(t, time.Minute)

	// The credentials stop working, for launches and for deletions.
	for _, place := range []string{"a/e2", "b/e2"} {
		h.compute.refuse[place] = gcp.ErrConfiguration
	}
	h.compute.deleteErr = gcp.ErrConfiguration
	second := h.start(t)
	if second.Status != store.BuildQueued || second.LaunchAttempts != 0 {
		t.Fatalf("build = %+v", second)
	}
	for range 60 {
		h.maintain(t, time.Minute)
	}
	if second = h.latest(t); second.Status != store.BuildQueued {
		t.Fatalf("after an hour: %+v", second)
	}
	tries := len(h.compute.tries)
	clear(h.compute.refuse)
	h.compute.deleteErr = nil
	h.maintain(t, 5*time.Minute)
	if second = h.latest(t); second.Status != store.BuildLaunching || len(h.compute.tries) != tries+1 {
		t.Fatalf("after the repair: %+v with %d tries", second, len(h.compute.tries)-tries)
	}
}

func TestMachineThatAppearsLateIsDeleted(t *testing.T) {
	ctx := context.Background()
	h := newCloudHarness(t, 1)
	h.compute.refuse["a/e2"] = context.DeadlineExceeded
	h.start(t)
	lost, err := h.store.UnneededBuildMachines(ctx)
	if err != nil || len(lost) != 1 || lost[0].LaunchedAt != nil {
		t.Fatalf("machines = %+v, %v", lost, err)
	}
	clear(h.compute.refuse)

	// It keeps its slot while it can appear, so no second machine passes the limit.
	h.maintain(t, 2*time.Minute)
	if build := h.latest(t); build.Status != store.BuildQueued {
		t.Fatalf("build = %+v", build)
	}
	h.addInstance(lost[0].Name, "a", "labic-builds", "test")
	h.maintain(t, time.Minute)
	if names := h.compute.names(); len(names) != 0 {
		t.Fatalf("machines = %v", names)
	}
	h.maintain(t, 10*time.Minute)
	build := h.latest(t)
	if build.Status != store.BuildLaunching || build.RunnerID == lost[0].Name {
		t.Fatalf("build = %+v", build)
	}

	// Even later, only the search finds it.
	h.addInstance(lost[0].Name, "a", "labic-builds", "test")
	h.maintain(t, 6*time.Minute)
	if names := h.compute.names(); !slices.Equal(names, []string{build.RunnerID}) {
		t.Fatalf("machines = %v, want only %s", names, build.RunnerID)
	}
}

func TestReleaseNeedsAConfirmedAbsence(t *testing.T) {
	h := newCloudHarness(t, 1)
	build := h.start(t)
	h.finishAll(t)
	if machines := h.compute.names(); len(machines) != 0 {
		t.Fatalf("machines = %v", machines)
	}
	h.maintain(t, time.Minute)
	if !h.latest(t).RunnerReleased {
		t.Fatal("the machine is gone, but not on record")
	}
	h.start(t)
	// Compute Engine accepts the request, and the machine stays for a while.
	h.compute.keep = true
	h.finishAll(t)
	next := h.start(t)
	h.maintain(t, time.Minute)
	if current := h.latest(t); current.ID != next.ID || current.Status != store.BuildQueued {
		t.Fatalf("a machine started beside one that still exists: %+v", current)
	}
	h.compute.keep = false
	h.maintain(t, time.Minute)
	if current := h.latest(t); current.Status != store.BuildLaunching || current.ID == build.ID {
		t.Fatalf("build = %+v", current)
	}
}

// Builds and on-demand runners of one control plane share a project and a deployment name here.
func TestSweepsLeaveOtherMachinesAlone(t *testing.T) {
	ctx := context.Background()
	h := newCloudHarness(t, 5)
	h.app.gcp = h.compute
	h.app.cfg.Runners = config.Runners{Deployment: "test", Accounts: []string{"acme"}, Classes: []config.RunnerClass{{
		Label: "labic-linux", OS: "linux", Project: "p1", Credentials: []byte("key of p1"), Zones: []string{"a", "b"}, MachineTypes: []string{"e2"},
	}}}
	build := h.start(t)
	repo, _, _, err := h.store.RepositoryDispatch(ctx, "acme/one")
	if err != nil {
		t.Fatal(err)
	}
	runner, err := h.store.CreateMachine(ctx, store.Machine{Name: "labic-job-known", Class: "labic-linux", RepositoryID: repo.ID, Project: "p1", CreatedAt: h.clock})
	if err != nil {
		t.Fatal(err)
	}
	h.addInstance(runner.Name, "a", "labic-runners", "test")
	h.addInstance("labic-build-orphan", "b", "labic-builds", "test")
	h.addInstance("labic-job-orphan", "b", "labic-runners", "test")
	// The names of these say nothing, only the labels do.
	h.addInstance("labic-build-other", "a", "labic-builds", "staging")
	h.addInstance("labic-job-other", "a", "labic-runners", "staging")
	h.addInstance("labic-build-by-hand", "a", "", "")

	h.maintain(t, 5*time.Minute)
	want := []string{build.RunnerID, "labic-build-by-hand", "labic-build-other", "labic-job-known", "labic-job-orphan", "labic-job-other"}
	slices.Sort(want)
	if names := h.compute.names(); !slices.Equal(names, want) {
		t.Fatalf("after the search for builds = %v\nwant %v", names, want)
	}
	h.addInstance("labic-build-orphan", "b", "labic-builds", "test")
	h.app.compareInstances(ctx)
	want = []string{build.RunnerID, "labic-build-by-hand", "labic-build-orphan", "labic-build-other", "labic-job-known", "labic-job-other"}
	slices.Sort(want)
	if names := h.compute.names(); !slices.Equal(names, want) {
		t.Fatalf("after the search for runners = %v\nwant %v", names, want)
	}
}

func TestMachineInAnotherZoneIsDeleted(t *testing.T) {
	h := newCloudHarness(t, 5)
	build := h.start(t)
	h.compute.mu.Lock()
	h.compute.instances[build.RunnerID].Zone = "b"
	h.compute.mu.Unlock()
	h.maintain(t, time.Minute)
	if names := h.compute.names(); len(names) != 0 {
		t.Fatalf("machines = %v", names)
	}
}

func TestUnclaimedBuildGetsAnotherMachine(t *testing.T) {
	ctx := context.Background()
	h := newBuildHarness(t, "", "starter")
	h.app.now, h.app.started = func() time.Time { return h.clock }, h.clock
	h.start(t)
	maintain := func(after time.Duration) store.Build {
		t.Helper()
		h.clock = h.clock.Add(after)
		if err := h.app.MaintainBuilds(ctx); err != nil {
			t.Fatal(err)
		}
		return h.latest(t)
	}
	for attempt := 1; attempt < maxBuildLaunches; attempt++ {
		machine := h.machines.last(t)
		if build := maintain(buildLaunchTimeout + time.Second); build.Status != store.BuildQueued || build.LaunchAttempts != attempt || !slices.Contains(h.machines.destroyed, machine.RunnerID) {
			t.Fatalf("after attempt %d: %+v, destroyed %v", attempt, build, h.machines.destroyed)
		}
		if _, err := h.store.ClaimBuild(ctx, hashToken(machine.LaunchToken), "late", h.clock); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("an old machine claimed the build: %v", err)
		}
		if build := maintain(30 * time.Second); build.Status != store.BuildQueued {
			t.Fatalf("no wait after attempt %d: %+v", attempt, build)
		}
		if build := maintain(time.Duration(attempt) * time.Minute); build.Status != store.BuildLaunching || len(h.machines.launched) != attempt+1 {
			t.Fatalf("no machine after attempt %d: %+v", attempt, build)
		}
	}
	build := maintain(buildLaunchTimeout + time.Second)
	if build.Status != store.BuildError || build.BilledCredits != 0 || len(h.machines.destroyed) != maxBuildLaunches {
		t.Fatalf("build = %+v, destroyed %v", build, h.machines.destroyed)
	}
	if left, err := h.store.UnneededBuildMachines(ctx); err != nil || len(left) != 0 {
		t.Fatalf("machines left = %+v, %v", left, err)
	}
}

// The launch token of a build is only in the memory of the process that launches it.
func TestRestartDuringALaunch(t *testing.T) {
	ctx := context.Background()
	h := newBuildHarness(t, "", "starter")
	h.app.now, h.app.started = func() time.Time { return h.clock }, h.clock
	h.machines.launchErr = errors.New("not yet")
	h.start(t)
	h.machines.launchErr = nil
	h.clock = h.clock.Add(time.Hour)
	stopped, err := h.store.LaunchNextBuild(ctx, h.workspaceID, store.Launch{WorkspaceMax: 1, PlatformMax: 9, TokenHash: "forgotten", RunnerSuffix: "aa"}, h.clock)
	if err != nil {
		t.Fatal(err)
	}
	h.clock = h.clock.Add(time.Second)
	h.app.started = h.clock
	if err := h.app.MaintainBuilds(ctx); err != nil {
		t.Fatal(err)
	}
	if build := h.latest(t); build.Status != store.BuildLaunching || build.RunnerID == stopped.RunnerID || build.LaunchAttempts != 0 || h.machines.last(t).RunnerID != build.RunnerID {
		t.Fatalf("build = %+v", build)
	}
}

func TestLaunchThatAnswersTooLate(t *testing.T) {
	ctx := context.Background()
	t.Run("the machine has its build", func(t *testing.T) {
		h := newBuildHarness(t, "", "starter")
		h.machines.launchErr = errors.New("connection reset")
		h.machines.onLaunch = func(req launcher.Request) {
			if _, err := h.store.ClaimBuild(ctx, hashToken(req.LaunchToken), "session", time.Now()); err != nil {
				t.Error(err)
			}
		}
		if build := h.start(t); build.Status != store.BuildRunning || len(h.machines.destroyed) != 0 {
			t.Fatalf("build = %+v, destroyed %v", build, h.machines.destroyed)
		}
	})
	t.Run("the build was cancelled", func(t *testing.T) {
		h := newBuildHarness(t, "", "starter")
		h.machines.onLaunch = func(launcher.Request) {
			for _, build := range func() []store.Build { open, _ := h.store.OpenBuilds(ctx); return open }() {
				if _, _, err := h.store.FinishBuild(ctx, build.ID, store.BuildCancelled, "", time.Now()); err != nil {
					t.Error(err)
				}
			}
		}
		if build := h.start(t); build.Status != store.BuildCancelled || !build.RunnerReleased || !slices.Equal(h.machines.destroyed, []string{build.RunnerID}) {
			t.Fatalf("build = %+v, destroyed %v", build, h.machines.destroyed)
		}
	})
}

func TestPause(t *testing.T) {
	ctx := context.Background()
	h := newBuildHarness(t, "", "starter")
	h.app.now, h.app.started = func() time.Time { return h.clock }, h.clock
	_, hostToken := h.platformHost(t)
	running := h.start(t)
	if _, err := h.store.ClaimBuild(ctx, hashToken(h.machines.last(t).LaunchToken), hashToken("session"), h.clock); err != nil {
		t.Fatal(err)
	}
	const banner, reason = `id="paused"`, "We are repairing <Compute Engine>."
	if _, page := h.get(t, "/builds"); strings.Contains(page, banner) {
		t.Fatal("a banner without a pause")
	}
	if err := h.store.SetBuildPause(ctx, reason, h.clock); err != nil {
		t.Fatal(err)
	}
	waiting := h.start(t)
	h.startTarget(t, map[string][]string{"target": {"ios"}})
	for _, path := range []string{"/builds", "/billing", "/builds/" + strconv.FormatInt(waiting.ID, 10)} {
		if _, page := h.get(t, path); !strings.Contains(page, banner) || !strings.Contains(page, "We are repairing &lt;Compute Engine&gt;.") {
			t.Fatalf("%s does not show the pause", path)
		}
	}
	if resp := h.mustSync(t, hostToken, buildhost.SyncRequest{Slots: 1}); len(resp.Launch) != 0 {
		t.Fatalf("a host got %+v during the pause", resp.Launch)
	}
	// Builds that run go on to their end.
	if status := h.runnerPost(t, "/api/v1/builds/finish", "session", `{"succeeded":true}`); status != http.StatusNoContent {
		t.Fatalf("finish = %d", status)
	}
	if build, err := h.store.BuildByID(ctx, h.workspaceID, running.ID); err != nil || build.Status != store.BuildSucceeded {
		t.Fatalf("build = %+v, %v", build, err)
	}
	// A pause does not use up the time that a build may wait.
	h.clock = h.clock.Add(buildQueueTimeout + time.Hour)
	if err := h.app.MaintainBuilds(ctx); err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetBuildPause(ctx, "", h.clock); err != nil {
		t.Fatal(err)
	}
	if build, err := h.store.BuildByID(ctx, h.workspaceID, waiting.ID); err != nil || build.Status != store.BuildQueued || len(h.machines.launched) != 1 {
		t.Fatalf("build = %+v, %v", build, err)
	}
	if err := h.app.MaintainBuilds(ctx); err != nil {
		t.Fatal(err)
	}
	if build, err := h.store.BuildByID(ctx, h.workspaceID, waiting.ID); err != nil || build.Status != store.BuildLaunching {
		t.Fatalf("build = %+v, %v", build, err)
	}
	if resp := h.mustSync(t, hostToken, buildhost.SyncRequest{Slots: 1}); len(resp.Launch) != 1 {
		t.Fatalf("after the pause a host got %+v", resp)
	}
}
