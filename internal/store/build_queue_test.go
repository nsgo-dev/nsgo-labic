package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

// queueCase starts builds of several workspaces. The ones whose name begins with "paid" have a plan.
type queueCase struct {
	*testing.T
	st         Store
	workspaces map[string]Workspace
	launches   int
	now        time.Time
}

func newQueueCase(t *testing.T, st Store, names ...string) *queueCase {
	t.Helper()
	c := &queueCase{T: t, st: st, workspaces: map[string]Workspace{}, now: runnerTime}
	for i, name := range names {
		user, err := st.UpsertUser(t.Context(), int64(8100+i), "queue-"+name, "", "")
		c.must(err)
		w, err := st.PersonalWorkspace(t.Context(), user.ID)
		c.must(err)
		if len(name) >= 4 && name[:4] == "paid" {
			c.must(st.SetWorkspacePlan(t.Context(), w.ID, "team"))
		}
		c.workspaces[name] = w
	}
	return c
}

func (c *queueCase) must(err error) {
	c.Helper()
	if err != nil {
		c.Fatal(err)
	}
}

func (c *queueCase) build(name, system string) Build {
	return Build{WorkspaceID: c.workspaces[name].ID, UserID: c.workspaces[name].PersonalUserID, Repository: "acme/app", Ref: "main", CommitSHA: "abc", AppDir: ".",
		Target: "linux_x64", HostOS: system, Pool: PoolPlatform, CreditsPerMinute: 1, RetentionDays: 7}
}

// add queues builds of an hour, which with the time that a machine may have beside it are 90 minutes of budget.
func (c *queueCase) add(name, system string, builds int) []int64 {
	c.Helper()
	ids := []int64{}
	for range builds {
		b, err := c.st.CreateBuild(c.Context(), c.build(name, system), BuildLimits{Credits: -1, Builds: -1, MaxMinutes: 60}, MonthStart(c.now), c.now)
		c.must(err)
		ids = append(ids, b.ID)
	}
	return ids
}

func queueLimits(workspace, platform int) func(Workspace) LaunchLimits {
	return func(w Workspace) LaunchLimits {
		return LaunchLimits{Paid: w.Plan != "", Workspace: workspace, Platform: platform}
	}
}

func (c *queueCase) launch(st Store, limits func(Workspace) LaunchLimits, held ...int64) (Build, error) {
	c.launches++
	c.now = c.now.Add(time.Second)
	token := fmt.Sprintf("queue-%d", c.launches)
	return st.LaunchNextBuild(c.Context(), 0, Launch{LimitsOf: limits, TokenHash: token, RunnerSuffix: token, Held: held}, c.now)
}

// order launches builds until none may start.
func (c *queueCase) order(limits func(Workspace) LaunchLimits, held ...int64) []int64 {
	c.Helper()
	ids := []int64{}
	for {
		b, err := c.launch(c.st, limits, held...)
		if errors.Is(err, ErrNotFound) {
			return ids
		}
		c.must(err)
		ids = append(ids, b.ID)
	}
}

func (c *queueCase) want(what string, got []int64, want ...int64) {
	c.Helper()
	if !slices.Equal(got, want) {
		c.Fatalf("%s: builds %v started, want %v", what, got, want)
	}
}

func TestMemoryWorkspacesTakeTurns(t *testing.T)   { testWorkspacesTakeTurns(t, NewMemory()) }
func TestPostgresWorkspacesTakeTurns(t *testing.T) { testWorkspacesTakeTurns(t, testStore(t)) }

func testWorkspacesTakeTurns(t *testing.T, st Store) {
	c := newQueueCase(t, st, "one", "two", "paid")
	one := c.add("one", OSLinux, 3)
	two := c.add("two", OSLinux, 2)
	paid := c.add("paid", OSLinux, 2)
	c.want("in turn", c.order(queueLimits(9, 5)), paid[0], paid[1], one[0], two[0], one[1])
	// The place of a build that ended goes to the workspace with fewer machines, not to the oldest build.
	for _, id := range []int64{one[0], one[1]} {
		b, _, err := st.FinishBuild(t.Context(), id, BuildFailed, "", c.now)
		c.must(err)
		c.must(st.BuildMachineDeleted(t.Context(), b.RunnerID, c.now))
	}
	c.want("after two ended", c.order(queueLimits(9, 5)), one[2], two[1])
}

func TestMemoryLongestWaitGoesFirst(t *testing.T)   { testLongestWaitGoesFirst(t, NewMemory()) }
func TestPostgresLongestWaitGoesFirst(t *testing.T) { testLongestWaitGoesFirst(t, testStore(t)) }

