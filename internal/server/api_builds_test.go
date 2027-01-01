package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/cloudapi/sandbox"
	"github.com/nsgo-dev/nsgo-labic/internal/buildrunner"
	"github.com/nsgo-dev/nsgo-labic/internal/secretbox"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// second returns another server process on the same database.
func (h *apiHarness) second(t *testing.T) *harness {
	t.Helper()
	box, err := secretbox.New(h.cfg.SecretKey)
	h.must(t, err)
	app, err := New(h.cfg, h.store, h.github, &fakeGCP{}, box)
	h.must(t, err)
	app.UseBuilds(h.machines, secretbox.NewVault(box, nil))
	app.background, app.now = func(work func()) { work() }, h.app.now
	server := httptest.NewServer(app.Handler())
	t.Cleanup(server.Close)
	other := *h.harness
	other.app, other.server = app, server
	return &other
}

func (h *apiHarness) builds(t *testing.T) []store.Build {
	t.Helper()
	builds, err := h.store.BuildsByWorkspace(t.Context(), h.team.ID, store.BuildFilter{Limit: 100})
	h.must(t, err)
	return builds
}

func TestOneKeyStartsOneBuild(t *testing.T) {
	h := newAPIHarness(t, nil)
	other, team := h.second(t), apiID(h.team.ID)
	value, _ := h.token(t, h.alice, cloudapi.AppScopes...)
	clients := []*cloudapi.Client{h.api(value), other.api(value)}
	in, key := cloudapi.StartBuild{RepositoryID: "101", Ref: "main", Target: "linux_x64"}, cloudapi.NewIdempotencyKey()

	// The requests reach two processes at the same moment.
	ids := make([]string, 8)
	var wait sync.WaitGroup
	for i := range ids {
		wait.Go(func() {
			build, err := clients[i%2].StartBuild(t.Context(), team, in, key)
			if err != nil {
				t.Error(err)
			}
			ids[i] = build.ID
		})
	}
	wait.Wait()
	if len(slices.Compact(ids)) != 1 || len(h.builds(t)) != 1 {
		t.Fatalf("one key started %v, and the workspace has %d builds", ids, len(h.builds(t)))
	}

	changed := in
	changed.Target = "web"
	_, err := clients[1].StartBuild(t.Context(), team, changed, key)
	wantCode(t, "another body", err, cloudapi.CodeIdempotencyConflict)
	_, err = clients[1].RetryBuild(t.Context(), ids[0], cloudapi.RetryBuild{}, key)
	wantCode(t, "another route", err, cloudapi.CodeIdempotencyConflict)

	// The key belongs to the person: another token of them repeats the request, and somebody else starts a build of their own.
	again, err := h.client(t, h.alice, cloudapi.ScopeBuild).StartBuild(t.Context(), team, in, key)
	if err != nil || again.ID != ids[0] {
		t.Errorf("the key from another device = %q, %v", again.ID, err)
	}
	bob := h.person(t, "bob", 2)
	h.join(t, h.team, bob, store.RoleDeveloper)
	theirs, err := h.client(t, bob, cloudapi.ScopeBuild).StartBuild(t.Context(), team, in, key)
	if err != nil || theirs.ID == ids[0] {
		t.Errorf("the key of another person = %q, %v", theirs.ID, err)
	}

	// It is kept for a day, also when the build ended.
	_, err = clients[1].CancelBuild(t.Context(), ids[0])
	h.must(t, err)
	h.clock = h.clock.Add(23 * time.Hour)
	h.must(t, h.app.MaintainBuilds(t.Context()))
	if again, err = clients[0].StartBuild(t.Context(), team, in, key); err != nil || again.ID != ids[0] || again.Status != cloudapi.BuildCancelled {
		t.Errorf("the key after 23 hours = %q %s, %v", again.ID, again.Status, err)
	}
	h.clock = h.clock.Add(2 * time.Hour)
	h.must(t, h.app.MaintainBuilds(t.Context()))
	if again, err = clients[0].StartBuild(t.Context(), team, in, key); err != nil || again.ID == ids[0] {
		t.Errorf("the key after 25 hours = %q, %v", again.ID, err)
	}

	for what, key := range map[string]string{"no key": "", "a long key": strings.Repeat("x", 201), "a key with a space": "a b"} {
		_, err := clients[0].StartBuild(t.Context(), team, in, key)
		wantCode(t, what, err, cloudapi.CodeInvalidField)
	}
}

