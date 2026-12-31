package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

func TestMemoryBuilds(t *testing.T)   { testBuilds(t, NewMemory()) }
func TestPostgresBuilds(t *testing.T) { testBuilds(t, testStore(t)) }

func TestMemoryBuildFilters(t *testing.T)   { testBuildFilters(t, NewMemory()) }
func TestPostgresBuildFilters(t *testing.T) { testBuildFilters(t, testStore(t)) }

func testBuildFilters(t *testing.T, st Store) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	alice, err := st.UpsertUser(ctx, 951, "filter-alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUser(ctx, 952, "filter-bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	mine, err := st.PersonalWorkspace(ctx, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	ids := []int64{}
	add := func(repository int64, target string, user int64, ended BuildStatus) {
		t.Helper()
		b, err := st.CreateBuild(ctx, Build{WorkspaceID: mine.ID, UserID: user, RepositoryGitHubID: repository, Repository: "acme/app", Ref: "main", CommitSHA: "abc",
			AppDir: ".", Target: target, HostOS: OSLinux, Pool: PoolPlatform}, BuildLimits{Credits: -1, Builds: -1, MaxMinutes: 1}, now, now)
		if err == nil && ended != "" {
			_, _, err = st.FinishBuild(ctx, b.ID, ended, "", now)
		}
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, b.ID)
	}
	add(7, "web", alice.ID, BuildFailed)
	add(8, "web", alice.ID, BuildCancelled)
	add(7, "linux_x64", bob.ID, BuildFailed)
	add(7, "web", bob.ID, BuildCancelled)
	add(7, "web", alice.ID, BuildFailed)
	add(7, "web", alice.ID, "")
	for name, tc := range map[string]struct {
		filter BuildFilter
		want   []int
	}{
		"all":        {BuildFilter{Limit: 10}, []int{5, 4, 3, 2, 1, 0}},
		"limit":      {BuildFilter{Limit: 2}, []int{5, 4}},
		"cursor":     {BuildFilter{Before: ids[4], Limit: 2}, []int{3, 2}},
		"repository": {BuildFilter{RepositoryGitHubID: 8, Limit: 10}, []int{1}},
		"target":     {BuildFilter{Target: "linux_x64", Limit: 10}, []int{2}},
		"statuses":   {BuildFilter{Statuses: []BuildStatus{BuildCancelled, BuildQueued}, Limit: 10}, []int{5, 3, 1}},
		"user":       {BuildFilter{UserID: bob.ID, Limit: 10}, []int{3, 2}},
		"together":   {BuildFilter{RepositoryGitHubID: 7, Target: "web", Statuses: []BuildStatus{BuildFailed}, UserID: alice.ID, Before: ids[4], Limit: 1}, []int{0}},
	} {
		list, err := st.BuildsByWorkspace(ctx, mine.ID, tc.filter)
		if err != nil {
			t.Fatal(err)
		}
		got := []int{}
		for _, b := range list {
			got = append(got, slices.Index(ids, b.ID))
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s = %v, want %v", name, got, tc.want)
		}
	}
}