// With one machine for everybody, a workspace that keeps adding builds does not keep the machine.
func testLongestWaitGoesFirst(t *testing.T, st Store) {
	c := newQueueCase(t, st, "one", "two", "three")
	one, two, three := c.add("one", OSLinux, 3), c.add("two", OSLinux, 2), c.add("three", OSLinux, 1)
	got := []int64{}
	for range 6 {
		started := c.order(queueLimits(9, 1))
		if len(started) != 1 {
			t.Fatalf("%d builds started on one machine", len(started))
		}
		got = append(got, started...)
		b, _, err := st.FinishBuild(t.Context(), started[0], BuildFailed, "", c.now)
		c.must(err)
		c.must(st.BuildMachineDeleted(t.Context(), b.RunnerID, c.now))
	}
	c.want("one machine", got, one[0], two[0], three[0], one[1], two[1], one[2])
}

func TestMemoryLaunchLimits(t *testing.T)   { testLaunchLimits(t, NewMemory()) }
func TestPostgresLaunchLimits(t *testing.T) { testLaunchLimits(t, testStore(t)) }

func testLaunchLimits(t *testing.T, st Store) {
	ctx := t.Context()
	c := newQueueCase(t, st, "one", "two", "paid")
	host, err := st.CreateBuildHost(ctx, BuildHost{Name: "mac", OS: OSMacOS}, "mac", c.now)
	c.must(err)
	mac := c.add("one", OSMacOS, 2)
	one, two := c.add("one", OSLinux, 3), c.add("two", OSLinux, 2)
	hostLaunch := func(token string) (Build, error) {
		return st.LaunchHostBuild(ctx, 0, host, Launch{LimitsOf: queueLimits(2, 1), TokenHash: token, RunnerSuffix: token}, c.now)
	}
	if b, err := hostLaunch("mac-1"); err != nil || b.ID != mac[0] {
		t.Fatalf("the Mac got %d, %v", b.ID, err)
	}
	// Machines are counted for each system, so one Mac at work takes nothing from Linux.
	if _, err := hostLaunch("mac-2"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a second Mac build started: %v", err)
	}
	// The builds of a plan are counted on every system. A held build and one between two tries let others pass, also of the same workspace.
	c.want("the limit of the workspace", c.order(queueLimits(2, 5), one[0], two[0]), two[1], one[1])

	paid := c.add("paid", OSLinux, 1)
	free := func(w Workspace) LaunchLimits {
		l := LaunchLimits{Paid: w.Plan != "", Workspace: 9, Platform: 2}
		if l.Paid {
			l.Platform = 3
		}
		return l
	}
	c.want("machines kept for paying workspaces", c.order(free), paid[0])

	// What does not fit into the budget of its plan does not hold up another plan.
	more := c.add("paid", OSLinux, 1)
	c.want("the budget", c.order(func(w Workspace) LaunchLimits {
		l := LaunchLimits{Paid: w.Plan != "", Workspace: 9, Platform: 9, Budget: MachineTime{Month: 5 * 90 * time.Minute}}
		if !l.Paid {
			l.Budget.Month = 3 * 90 * time.Minute
		}
		return l
	}), more[0])

	c.must(st.SetBuildPause(ctx, "Repairs.", c.now))
	c.want("a stop of all launches", c.order(queueLimits(9, 9)))
	c.must(st.SetBuildPause(ctx, "", c.now))
	c.must(st.SuspendWorkspace(ctx, c.workspaces["two"].ID, "Misuse."))
	c.want("a stopped workspace", c.order(func(w Workspace) LaunchLimits {
		l := queueLimits(9, 9)(w)
		if w.Suspended != "" {
			l.Workspace = 0
		}
		return l
	}), one[0], one[2])
}

func TestMemoryNextTry(t *testing.T)   { testNextTry(t, NewMemory()) }
func TestPostgresNextTry(t *testing.T) { testNextTry(t, testStore(t)) }

func testNextTry(t *testing.T, st Store) {
	c := newQueueCase(t, st, "one", "two")
	one, two := c.add("one", OSLinux, 2), c.add("two", OSLinux, 1)
	first, err := c.launch(st, queueLimits(1, 9))
	c.must(err)
	if first.ID != one[0] {
		t.Fatalf("build %d started", first.ID)
	}
	_, err = st.RequeueBuild(t.Context(), first.ID, first.RunnerID, c.now.Add(time.Hour), true)
	c.must(err)
	c.must(st.BuildMachineDeleted(t.Context(), first.RunnerID, c.now))
	c.want("while a build waits for its next try", c.order(queueLimits(1, 9)), two[0], one[1])
	c.now = c.now.Add(2 * time.Hour)
	c.want("after that time", c.order(queueLimits(9, 9)), one[0])
}