func TestRefusedStartFreesItsKey(t *testing.T) {
	h := newAPIHarness(t, nil)
	client, key := h.client(t, h.alice, cloudapi.AppScopes...), cloudapi.NewIdempotencyKey()
	in := cloudapi.StartBuild{RepositoryID: "101", Ref: "missing", Target: "linux_x64"}
	_, err := client.StartBuild(t.Context(), apiID(h.team.ID), in, key)
	wantCode(t, "a missing branch", err, cloudapi.CodeRefNotFound)
	in.Ref = "main"
	if _, err := client.StartBuild(t.Context(), apiID(h.team.ID), in, key); err != nil {
		t.Fatalf("the corrected request with the same key: %v", err)
	}
}

// TestKeyOfARunningStart repeats a request whose first attempt still runs, on this server or on one that is gone.
func TestKeyOfARunningStart(t *testing.T) {
	h := newAPIHarness(t, nil)
	client, key, in := h.client(t, h.alice, cloudapi.AppScopes...), cloudapi.NewIdempotencyKey(), cloudapi.StartBuild{RepositoryID: "101", Ref: "main", Target: "linux_x64"}
	running, release := make(chan struct{}), make(chan struct{})
	h.github.onResolve = func() {
		close(running)
		<-release
	}
	first := make(chan string, 1)
	go func() {
		build, err := client.StartBuild(t.Context(), apiID(h.team.ID), in, key)
		if err != nil {
			t.Error(err)
		}
		first <- build.ID
	}()
	<-running
	h.github.onResolve = nil
	second := make(chan string, 1)
	go func() {
		build, err := client.StartBuild(t.Context(), apiID(h.team.ID), in, key)
		if err != nil {
			t.Error(err)
		}
		second <- build.ID
	}()
	time.Sleep(2 * sameKeyPoll)
	close(release)
	if a, b := <-first, <-second; a == "" || a != b || len(h.builds(t)) != 1 {
		t.Fatalf("builds %q and %q", a, b)
	}

	// A process that ended in between leaves a key that nobody finishes.
	in.Ref, key = "release", cloudapi.NewIdempotencyKey()
	_, isNew, err := h.store.HoldAPIRequest(t.Context(), store.APIRequest{UserID: h.alice.ID, Key: key, Hash: "lost", CreatedAt: h.clock})
	if err != nil || !isNew {
		t.Fatalf("hold = %v, %v", isNew, err)
	}
	h.clock = h.clock.Add(time.Minute)
	if _, err := client.StartBuild(t.Context(), apiID(h.team.ID), in, key); err != nil {
		t.Fatalf("a key that a lost process held: %v", err)
	}
}

func TestMaintenanceForgetsOldKeys(t *testing.T) {
	h := newAPIHarness(t, nil)
	asked := store.APIRequest{UserID: h.alice.ID, Key: "old", Hash: "x", CreatedAt: h.clock}
	hold := func(want bool) {
		t.Helper()
		if _, isNew, err := h.store.HoldAPIRequest(t.Context(), asked); err != nil || isNew != want {
			t.Fatalf("hold = %v, %v, want %v", isNew, err, want)
		}
	}
	hold(true)
	h.clock = h.clock.Add(store.APIRequestTTL - time.Second)
	h.must(t, h.app.MaintainBuilds(t.Context()))
	hold(false)
	h.clock = h.clock.Add(time.Second)
	h.must(t, h.app.MaintainBuilds(t.Context()))
	hold(true)
}

func lineTexts(lines []cloudapi.LogLine) []string {
	out := []string{}
	for _, line := range lines {
		out = append(out, line.Text)
	}
	return out
}