// testBuilds runs the same contract against both stores.
func testBuilds(t *testing.T, st Store) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	period := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	alice, err := st.UpsertUser(ctx, 901, "build-alice", "", "")
	must(err)
	bob, err := st.UpsertUser(ctx, 902, "build-bob", "", "")
	must(err)

	mine, err := st.PersonalWorkspace(ctx, alice.ID)
	must(err)
	other, err := st.PersonalWorkspace(ctx, bob.ID)
	must(err)

	limits := BuildLimits{Credits: 50, Builds: 4, MaxMinutes: 30}
	spec := Build{WorkspaceID: mine.ID, UserID: alice.ID, CreatedBy: "build-alice", RepositoryGitHubID: 7, Repository: "acme/app", InstallationGitHubID: 10,
		Private: true, Ref: "main", CommitSHA: "abc", AppDir: ".", Target: "linux_x64", HostOS: OSLinux, Pool: PoolPlatform, CreditsPerMinute: 1, RetentionDays: 7, OnPush: true}
	first, err := st.CreateBuild(ctx, spec, limits, period, now)
	must(err)
	second, err := st.CreateBuild(ctx, spec, limits, period, now)
	must(err)
	if first.Status != BuildQueued || !first.OnPush || first.MaxMinutes != 30 || second.MaxMinutes != 20 {
		t.Fatalf("first = %+v second = %+v", first, second)
	}
	var quota *QuotaError
	if _, err := st.CreateBuild(ctx, spec, limits, period, now); !errors.As(err, &quota) {
		t.Fatalf("a build passed the reserved allowance: %v", err)
	}

	launched, err := st.LaunchNextBuild(ctx, mine.ID, Launch{WorkspaceMax: 1, PlatformMax: 10, TokenHash: "launch-1", RunnerSuffix: "aa"}, now)
	must(err)
	if launched.ID != first.ID || launched.Status != BuildLaunching || launched.RunnerID != buildRunnerID(first.ID, "aa") {
		t.Fatalf("launched = %+v", launched)
	}
	if _, err := st.LaunchNextBuild(ctx, mine.ID, Launch{WorkspaceMax: 1, PlatformMax: 10, TokenHash: "launch-2", RunnerSuffix: "bb"}, now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("user concurrency ignored: %v", err)
	}
	if _, err := st.LaunchNextBuild(ctx, mine.ID, Launch{WorkspaceMax: 5, PlatformMax: 1, TokenHash: "launch-2", RunnerSuffix: "bb"}, now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("platform concurrency ignored: %v", err)
	}

	claimed, err := st.ClaimBuild(ctx, "launch-1", "session-1", now)
	must(err)
	if claimed.Status != BuildRunning || claimed.ClaimedAt == nil {
		t.Fatalf("claimed = %+v", claimed)
	}
	if _, err := st.ClaimBuild(ctx, "launch-1", "session-x", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("launch token used twice: %v", err)
	}
	if _, err := st.TouchBuild(ctx, "session-1", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	must(st.AppendBuildLogs(ctx, first.ID, []string{"one", "two", "three"}, 2))
	lines, err := st.BuildLogsAfter(ctx, first.ID, 0, 10)
	must(err)
	if len(lines) != 2 || lines[0].Text != "two" || lines[1].Text != "three" {
		t.Fatalf("logs = %+v", lines)
	}
	if more, _ := st.BuildLogsAfter(ctx, first.ID, lines[0].ID, 10); len(more) != 1 || more[0].Text != "three" {
		t.Fatalf("logs after = %+v", more)
	}

	artifact := BuildArtifact{BuildID: first.ID, Name: "app.deb", Size: 3, SHA256: "x", StorageKey: "k1", ExpiresAt: now.Add(time.Hour)}
	artifact, err = st.ReserveBuildArtifact(ctx, artifact, ArtifactLimits{Bytes: 3, Files: 1})
	must(err)
	if expired, _ := st.ExpiredBuildArtifacts(ctx, now); len(expired) != 0 {
		t.Fatalf("expired early: %+v", expired)
	}
	expired, err := st.ExpiredBuildArtifacts(ctx, now.Add(time.Hour))
	must(err)
	if len(expired) != 1 || expired[0].StorageKey != "k1" {
		t.Fatalf("expired = %+v", expired)
	}
	must(st.DeleteBuildArtifact(ctx, artifact.ID))
	if left, _ := st.BuildArtifacts(ctx, first.ID); len(left) != 0 {
		t.Fatalf("artifacts = %+v", left)
	}

	done, changed, err := st.FinishBuild(ctx, first.ID, BuildSucceeded, "", now.Add(61*time.Second))
	must(err)
	if !changed || done.BilledMinutes != 2 || done.BilledCredits != 2 {
		t.Fatalf("done = %+v changed = %v", done, changed)
	}
	if again, changed, _ := st.FinishBuild(ctx, first.ID, BuildFailed, "late", now.Add(time.Hour)); changed || again.Status != BuildSucceeded {
		t.Fatalf("finished twice: %+v", again)
	}
	if _, err := st.TouchBuild(ctx, "session-1", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("session outlived the build: %v", err)
	}
	unneeded, err := st.UnneededBuildMachines(ctx)
	must(err)
	if len(unneeded) != 1 || unneeded[0].BuildID != first.ID || unneeded[0].Name != launched.RunnerID || unneeded[0].BuildEndedAt == nil || !unneeded[0].BuildEndedAt.Equal(now.Add(61*time.Second)) {
		t.Fatalf("unneeded = %+v", unneeded)
	}
	must(st.BuildMachineDeleted(ctx, unneeded[0].Name, now))
	if unneeded, _ = st.UnneededBuildMachines(ctx); len(unneeded) != 0 {
		t.Fatalf("still there: %+v", unneeded)
	}
	if done, err = st.BuildByID(ctx, mine.ID, first.ID); err != nil || !done.RunnerReleased {
		t.Fatalf("released = %+v, %v", done, err)
	}

	// A platform fault before the claim costs neither credits nor a build.
	_, err = st.LaunchNextBuild(ctx, mine.ID, Launch{WorkspaceMax: 1, PlatformMax: 10, TokenHash: "launch-2", RunnerSuffix: "bb"}, now)
	must(err)
	if _, _, err := st.FinishBuild(ctx, second.ID, BuildError, "launch failed", now); err != nil {
		t.Fatal(err)
	}
	usage, err := st.BuildUsage(ctx, mine.ID, period)
	must(err)
	if usage != (BuildUsage{Builds: 1, Credits: 2}) {
		t.Fatalf("usage = %+v", usage)
	}
	if next, _ := st.BuildUsage(ctx, mine.ID, period.AddDate(0, 1, 0)); next != (BuildUsage{}) {
		t.Fatalf("usage carried over: %+v", next)
	}
	if _, err := st.CreateBuild(ctx, spec, BuildLimits{Credits: -1, Builds: 1, MaxMinutes: 5}, period, now); !errors.As(err, &quota) {
		t.Fatalf("build count ignored: %v", err)
	}

	if _, err := st.BuildByID(ctx, other.ID, first.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob read alice's build: %v", err)
	}
	if _, _, err := st.BuildForMember(ctx, bob.ID, first.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob read alice's build by membership: %v", err)
	}
	if got, role, err := st.BuildForMember(ctx, alice.ID, first.ID); err != nil || got.ID != first.ID || got.CreatedBy != "build-alice" || role != RoleOwner {
		t.Fatalf("member build = %+v, %s, %v", got, role, err)
	}
	if list, _ := st.BuildsByWorkspace(ctx, other.ID, BuildFilter{Limit: 10}); len(list) != 0 {
		t.Fatalf("bob lists %+v", list)
	}
	list, err := st.BuildsByWorkspace(ctx, mine.ID, BuildFilter{Limit: 10})
	must(err)
	if len(list) != 2 || list[0].ID != second.ID {
		t.Fatalf("list = %+v", list)
	}
	if open, _ := st.OpenBuilds(ctx); len(open) != 0 {
		t.Fatalf("open = %+v", open)
	}

	must(st.PruneBuildLogs(ctx, now.AddDate(0, 0, 6)))
	if lines, _ := st.BuildLogsAfter(ctx, first.ID, 0, 10); len(lines) != 2 {
		t.Fatalf("logs pruned early: %+v", lines)
	}
	must(st.PruneBuildLogs(ctx, now.AddDate(0, 0, 8)))
	if lines, _ := st.BuildLogsAfter(ctx, first.ID, 0, 10); len(lines) != 0 {
		t.Fatalf("logs kept: %+v", lines)
	}

	secret := BuildSecret{WorkspaceID: mine.ID, RepositoryGitHubID: 7, Kind: "env", Name: "NSGO_KEY_PASSWORD", Ciphertext: []byte("one"), UpdatedAt: now}
	must(st.SetBuildSecret(ctx, secret))
	expires := now.AddDate(1, 0, 0)
	secret.Ciphertext, secret.Detail, secret.ExpiresAt = []byte("two"), "Example", &expires
	must(st.SetBuildSecret(ctx, secret))
	secrets, err := st.BuildSecrets(ctx, mine.ID, 7)
	must(err)
	if len(secrets) != 1 || secrets[0].KeyID != "" || len(secrets[0].WrappedKey) != 0 || string(secrets[0].Ciphertext) != "two" || secrets[0].Detail != "Example" || secrets[0].ExpiresAt == nil || !secrets[0].ExpiresAt.Equal(expires) {
		t.Fatalf("secrets = %+v", secrets)
	}
	// A rotation that read an old value must not overwrite a newer one.
	replacement := secrets[0]
	replacement.Ciphertext, replacement.KeyID, replacement.WrappedKey = []byte("stale"), "stale-key", []byte("stale-data-key")
	must(st.ReplaceBuildSecretCiphertext(ctx, []byte("one"), replacement))
	if all, err := st.AllBuildSecrets(ctx); err != nil || len(all) != 1 || string(all[0].Ciphertext) != "two" || all[0].KeyID != "" {
		t.Fatalf("after a late rotation: %+v, %v", all, err)
	}
	replacement.Ciphertext, replacement.KeyID, replacement.WrappedKey = []byte("three"), "key", []byte("data-key")
	must(st.ReplaceBuildSecretCiphertext(ctx, []byte("two"), replacement))
	all, err := st.AllBuildSecrets(ctx)
	if err != nil || len(all) != 1 || string(all[0].Ciphertext) != "three" || all[0].KeyID != "key" || string(all[0].WrappedKey) != "data-key" || all[0].Detail != "Example" {
		t.Fatalf("all secrets = %+v, %v", all, err)
	}
	// A new value under a local key drops the wrapped data key of the old one.
	secret.Ciphertext = []byte("four")
	must(st.SetBuildSecret(ctx, secret))
	if all, err := st.AllBuildSecrets(ctx); err != nil || len(all) != 1 || string(all[0].Ciphertext) != "four" || all[0].KeyID != "" || len(all[0].WrappedKey) != 0 {
		t.Fatalf("replaced secret = %+v, %v", all, err)
	}
	if leaked, _ := st.BuildSecrets(ctx, other.ID, 7); len(leaked) != 0 {
		t.Fatalf("bob reads %+v", leaked)
	}
	if _, err := st.DeleteBuildSecret(ctx, other.ID, secrets[0].ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob deleted alice's secret: %v", err)
	}
	if _, err := st.DeleteBuildSecret(ctx, mine.ID, secrets[0].ID); err != nil {
		t.Fatal(err)
	}
}