func TestMemoryDeletedWorkspaceLeavesTheQueue(t *testing.T) {
	testDeletedWorkspaceLeavesTheQueue(t, NewMemory())
}
func TestPostgresDeletedWorkspaceLeavesTheQueue(t *testing.T) {
	testDeletedWorkspaceLeavesTheQueue(t, testStore(t))
}

func testDeletedWorkspaceLeavesTheQueue(t *testing.T, st Store) {
	c := newQueueCase(t, st, "one", "two")
	c.add("one", OSLinux, 2)
	two := c.add("two", OSLinux, 1)
	c.must(st.DeleteWorkspace(t.Context(), c.workspaces["one"].ID, 0, c.now))
	queue, err := st.BuildQueue(t.Context(), OSLinux, PoolPlatform, 0)
	c.must(err)
	if len(queue.Workspaces) != 1 || queue.Ahead(two[0], nil, queueLimits(9, 9)) != 0 {
		t.Fatalf("queue = %+v", queue)
	}
	c.want("after the deletion", c.order(queueLimits(9, 9)), two[0])
}

func TestMemoryQueuePosition(t *testing.T)   { testQueuePosition(t, NewMemory()) }
func TestPostgresQueuePosition(t *testing.T) { testQueuePosition(t, testStore(t)) }

// The position that a build shows is the one at which it starts.
func testQueuePosition(t *testing.T, st Store) {
	ctx := t.Context()
	c := newQueueCase(t, st, "one", "two", "three", "paid")
	held := c.add("one", OSLinux, 3)[1:2]
	c.add("two", OSLinux, 1)
	paid := c.add("paid", OSLinux, 2)
	c.add("three", OSLinux, 2)
	c.add("one", OSLinux, 1)
	c.want("the first two", c.order(queueLimits(9, 2)), paid...)
	queue, err := st.BuildQueue(ctx, OSLinux, PoolPlatform, 0)
	c.must(err)
	if queue.Machines != 2 || len(queue.Workspaces) != 3 {
		t.Fatalf("queue = %+v", queue)
	}
	ahead := map[int64]int{}
	for _, w := range queue.Workspaces {
		for _, b := range w.Builds {
			if slices.Contains(held, b.ID) {
				continue
			}
			ahead[b.ID] = queue.Ahead(b.ID, held, queueLimits(9, 2))
		}
	}
	for at, id := range c.order(queueLimits(9, 99), held...) {
		if ahead[id] != at {
			t.Errorf("build %d says %d builds before it, and %d were", id, ahead[id], at)
		}
	}
	if len(ahead) != 6 {
		t.Fatalf("positions = %v", ahead)
	}
	if only, err := st.BuildQueue(ctx, OSMacOS, PoolPlatform, 0); err != nil || only.Machines != 0 || len(only.Workspaces) != 0 {
		t.Fatalf("the queue for Macs = %+v, %v", only, err)
	}
}

func TestMemoryParallelLaunches(t *testing.T) {
	st := NewMemory()
	testParallelLaunches(t, st, st)
}