func TestLogRequestWaits(t *testing.T) {
	h := newAPIHarness(t, nil)
	value, _ := h.token(t, h.alice, cloudapi.ScopeRead)
	client, build := h.api(value), h.newBuild(t)
	h.log(t, build, "one", "two")
	page, err := client.Logs(t.Context(), apiID(build.ID), cloudapi.LogQuery{Wait: 20 * time.Second})
	if err != nil || !slices.Equal(lineTexts(page.Lines), []string{"one", "two"}) || page.Done {
		t.Fatalf("lines that are there = %+v, %v", page, err)
	}

	// ask starts a request that waits, and returns its answer.
	type answer struct {
		page cloudapi.LogPage
		err  error
		took time.Duration
	}
	ask := func(client *cloudapi.Client, wait time.Duration) chan answer {
		answered, began, running := make(chan answer, 1), time.Now(), h.app.logWaits.count()
		go func() {
			page, err := client.Logs(t.Context(), apiID(build.ID), cloudapi.LogQuery{After: page.Next, Wait: wait})
			answered <- answer{page, err, time.Since(began)}
		}()
		for h.app.logWaits.count() == running {
			time.Sleep(time.Millisecond)
		}
		return answered
	}

	waiting := ask(client, 20*time.Second)
	h.log(t, build, "three")
	got := <-waiting
	if got.err != nil || !slices.Equal(lineTexts(got.page.Lines), []string{"three"}) || got.page.Done || got.took > 5*time.Second {
		t.Fatalf("a new line = %+v", got)
	}
	page = got.page

	if got = <-ask(client, time.Second); got.err != nil || len(got.page.Lines) != 0 || got.page.Next != page.Next || got.took < time.Second {
		t.Errorf("a quiet log = %+v", got)
	}

	// A third request of a token must not wait, and the ones of another token may.
	one, two := ask(client, 20*time.Second), ask(client, 20*time.Second)
	if status, refused := h.call(t, value, http.MethodGet, "/builds/"+apiID(build.ID)+"/logs?wait=1&after="+page.Next, ""); status != http.StatusTooManyRequests || refused.Code != cloudapi.CodeRateLimited {
		t.Errorf("a third request that waits = %d %+v", status, refused)
	}
	if _, err := client.Logs(t.Context(), apiID(build.ID), cloudapi.LogQuery{Tail: 1}); err != nil {
		t.Errorf("a request that does not wait: %v", err)
	}
	phone, token := h.token(t, h.alice, cloudapi.ScopeRead)
	signedOut := ask(h.api(phone), 20*time.Second)
	_, err = h.store.DeleteAPIToken(t.Context(), h.alice.ID, token.ID)
	h.must(t, err)

	h.end(t, build, store.BuildSucceeded)
	for _, waiting := range []chan answer{one, two} {
		if got := <-waiting; got.err != nil || !got.page.Done || got.page.Status != cloudapi.BuildSucceeded || got.took > 5*time.Second {
			t.Errorf("the end of the build = %+v", got)
		}
	}
	wantCode(t, "a token that ended during the wait", (<-signedOut).err, cloudapi.CodeUnauthenticated)
	if left := h.app.logWaits.count(); left != 0 {
		t.Errorf("%d requests still count as waiting", left)
	}
}

func (w *logWaits) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.all
}