func TestMemoryBuildHosts(t *testing.T)   { testBuildHosts(t, NewMemory()) }
func TestPostgresBuildHosts(t *testing.T) { testBuildHosts(t, testStore(t)) }

func testBuildHosts(t *testing.T, st Store) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	user, err := st.UpsertUser(ctx, 921, "host-user", "", "")
	must(err)
	one, err := st.CreateWorkspace(ctx, user.ID, "One", now)
	must(err)
	two, err := st.CreateWorkspace(ctx, user.ID, "Two", now)
	must(err)
	shared, err := st.CreateBuildHost(ctx, BuildHost{Name: "mac-1", OS: OSMacOS}, "shared", now)
	must(err)
	private, err := st.CreateBuildHost(ctx, BuildHost{WorkspaceID: two.ID, Name: "own", OS: OSMacOS}, "private", now)
	must(err)
	if shared.Pool() != PoolPlatform || private.Pool() != PoolSelf {
		t.Fatalf("pools = %s, %s", shared.Pool(), private.Pool())
	}
	if _, err := st.TouchBuildHost(ctx, "guess", 1, "v", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown token = %v", err)
	}
	if seen, err := st.TouchBuildHost(ctx, "shared", 2, "v1", now); err != nil || seen.ID != shared.ID || seen.Slots != 2 || seen.LastSeenAt == nil {
		t.Fatalf("host = %+v, %v", seen, err)
	}

	create := func(workspace int64, os string, pool BuildPool, rate int64) Build {
		t.Helper()
		b, err := st.CreateBuild(ctx, Build{WorkspaceID: workspace, UserID: user.ID, RepositoryGitHubID: 7, Repository: "acme/app",
			Ref: "main", CommitSHA: "abc", AppDir: ".", Target: "ios", Channel: "store", HostOS: os, Pool: pool, CreditsPerMinute: rate, RetentionDays: 7,
		}, BuildLimits{Credits: 1000, Builds: 100, MaxMinutes: 10}, now.AddDate(0, 0, -9), now)
		must(err)
		return b
	}
	linux := create(one.ID, OSLinux, PoolPlatform, 1)
	mac := create(two.ID, OSMacOS, PoolPlatform, 6)
	own := create(two.ID, OSMacOS, PoolSelf, 0)
	if own.MaxMinutes != 10 || own.Channel != "store" {
		t.Fatalf("own = %+v", own)
	}

	if queue, err := st.BuildQueue(ctx, OSMacOS, PoolPlatform, 0); err != nil || len(queue.Workspaces) != 1 || queue.Workspaces[0].ID != two.ID {
		t.Fatalf("waiting for the shared host = %+v, %v", queue, err)
	}
	launch := func(token string) Launch {
		return Launch{WorkspaceMax: 5, PlatformMax: 1, TokenHash: token, RunnerSuffix: "aa"}
	}
	if _, err := st.LaunchHostBuild(ctx, one.ID, private, launch("t0"), now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a private host took another workspace's build: %v", err)
	}
	if _, err := st.LaunchNextBuild(ctx, two.ID, launch("t0"), now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the launcher took a host build: %v", err)
	}
	got, err := st.LaunchHostBuild(ctx, two.ID, shared, launch("t1"), now)
	must(err)
	if got.ID != mac.ID || got.HostID != shared.ID || got.Status != BuildLaunching {
		t.Fatalf("shared host got %+v", got)
	}
	second := create(one.ID, OSMacOS, PoolPlatform, 6)
	if _, err := st.LaunchHostBuild(ctx, 0, shared, launch("t2"), now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("platform limit ignored: %v", err)
	}
	if _, _, err := st.FinishBuild(ctx, second.ID, BuildCancelled, "", now); err != nil {
		t.Fatal(err)
	}
	// The platform limit does not hold back a workspace's own hosts.
	got, err = st.LaunchHostBuild(ctx, two.ID, private, launch("t3"), now)
	must(err)
	if got.ID != own.ID || got.HostID != private.ID {
		t.Fatalf("private host got %+v", got)
	}
	if _, _, err := st.FinishBuild(ctx, mac.ID, BuildFailed, "", now); err != nil {
		t.Fatal(err)
	}
	if left, _ := st.UnneededBuildMachines(ctx); len(left) != 0 {
		t.Fatalf("the launcher must not clean up host machines: %+v", left)
	}
	if left, _ := st.HostBuilds(ctx, shared.ID); len(left) != 1 || left[0].ID != mac.ID {
		t.Fatalf("host builds = %+v", left)
	}
	must(st.MarkBuildReleased(ctx, mac.ID))
	if left, _ := st.HostBuilds(ctx, shared.ID); len(left) != 0 {
		t.Fatalf("host builds = %+v", left)
	}
	if got, err = st.LaunchNextBuild(ctx, one.ID, launch("t4"), now); err != nil || got.ID != linux.ID || got.HostID != 0 {
		t.Fatalf("launcher got %+v, %v", got, err)
	}

	if _, err := st.RevokeBuildHost(ctx, 0, private.ID, now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the platform revoked a private host: %v", err)
	}
	if _, err := st.RevokeBuildHost(ctx, two.ID, private.ID, now); err != nil {
		t.Fatal(err)
	}
	if left, err := st.RevokedHostBuilds(ctx); err != nil || len(left) != 1 || left[0].ID != own.ID {
		t.Fatalf("builds of revoked hosts = %+v, %v", left, err)
	}
	if _, err := st.TouchBuildHost(ctx, "private", 1, "v", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a revoked host is active: %v", err)
	}
	if hosts, _ := st.BuildHosts(ctx, two.ID); len(hosts) != 0 {
		t.Fatalf("hosts = %+v", hosts)
	}
	if hosts, _ := st.BuildHosts(ctx, 0); len(hosts) != 1 || hosts[0].ID != shared.ID {
		t.Fatalf("platform hosts = %+v", hosts)
	}
}