// TestPostgresParallelLaunches uses a second pool, as the process of the next version does while it replaces this one.
func TestPostgresParallelLaunches(t *testing.T) {
	st := testStore(t)
	other, err := OpenPostgres(t.Context(), os.Getenv("LABIC_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(other.Close)
	testParallelLaunches(t, st, other)
}

// Two processes that launch as fast as they can start every build once, keep to the limits, and give each workspace its share.
func testParallelLaunches(t *testing.T, st, other Store) {
	c := newQueueCase(t, st, "one", "two", "three")
	c.add("one", OSLinux, 12)
	c.add("two", OSLinux, 12)
	c.add("three", OSLinux, 2)
	var mu sync.Mutex
	started := map[int64]int{}
	share := map[int64]int{}
	var wg sync.WaitGroup
	for i := range 8 {
		from := st
		if i%2 == 1 {
			from = other
		}
		wg.Go(func() {
			for n := 0; ; n++ {
				token := fmt.Sprintf("parallel-%d-%d", i, n)
				b, err := from.LaunchNextBuild(context.WithoutCancel(t.Context()), 0, Launch{LimitsOf: queueLimits(6, 12), TokenHash: token, RunnerSuffix: token}, c.now)
				if errors.Is(err, ErrNotFound) {
					return
				}
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				started[b.ID]++
				share[b.WorkspaceID]++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	for id, times := range started {
		if times != 1 {
			t.Errorf("build %d started %d times", id, times)
		}
	}
	if got := []int{share[c.workspaces["one"].ID], share[c.workspaces["two"].ID], share[c.workspaces["three"].ID]}; !slices.Equal(got, []int{5, 5, 2}) {
		t.Errorf("the workspaces got %v of 12 machines", got)
	}
}

func TestMemoryCreateBuilds(t *testing.T)   { testCreateBuilds(t, NewMemory()) }
func TestPostgresCreateBuilds(t *testing.T) { testCreateBuilds(t, testStore(t)) }

// Builds of several targets are all created, or none, and the idempotency key belongs to all of them.
func testCreateBuilds(t *testing.T, st Store) {
	ctx := t.Context()
	c := newQueueCase(t, st, "one")
	create := func(request int64, limits BuildLimits, targets ...string) ([]Build, error) {
		builds := []Build{}
		for _, target := range targets {
			b := c.build("one", OSLinux)
			b.Target = target
			builds = append(builds, b)
		}
		builds[0].APIRequestID = request
		limits.MaxMinutes = 10
		return st.CreateBuilds(ctx, builds, limits, MonthStart(c.now), c.now)
	}
	count := func(want int) {
		t.Helper()
		all, err := st.BuildsByWorkspace(ctx, c.workspaces["one"].ID, BuildFilter{Limit: 100})
		c.must(err)
		if len(all) != want {
			t.Fatalf("%d builds, want %d", len(all), want)
		}
	}
	hold := func() APIRequest {
		t.Helper()
		held, _, err := st.HoldAPIRequest(ctx, APIRequest{UserID: c.workspaces["one"].PersonalUserID, Key: "k", Hash: "h", CreatedAt: c.now})
		c.must(err)
		return held
	}
	request := hold()
	var quota *QuotaError
	if _, err := create(request.ID, BuildLimits{Credits: 1000, Builds: 2}, "linux_x64", "linux_arm64", "web"); !errors.As(err, &quota) || quota.Code != cloudapi.CodeBuildsExhausted {
		t.Fatalf("three builds with two left: %v", err)
	}
	count(0)
	if _, err := create(request.ID, BuildLimits{Credits: 20, Builds: -1}, "linux_x64", "linux_arm64", "web"); !errors.As(err, &quota) {
		t.Fatalf("three builds with credits for two: %v", err)
	}
	count(0)
	if held := hold(); held.ID != request.ID || held.BuildID != 0 {
		t.Fatalf("a refusal ended the request: %+v", held)
	}
	created, err := create(request.ID, BuildLimits{Credits: 30, Builds: 3}, "linux_x64", "linux_arm64", "web")
	c.must(err)
	if len(created) != 3 || created[0].Target != "linux_x64" || created[2].Target != "web" || created[0].ID == created[1].ID {
		t.Fatalf("created = %+v", created)
	}
	if held := hold(); held.BuildID != created[0].ID || !slices.Equal(held.BuildIDs, buildIDs(created)) {
		t.Fatalf("the request has builds %v, want %v", held.BuildIDs, buildIDs(created))
	}
	if _, err := create(request.ID, BuildLimits{Credits: -1, Builds: -1}, "linux_x64", "web"); !errors.Is(err, ErrConflict) {
		t.Fatalf("a request ended twice: %v", err)
	}
	count(3)
}

func TestMemoryCreateBuildTriggers(t *testing.T)   { testCreateBuildTriggers(t, NewMemory()) }
func TestPostgresCreateBuildTriggers(t *testing.T) { testCreateBuildTriggers(t, testStore(t)) }

func testCreateBuildTriggers(t *testing.T, st Store) {
	c := newQueueCase(t, st, "one")
	w := c.workspaces["one"]
	create := func(targets ...string) error {
		triggers := []BuildTrigger{}
		for _, target := range targets {
			triggers = append(triggers, BuildTrigger{WorkspaceID: w.ID, RepositoryGitHubID: 7, UserID: w.PersonalUserID, CreatedBy: "queue-one", RefKind: RefTag, Pattern: "v*",
				AppDir: ".", Target: target, Pool: PoolPlatform, CreatedAt: c.now})
		}
		return st.CreateBuildTriggers(t.Context(), triggers)
	}
	have := func(want ...string) {
		t.Helper()
		triggers, err := st.BuildTriggers(t.Context(), w.ID)
		c.must(err)
		got := []string{}
		for _, trigger := range triggers {
			got = append(got, trigger.Target)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("triggers = %v, want %v", got, want)
		}
	}
	c.must(create("linux_x64", "web"))
	have("linux_x64", "web")
	if err := create("windows_x64", "web"); !errors.Is(err, ErrConflict) {
		t.Fatalf("a trigger twice: %v", err)
	}
	have("linux_x64", "web")
}