func TestWaitingLogRequestEndsWithTheServer(t *testing.T) {
	h := newAPIHarness(t, nil)
	client, build := h.client(t, h.alice, cloudapi.ScopeRead), h.newBuild(t)
	answered := make(chan error, 1)
	go func() {
		_, err := client.Logs(t.Context(), apiID(build.ID), cloudapi.LogQuery{Wait: 20 * time.Second})
		answered <- err
	}()
	for h.app.logWaits.count() == 0 {
		time.Sleep(time.Millisecond)
	}
	h.app.StopLaunches()
	select {
	case err := <-answered:
		h.must(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the request still waits although the server stops")
	}
}

func TestLogParts(t *testing.T) {
	h := newAPIHarness(t, nil)
	client, build := h.client(t, h.alice, cloudapi.ScopeRead), h.newBuild(t)
	lines := make([]string, 1200)
	for i := range lines {
		lines[i] = apiID(int64(i))
	}
	h.log(t, build, lines...)
	h.end(t, build, store.BuildSucceeded)
	read := func(q cloudapi.LogQuery) cloudapi.LogPage {
		t.Helper()
		page, err := client.Logs(t.Context(), apiID(build.ID), q)
		h.must(t, err)
		return page
	}
	if page := read(cloudapi.LogQuery{}); len(page.Lines) != 1000 || page.Done || page.Lines[0].Text != "0" {
		t.Errorf("start: %d lines, done %v", len(page.Lines), page.Done)
	} else if page = read(cloudapi.LogQuery{After: page.Next}); len(page.Lines) != 200 || !page.Done {
		t.Errorf("rest: %d lines, done %v", len(page.Lines), page.Done)
	}
	tail := read(cloudapi.LogQuery{Tail: 300})
	if len(tail.Lines) != 300 || tail.Lines[0].Text != "900" || !tail.Done {
		t.Fatalf("tail: %d lines from %+v, done %v", len(tail.Lines), tail.Lines[0], tail.Done)
	}
	if page := read(cloudapi.LogQuery{Before: tail.Lines[0].ID}); len(page.Lines) != 500 || page.Lines[0].Text != "400" || page.Lines[499].Text != "899" || page.Done {
		t.Errorf("before the tail: %d lines, done %v", len(page.Lines), page.Done)
	}
	if page := read(cloudapi.LogQuery{Tail: 5000}); len(page.Lines) != 1000 {
		t.Errorf("a long tail: %d lines", len(page.Lines))
	}

	// Long lines make shorter pages, so an answer fits into what a client reads.
	long := h.newBuild(t)
	h.log(t, long, strings.Repeat("a", 700<<10), strings.Repeat("b", 700<<10), strings.Repeat("c", 2<<20), "d")
	seen := ""
	h.end(t, long, store.BuildSucceeded)
	h.must(t, client.FollowLogs(t.Context(), apiID(long.ID), "", func(page cloudapi.LogPage) {
		for _, line := range page.Lines {
			seen += line.Text[:1]
		}
	}, func(err error) { t.Error(err) }))
	if seen != "abcd" {
		t.Errorf("long lines = %q", seen)
	}
	if page, err := client.Logs(t.Context(), apiID(long.ID), cloudapi.LogQuery{Tail: 3}); err != nil || len(page.Lines) != 1 || page.Lines[0].Text != "d" {
		t.Errorf("tail with long lines = %d lines, %v", len(page.Lines), err)
	}
	value, _ := h.token(t, h.alice, cloudapi.ScopeRead)
	for _, field := range []string{"after", "before", "tail", "wait"} {
		if status, refused := h.call(t, value, http.MethodGet, "/builds/"+apiID(build.ID)+"/logs?"+field+"=-1", ""); status != http.StatusBadRequest || refused.Field != field {
			t.Errorf("%s=-1 = %d %+v", field, status, refused)
		}
	}
}

// TestFailureExcerpt lets a build fail through the routes of the runner.
func TestFailureExcerpt(t *testing.T) {
	h := newAPIHarness(t, nil)
	client := h.client(t, h.alice, cloudapi.AppScopes...)
	started, err := client.StartBuild(t.Context(), apiID(h.team.ID), cloudapi.StartBuild{RepositoryID: "101", Ref: "main", Target: "linux_x64"}, cloudapi.NewIdempotencyKey())
	h.must(t, err)
	launch, session := h.machines.last(t).LaunchToken, strings.Repeat("a", 32)
	send := func(path, token, body string) {
		t.Helper()
		if status := h.runnerPost(t, path, token, body); status >= 300 {
			t.Fatalf("%s = %d", path, status)
		}
	}
	send(buildrunner.ClaimPath, launch, claimBody("a"))
	send(buildrunner.StartPath, launch, claimBody("a"))
	lines := []string{}
	for range 30 {
		lines = append(lines, "compiling")
	}
	lines = append(lines, "main.go:7:2: undefined: x", "Authorization: Bearer ghs_"+strings.Repeat("a", 36), "exit status 1")
	log, err := json.Marshal(buildrunner.Logs{Lines: lines})
	h.must(t, err)
	send(buildrunner.LogsPath, session, string(log))
	send(buildrunner.FinishPath, session, `{"succeeded": false, "reason": "nsgo build failed"}`)

	detail, err := client.Build(t.Context(), started.ID)
	h.must(t, err)
	excerpt := lineTexts(detail.FailureExcerpt)
	if detail.Status != cloudapi.BuildFailed || len(excerpt) != failureLines || excerpt[len(excerpt)-1] != "exit status 1" || !slices.Contains(excerpt, "main.go:7:2: undefined: x") {
		t.Fatalf("status %s with %q", detail.Status, excerpt)
	}
	if strings.Contains(strings.Join(excerpt, "\n"), "ghs_") {
		t.Fatal("the excerpt shows a token that the log masks")
	}
	tail, err := client.Logs(t.Context(), started.ID, cloudapi.LogQuery{Tail: failureLines})
	if err != nil || !slices.Equal(tail.Lines, detail.FailureExcerpt) {
		t.Errorf("the excerpt is not a part of the log: %v", err)
	}
	h.must(t, h.store.PruneBuildLogs(t.Context(), h.clock.AddDate(2, 0, 0)))
	if detail, err = client.Build(t.Context(), started.ID); err != nil || detail.FailureExcerpt == nil || len(detail.FailureExcerpt) != 0 {
		t.Errorf("the excerpt after the log is gone = %+v, %v", detail.FailureExcerpt, err)
	}
}

func TestFailurePart(t *testing.T) {
	log := func(lines ...string) (out []store.BuildLogLine) {
		for i, line := range lines {
			out = append(out, store.BuildLogLine{ID: int64(i + 1), Text: line})
		}
		return out
	}
	quiet := slices.Repeat([]string{"ok"}, 40)
	for name, tc := range map[string]struct {
		lines    []string
		from, to int64
	}{
		"one line":            {[]string{"stopped"}, 1, 1},
		"no error":            {quiet, 21, 40},
		"error at the end":    {append(slices.Clone(quiet), "Error: no space"), 22, 41},
		"error in the middle": {append(append(slices.Clone(quiet), "a.swift:3:4: error: x"), quiet...), 27, 46},
		"the last error":      {append([]string{"error: retry"}, append(slices.Clone(quiet), "fatal: gone")...), 23, 42},
		"a failed test":       {append([]string{"--- FAIL: TestX (0.0s)"}, quiet...), 1, 6},
		"no word of an error": {append([]string{"terrors and mirrors"}, quiet...), 22, 41},
	} {
		if from, to := failurePart(log(tc.lines...)); from != tc.from || to != tc.to {
			t.Errorf("%s: lines %d to %d, want %d to %d", name, from, to, tc.from, tc.to)
		}
	}
}

// contractServer is a server with a workspace where alice may start builds.
type contractServer struct {
	client                *cloudapi.Client
	workspace, repository string
	log                   func(build string, lines ...string)
	end                   func(build string, status cloudapi.BuildStatus)
	addPackage            func(build, name, text string)
	// hold makes a build wait for an approval.
	hold func(build string)
}

// TestClientAgainstServerAndSandbox runs the same steps against the real handlers and the sandbox, so clients that were tested with one work with the other.
func TestClientAgainstServerAndSandbox(t *testing.T) {
	t.Run("server", func(t *testing.T) {
		h := newAPIHarness(t, nil)
		h.app.cfg.BaseURL = h.server.URL
		build := func(id string) store.Build { return store.Build{ID: idOf(id)} }
		testContract(t, contractServer{
			client: h.client(t, h.alice, cloudapi.AppScopes...), workspace: apiID(h.team.ID), repository: "101",
			log:        func(id string, lines ...string) { h.log(t, build(id), lines...) },
			end:        func(id string, status cloudapi.BuildStatus) { h.end(t, build(id), store.BuildStatus(status)) },
			addPackage: func(id, name, text string) { h.newPackage(t, build(id), name, text) },
			hold:       func(id string) { h.hold(t, build(id)) },
		})
	})
	t.Run("sandbox", func(t *testing.T) {
		cloud := sandbox.New("alice")
		cloud.AddWorkspace(cloudapi.Workspace{
			WorkspaceRef: cloudapi.WorkspaceRef{ID: "1", Name: "Acme", Role: cloudapi.RoleOwner}, Plan: cloudapi.Plan{ID: "enterprise", Name: "Enterprise"},
		}, []cloudapi.Repository{{ID: "101", FullName: "acme/one", Private: true, DefaultBranch: "main"}}, []cloudapi.Target{
			{ID: "linux_x64", Name: "Linux", Pools: []cloudapi.Pool{cloudapi.PoolPlatform}}, {ID: "web", Name: "Web", Pools: []cloudapi.Pool{cloudapi.PoolPlatform}},
		})
		server := httptest.NewServer(cloud)
		t.Cleanup(server.Close)
		testContract(t, contractServer{
			client: cloudapi.New(server.URL, cloudapi.Options{Token: cloud.Token(cloudapi.AppScopes...)}), workspace: "1", repository: "101",
			log: func(id string, lines ...string) { cloud.UpdateBuild(id, nil, lines...) },
			end: func(id string, status cloudapi.BuildStatus) {
				cloud.UpdateBuild(id, func(b *cloudapi.BuildDetail) { b.Status = status })
			},
			addPackage: func(id, name, text string) {
				file := cloud.NewPackage(name, []byte(text), time.Now().Add(time.Hour))
				cloud.UpdateBuild(id, func(b *cloudapi.BuildDetail) { b.Packages = append(b.Packages, file) })
			},
			hold: func(id string) {
				cloud.UpdateBuild(id, func(b *cloudapi.BuildDetail) { b.Status = cloudapi.BuildAwaitingApproval })
			},
		})
	})
}

func testContract(t *testing.T, s contractServer) {
	ctx, c := t.Context(), s.client
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	refused := func(what string, err error, code cloudapi.Code, status int, field string) {
		t.Helper()
		got, ok := err.(*cloudapi.Error)
		if !ok || got.Code != code || got.Status != status || got.Field != field || got.RequestID == "" {
			t.Errorf("%s: %+v, want %d %s of %q", what, err, status, code, field)
		}
	}

	me, err := c.Me(ctx)
	must(err)
	if me.User.Login != "alice" || !slices.ContainsFunc(me.Workspaces, func(w cloudapi.WorkspaceRef) bool { return w.ID == s.workspace && w.Role == cloudapi.RoleOwner }) || me.Invitations == nil {
		t.Fatalf("me = %+v", me)
	}
	workspace, err := c.Workspace(ctx, s.workspace)
	must(err)
	if workspace.Name != "Acme" || workspace.Rights != (cloudapi.WorkspaceRights{Build: true, Approve: true, Manage: true}) || workspace.SigningPaused {
		t.Errorf("workspace = %+v", workspace)
	}
	repositories, err := c.Repositories(ctx, s.workspace)
	must(err)
	if len(repositories.Items) != 1 || !reflect.DeepEqual(repositories.Items[0], cloudapi.Repository{ID: s.repository, FullName: "acme/one", Private: true, DefaultBranch: "main"}) || repositories.Next != "" {
		t.Errorf("repositories = %+v", repositories)
	}
	targets, err := c.Targets(ctx, s.workspace)
	must(err)
	if !slices.ContainsFunc(targets.Items, func(target cloudapi.Target) bool {
		return target.ID == "linux_x64" && slices.Contains(target.Pools, cloudapi.PoolPlatform)
	}) {
		t.Errorf("targets = %+v", targets)
	}

	in, key := cloudapi.StartBuild{RepositoryID: s.repository, Ref: "main", Target: "linux_x64"}, cloudapi.NewIdempotencyKey()
	first, err := c.StartBuild(ctx, s.workspace, in, key)
	must(err)
	if first.ID == "" || first.Number == 0 || first.Workspace != s.workspace || first.Repository != "acme/one" || first.Ref != "main" || len(first.CommitSHA) != 40 || first.CreatedBy != "alice" ||
		first.Status.Ended() || first.Rights != (cloudapi.BuildRights{Cancel: true}) || first.FailureExcerpt == nil || first.Packages == nil {
		t.Errorf("started = %+v", first)
	}
	again, err := c.StartBuild(ctx, s.workspace, in, key)
	must(err)
	if again.ID != first.ID {
		t.Errorf("the same key started %s after %s", again.ID, first.ID)
	}
	change := func(edit func(*cloudapi.StartBuild)) cloudapi.StartBuild {
		changed := in
		edit(&changed)
		return changed
	}
	_, err = c.StartBuild(ctx, s.workspace, change(func(in *cloudapi.StartBuild) { in.Ref = "next" }), key)
	refused("another body", err, cloudapi.CodeIdempotencyConflict, http.StatusConflict, "")
	_, err = c.StartBuild(ctx, s.workspace, in, "")
	refused("no key", err, cloudapi.CodeInvalidField, http.StatusBadRequest, cloudapi.IdempotencyHeader)
	for _, tc := range []struct {
		what, field string
		edit        func(*cloudapi.StartBuild)
		code        cloudapi.Code
		status      int
	}{
		{"another repository", "repository_id", func(in *cloudapi.StartBuild) { in.RepositoryID = "999" }, cloudapi.CodeNotFound, 404},
		{"an unknown target", "target", func(in *cloudapi.StartBuild) { in.Target = "amiga" }, cloudapi.CodeTargetUnavailable, 400},
		{"a store package of a web app", "channel", func(in *cloudapi.StartBuild) { in.Target, in.Channel = "web", cloudapi.ChannelStore }, cloudapi.CodeInvalidField, 400},
		{"a folder outside", "app_dir", func(in *cloudapi.StartBuild) { in.AppDir = "../x" }, cloudapi.CodeInvalidField, 400},
		{"a broken ref", "ref", func(in *cloudapi.StartBuild) { in.Ref = "a..b" }, cloudapi.CodeInvalidField, 400},
		{"a missing ref", "ref", func(in *cloudapi.StartBuild) { in.Ref = "missing" }, cloudapi.CodeRefNotFound, 400},
	} {
		_, err := c.StartBuild(ctx, s.workspace, change(tc.edit), cloudapi.NewIdempotencyKey())
		refused(tc.what, err, tc.code, tc.status, tc.field)
	}

	s.log(first.ID, "one", "two", "three")
	tail, err := c.Logs(ctx, first.ID, cloudapi.LogQuery{Tail: 2})
	must(err)
	if !slices.Equal(lineTexts(tail.Lines), []string{"two", "three"}) || tail.Done || tail.Next != tail.Lines[1].ID {
		t.Fatalf("tail = %+v", tail)
	}
	before, err := c.Logs(ctx, first.ID, cloudapi.LogQuery{Before: tail.Lines[0].ID})
	must(err)
	if !slices.Equal(lineTexts(before.Lines), []string{"one"}) || before.Done {
		t.Errorf("before = %+v", before)
	}
	s.addPackage(first.ID, "one.deb", "package")
	seen, written := []string{}, make(chan struct{})
	go func() {
		defer close(written)
		s.log(first.ID, "four")
		s.end(first.ID, cloudapi.BuildSucceeded)
	}()
	must(c.FollowLogs(ctx, first.ID, tail.Next, func(page cloudapi.LogPage) { seen = append(seen, lineTexts(page.Lines)...) }, func(err error) { t.Error(err) }))
	<-written
	if !slices.Equal(seen, []string{"four"}) {
		t.Errorf("followed %v", seen)
	}

	done, err := c.Build(ctx, first.ID)
	must(err)
	if done.Status != cloudapi.BuildSucceeded || done.Rights != (cloudapi.BuildRights{Retry: true}) || len(done.Packages) != 1 || done.Packages[0].Name != "one.deb" || done.Packages[0].Size != 7 {
		t.Fatalf("ended = %+v", done)
	}
	_, err = c.CancelBuild(ctx, first.ID)
	refused("cancel after the end", err, cloudapi.CodeAlreadyEnded, http.StatusConflict, "")
	link, err := c.PackageLink(ctx, first.ID, done.Packages[0].ID, cloudapi.LinkDownload)
	must(err)
	if link.SHA256 != done.Packages[0].SHA256 || link.Size != 7 {
		t.Errorf("link = %+v", link)
	}
	download := func(header, value string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, link.URL, nil)
		must(err)
		req.Header.Set(header, value)
		resp, err := http.DefaultClient.Do(req)
		must(err)
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	if status, body := download("Accept", "*/*"); status != http.StatusOK || body != "package" {
		t.Errorf("download = %d %q", status, body)
	}
	if status, body := download("Range", "bytes=4-"); status != http.StatusPartialContent || body != "age" {
		t.Errorf("the end of a download = %d %q", status, body)
	}
	if status, _ := download("Authorization", "Bearer x"); status != http.StatusNotFound {
		t.Errorf("a download with a token = %d", status)
	}
	_, err = c.PackageLink(ctx, first.ID, "999", cloudapi.LinkDownload)
	refused("another package", err, cloudapi.CodeNotFound, http.StatusNotFound, "")
	_, err = c.PackageLink(ctx, first.ID, done.Packages[0].ID, "share")
	refused("another purpose", err, cloudapi.CodeInvalidField, http.StatusBadRequest, "purpose")

	retried, err := c.RetryBuild(ctx, first.ID, cloudapi.RetryBuild{SameCommit: true}, cloudapi.NewIdempotencyKey())
	must(err)
	if retried.ID == first.ID || retried.CommitSHA != first.CommitSHA || retried.Target != first.Target {
		t.Errorf("retried = %+v", retried)
	}
	cancelled, err := c.CancelBuild(ctx, retried.ID)
	must(err)
	if cancelled.Status != cloudapi.BuildCancelled || cancelled.Reason != "Cancelled by alice." || cancelled.CancelledBy != "alice" || !cancelled.Rights.Retry {
		t.Errorf("cancelled = %+v", cancelled)
	}
	list, err := c.Builds(ctx, s.workspace, cloudapi.BuildFilter{RepositoryID: s.repository, Mine: true, Status: []cloudapi.BuildStatus{cloudapi.BuildSucceeded, cloudapi.BuildCancelled}})
	must(err)
	if len(list.Items) != 2 || list.Items[0].ID != retried.ID || list.Items[1].ID != first.ID || list.Next != "" {
		t.Errorf("builds = %+v", list)
	}
	if none, err := c.Builds(ctx, s.workspace, cloudapi.BuildFilter{RepositoryID: "999"}); err != nil || none.Items == nil || len(none.Items) != 0 {
		t.Errorf("builds of another repository = %+v, %v", none, err)
	}
	for what, call := range map[string]func() error{
		"workspace": func() error { _, err := c.Workspace(ctx, "999"); return err },
		"builds":    func() error { _, err := c.Builds(ctx, "999", cloudapi.BuildFilter{}); return err },
		"build":     func() error { _, err := c.Build(ctx, "999"); return err },
		"log":       func() error { _, err := c.Logs(ctx, "999", cloudapi.LogQuery{}); return err },
		"retry": func() error {
			_, err := c.RetryBuild(ctx, "999", cloudapi.RetryBuild{}, cloudapi.NewIdempotencyKey())
			return err
		},
		"approval": func() error {
			_, err := c.ApproveBuild(ctx, "999", cloudapi.Approval{})
			return err
		},
		"rejection": func() error {
			_, err := c.RejectBuild(ctx, "999", cloudapi.Approval{})
			return err
		},
	} {
		refused("another "+what, call(), cloudapi.CodeNotFound, http.StatusNotFound, "")
	}

	waiting := func() (cloudapi.BuildDetail, cloudapi.Approval) {
		t.Helper()
		build, err := c.RetryBuild(ctx, first.ID, cloudapi.RetryBuild{SameCommit: true}, cloudapi.NewIdempotencyKey())
		must(err)
		s.hold(build.ID)
		build, err = c.Build(ctx, build.ID)
		must(err)
		if build.Status != cloudapi.BuildAwaitingApproval || !build.Rights.Approve || !build.Rights.Cancel {
			t.Errorf("waiting = %+v", build)
		}
		return build, cloudapi.Approval{CommitSHA: build.CommitSHA, Target: build.Target, Channel: build.Channel}
	}
	build, decision := waiting()
	_, err = c.ApproveBuild(ctx, build.ID, cloudapi.Approval{CommitSHA: build.CommitSHA, Target: "web"})
	refused("an approval of something else", err, cloudapi.CodeApprovalMismatch, http.StatusConflict, "")
	for range 2 {
		approved, err := c.ApproveBuild(ctx, build.ID, decision)
		must(err)
		if approved.Status == cloudapi.BuildAwaitingApproval || approved.Status.Ended() || approved.ApprovedBy != "alice" || approved.Rights.Approve {
			t.Errorf("approved = %+v", approved)
		}
	}
	_, err = c.RejectBuild(ctx, build.ID, decision)
	refused("a rejection after the approval", err, cloudapi.CodeApprovalMismatch, http.StatusConflict, "")
	build, decision = waiting()
	decision.Reason = "Wrong\n branch"
	for range 2 {
		rejected, err := c.RejectBuild(ctx, build.ID, decision)
		must(err)
		if rejected.Status != cloudapi.BuildCancelled || rejected.Reason != "Rejected by alice: Wrong branch" || rejected.Rejection == nil || *rejected.Rejection != (cloudapi.Rejection{By: "alice", Reason: "Wrong branch"}) || rejected.CancelledBy != "" {
			t.Errorf("rejected = %+v", rejected)
		}
	}
	_, err = c.ApproveBuild(ctx, build.ID, decision)
	refused("an approval after the rejection", err, cloudapi.CodeAlreadyEnded, http.StatusConflict, "")
	must(c.RevokeToken(ctx, cloudapi.CurrentToken))
	_, err = c.Me(ctx)
	refused("after the sign-out", err, cloudapi.CodeUnauthenticated, http.StatusUnauthorized, "")
}