// A build that is cancelled while another request starts it must not run.
func TestPostgresCancelledBuildIsNotLaunched(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	now := time.Now()
	user, err := st.UpsertUser(ctx, 903, "build-carol", "", "")
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := st.PersonalWorkspace(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	build, err := st.CreateBuild(ctx, Build{WorkspaceID: workspace.ID, UserID: user.ID, Repository: "acme/app", Ref: "main", CommitSHA: "abc", AppDir: ".",
		Target: "linux_x64", HostOS: OSLinux, Pool: PoolPlatform, CreditsPerMinute: 1}, BuildLimits{Credits: -1, Builds: -1, MaxMinutes: 5}, MonthStart(now), now)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := st.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `update builds set status = 'cancelled' where id = $1`, build.ID); err != nil {
		t.Fatal(err)
	}
	launched := make(chan error, 1)
	go func() {
		_, err := st.LaunchNextBuild(ctx, workspace.ID, Launch{WorkspaceMax: 1, PlatformMax: 1, TokenHash: "race", RunnerSuffix: "aa"}, now)
		launched <- err
	}()
	// Wait until the launch waits for the row.
	for waiting := 0; waiting == 0; time.Sleep(10 * time.Millisecond) {
		if err := st.pool.QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock' and query like '%update builds set status = ''launching''%'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-launched:
			t.Fatalf("the launch did not wait: %v", err)
		default:
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-launched; !errors.Is(err, ErrNotFound) {
		t.Fatalf("a cancelled build was launched: %v", err)
	}
}

// TestPostgresSigningPauseLocksBuildsFirst holds a build as a launch does, which locks the workspace next.
func TestPostgresSigningPauseLocksBuildsFirst(t *testing.T) {
	st := testStore(t)
	ctx := t.Context()
	c := newQueueCase(t, st, "one")
	c.add("one", OSLinux, 1)
	b, err := c.launch(st, queueLimits(1, 1))
	c.must(err)
	_, err = st.RequeueBuild(ctx, b.ID, b.RunnerID, c.now.Add(time.Minute), false)
	c.must(err)
	tx, err := st.pool.Begin(ctx)
	c.must(err)
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `update builds set status = 'launching' where id = $1`, b.ID)
	c.must(err)
	resumed := make(chan error, 1)
	go func() { resumed <- st.SetSigningPause(ctx, b.WorkspaceID, false, c.now) }()
	for waiting := 0; waiting == 0; time.Sleep(10 * time.Millisecond) {
		c.must(st.pool.QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock' and query like '%signing_changed_at = $3%'`).Scan(&waiting))
		select {
		case err := <-resumed:
			t.Fatalf("the end of the pause did not wait for the build: %v", err)
		default:
		}
	}
	if _, err := tx.Exec(ctx, `select 1 from workspaces where id = $1 for update nowait`, b.WorkspaceID); err != nil {
		t.Fatalf("a launch and the end of a pause wait for each other: %v", err)
	}
	c.must(tx.Commit(ctx))
	c.must(<-resumed)
}

func TestBuildChargeIsCappedAndRoundsUp(t *testing.T) {
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	b := Build{ClaimedAt: &start, MaxMinutes: 10}
	for _, tc := range []struct {
		status BuildStatus
		after  time.Duration
		want   int64
	}{
		{BuildSucceeded, 0, 1},
		{BuildSucceeded, time.Minute, 1},
		{BuildFailed, time.Minute + time.Second, 2},
		{BuildCancelled, 3 * time.Minute, 3},
		{BuildFailed, time.Hour, 10},
		{BuildError, time.Hour, 0},
	} {
		if got := buildCharge(b, tc.status, start.Add(tc.after)); got != tc.want {
			t.Errorf("%s after %s = %d, want %d", tc.status, tc.after, got, tc.want)
		}
	}
	seen := start.Add(4 * time.Minute)
	b.LastSeenAt = &seen
	if got := buildCharge(b, BuildFailed, start.Add(8*time.Minute)); got != 4 {
		t.Errorf("a lost runner was charged %d minutes, want 4", got)
	}
	if got := buildCharge(b, BuildSucceeded, start.Add(8*time.Minute)); got != 8 {
		t.Errorf("a build that reported success was charged %d minutes, want 8", got)
	}
	if got := buildCharge(Build{MaxMinutes: 10}, BuildCancelled, start); got != 0 {
		t.Errorf("unclaimed build charged %d", got)
	}
}
