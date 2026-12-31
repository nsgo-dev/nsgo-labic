package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

func TestMemoryPackageStorage(t *testing.T)   { testPackageStorage(t, NewMemory()) }
func TestPostgresPackageStorage(t *testing.T) { testPackageStorage(t, testStore(t)) }

func testPackageStorage(t *testing.T, st Store) {
	ctx := context.Background()
	month := MonthStart(runnerTime)
	launch, workspaceID := newLaunching(t, st, 961)
	run := func(token string) Build {
		t.Helper()
		launch(token)
		build, err := st.ClaimBuild(ctx, token, token, runnerTime)
		if err != nil {
			t.Fatal(err)
		}
		return build
	}
	limits := ArtifactLimits{Bytes: 1000, Files: 50, Packages: PackageLimits{Stored: 1000, Downloaded: 500}, PeriodStart: month}
	reserve := func(b Build, name string, size int64) (BuildArtifact, error) {
		return st.ReserveBuildArtifact(ctx, BuildArtifact{BuildID: b.ID, Name: name, Size: size, SHA256: name, StorageKey: fmt.Sprintf("%d/%s", b.ID, name), ExpiresAt: runnerTime.Add(24 * time.Hour)}, limits)
	}
	stored := func(want int64) {
		t.Helper()
		if u, err := st.PackageUsage(ctx, workspaceID, month); err != nil || u.Stored != want {
			t.Fatalf("stored = %+v, %v, want %d", u, err, want)
		}
	}
	refused := func(err error, parts ...string) {
		t.Helper()
		var quota *QuotaError
		if !errors.As(err, &quota) || quota.Code != cloudapi.CodePackagesExhausted {
			t.Fatalf("not refused for the packages: %v", err)
		}
		for _, part := range parts {
			if !strings.Contains(quota.Reason, part) {
				t.Fatalf("%q does not say %q", quota.Reason, part)
			}
		}
	}

	first, second := run("s1"), run("s2")
	kept, err := reserve(first, "kept", 600)
	if err != nil {
		t.Fatal(err)
	}
	// A repeated announcement reserves nothing more, also when nothing else fits.
	if again, err := reserve(first, "kept", 600); err != nil || again.ID != kept.ID {
		t.Fatalf("again = %+v, %v", again, err)
	}
	stored(600)
	_, err = reserve(second, "big", 401)
	refused(err, "big", "larger plan")
	if _, err := reserve(second, "left", 400); err != nil {
		t.Fatal(err)
	}
	stored(1000)
	_, err = reserve(first, "more", 0)
	refused(err, "all of the")
	if again, err := reserve(first, "kept", 600); err != nil || again.ID != kept.ID {
		t.Fatalf("a full workspace refused a repeated announcement: %+v, %v", again, err)
	}
	if err := st.CommitBuildArtifact(ctx, kept.ID, runnerTime.AddDate(0, 0, 7)); err != nil {
		t.Fatal(err)
	}
	stored(1000)

	// The upload of the second build failed, so its place is free when it ends.
	if _, _, err := st.FinishBuild(ctx, second.ID, BuildFailed, "upload failed", runnerTime); err != nil {
		t.Fatal(err)
	}
	stored(600)
	third := run("s3")
	next, err := reserve(third, "next", 400)
	if err != nil {
		t.Fatal(err)
	}
	// So is the place of a package that is deleted while its build runs.
	if err := st.DeleteBuildArtifact(ctx, next.ID); err != nil {
		t.Fatal(err)
	}
	stored(600)

	// A workspace over a lower limit keeps its packages and cannot add one.
	limits.Packages.Stored = 100
	_, err = reserve(third, "over", 1)
	refused(err)
	if packages, err := st.BuildArtifacts(ctx, first.ID); err != nil || len(packages) != 1 {
		t.Fatalf("packages = %+v, %v", packages, err)
	}

	limits.Packages.Stored = 0
	for _, add := range [][2]int64{{300, 0}, {0, 150}, {49, 0}} {
		if err := st.AddPackageDownload(ctx, workspaceID, month, add[0], add[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.AddPackageDownload(ctx, workspaceID, month.AddDate(0, -1, 0), 5000, 0); err != nil {
		t.Fatal(err)
	}
	if u, err := st.PackageUsage(ctx, workspaceID, month); err != nil || u.Served != 349 || u.Linked != 150 || u.Downloaded() != 499 {
		t.Fatalf("usage = %+v, %v", u, err)
	}
	if _, err := reserve(third, "last", 1); err != nil {
		t.Fatal(err)
	}
	if err := st.AddPackageDownload(ctx, workspaceID, month, 1, 0); err != nil {
		t.Fatal(err)
	}
	_, err = reserve(third, "none", 1)
	refused(err, "next month")
}

func TestMemoryParallelReservations(t *testing.T)   { testParallelReservations(t, NewMemory()) }
func TestPostgresParallelReservations(t *testing.T) { testParallelReservations(t, testStore(t)) }

// Ten builds want the last bytes at the same time, and four of them fit.
func testParallelReservations(t *testing.T, st Store) {
	ctx := context.Background()
	launch, workspaceID := newLaunching(t, st, 962)
	builds := []Build{}
	for i := range 10 {
		token := fmt.Sprintf("p%d", i)
		launch(token)
		build, err := st.ClaimBuild(ctx, token, token, runnerTime)
		if err != nil {
			t.Fatal(err)
		}
		builds = append(builds, build)
	}
	results := make([]error, len(builds))
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i, build := range builds {
		wg.Go(func() {
			<-start
			_, results[i] = st.ReserveBuildArtifact(ctx, BuildArtifact{BuildID: build.ID, Name: "app", Size: 100, SHA256: "a", StorageKey: fmt.Sprint(i), ExpiresAt: runnerTime.Add(time.Hour)},
				ArtifactLimits{Bytes: 1000, Files: 5, Packages: PackageLimits{Stored: 499}, PeriodStart: MonthStart(runnerTime)})
		})
	}
	close(start)
	wg.Wait()
	fit := 0
	for _, err := range results {
		var quota *QuotaError
		if err == nil {
			fit++
		} else if !errors.As(err, &quota) {
			t.Fatal(err)
		}
	}
	if u, err := st.PackageUsage(ctx, workspaceID, MonthStart(runnerTime)); err != nil || fit != 4 || u.Stored != 400 {
		t.Fatalf("%d fit, usage = %+v, %v", fit, u, err)
	}
}

func TestMemoryMachineBudget(t *testing.T)   { testMachineBudget(t, NewMemory()) }
func TestPostgresMachineBudget(t *testing.T) { testMachineBudget(t, testStore(t)) }

func testMachineBudget(t *testing.T, st Store) {
	ctx := context.Background()
	user, err := st.UpsertUser(ctx, 963, "budget-user", "", "")
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := st.PersonalWorkspace(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	const minutes = 30
	launch := func(token string, budget MachineTime, at time.Time) (Build, error) {
		t.Helper()
		waiting, err := st.BuildsByWorkspace(ctx, workspace.ID, BuildFilter{Statuses: []BuildStatus{BuildQueued}, Limit: 1})
		if err != nil {
			t.Fatal(err)
		}
		if len(waiting) == 0 {
			if _, err := st.CreateBuild(ctx, Build{WorkspaceID: workspace.ID, UserID: user.ID, Repository: "acme/app", Ref: "main", CommitSHA: "abc", AppDir: ".",
				Target: "linux_x64", HostOS: OSLinux, Pool: PoolPlatform, CreditsPerMinute: 1, RetentionDays: 7}, BuildLimits{Credits: -1, Builds: -1, MaxMinutes: minutes}, MonthStart(at), at); err != nil {
				t.Fatal(err)
			}
		}
		return st.LaunchNextBuild(ctx, workspace.ID, Launch{WorkspaceMax: 50, PlatformMax: 50, TokenHash: token, RunnerSuffix: token, Budget: budget}, at)
	}
	use := func(at time.Time, want MachineUse) {
		t.Helper()
		if got, err := st.MachineUse(ctx, at); err != nil || got != want {
			t.Fatalf("machine use = %+v, %v, want %+v", got, err, want)
		}
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	// A machine starts at 23:50 on the ninth and holds an hour: ten minutes of that day, and 50 of the next.
	late := time.Date(2026, 12, 9, 23, 50, 0, 0, time.UTC)
	first, err := launch("b1", MachineTime{Day: 10 * time.Minute}, late)
	must(err)
	must(st.BuildMachineLaunched(ctx, first.RunnerID, late))
	use(late, MachineUse{Reserved: MachineTime{Day: 10 * time.Minute, Month: time.Hour}})
	noon := time.Date(2026, 12, 10, 0, 5, 0, 0, time.UTC)
	use(noon, MachineUse{Used: MachineTime{Day: 5 * time.Minute, Month: 15 * time.Minute}, Reserved: MachineTime{Day: 50 * time.Minute, Month: time.Hour}})

	// The next build needs an hour beside those 50 minutes.
	for _, budget := range []MachineTime{{Day: 109 * time.Minute}, {Month: 119 * time.Minute}, {Day: 109 * time.Minute, Month: 500 * time.Hour}} {
		if _, err := launch("b2", budget, noon); !errors.Is(err, ErrNotFound) {
			t.Fatalf("launched over the budget %+v: %v", budget, err)
		}
	}
	use(noon, MachineUse{Used: MachineTime{Day: 5 * time.Minute, Month: 15 * time.Minute}, Reserved: MachineTime{Day: 50 * time.Minute, Month: time.Hour}})
	// A machine that ended early gives back the rest.
	must(st.BuildMachineDeleted(ctx, first.RunnerID, noon))
	use(noon.Add(time.Hour), MachineUse{Used: MachineTime{Day: 5 * time.Minute, Month: 15 * time.Minute}, Reserved: MachineTime{Day: 5 * time.Minute, Month: 15 * time.Minute}})
	second, err := launch("b2", MachineTime{Day: 65 * time.Minute, Month: 75 * time.Minute}, noon)
	must(err)
	// A machine that the cloud never made costs nothing.
	must(st.BuildMachineDeleted(ctx, second.RunnerID, noon.Add(20*time.Minute)))
	use(noon.Add(time.Hour), MachineUse{Used: MachineTime{Day: 5 * time.Minute, Month: 15 * time.Minute}, Reserved: MachineTime{Day: 5 * time.Minute, Month: 15 * time.Minute}})
	// Without a budget nothing holds a build back, and the next month starts at zero.
	if _, err := launch("b3", MachineTime{}, noon); err != nil {
		t.Fatal(err)
	}
	use(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 1, 0), MachineUse{Used: MachineTime{Day: 0, Month: 0}, Reserved: MachineTime{}})
}

func TestMemoryParallelBudget(t *testing.T)   { testParallelBudget(t, NewMemory()) }
func TestPostgresParallelBudget(t *testing.T) { testParallelBudget(t, testStore(t)) }

// Launches of different workspaces cannot both take the last hour.
func testParallelBudget(t *testing.T, st Store) {
	ctx := context.Background()
	workspaces := []int64{}
	for i := range 6 {
		user, err := st.UpsertUser(ctx, int64(9700+i), fmt.Sprintf("budget-user-%d", i), "", "")
		if err != nil {
			t.Fatal(err)
		}
		workspace, err := st.PersonalWorkspace(ctx, user.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.CreateBuild(ctx, Build{WorkspaceID: workspace.ID, UserID: user.ID, Repository: "acme/app", Ref: "main", CommitSHA: "abc", AppDir: ".",
			Target: "linux_x64", HostOS: OSLinux, Pool: PoolPlatform, CreditsPerMinute: 1, RetentionDays: 7}, BuildLimits{Credits: -1, Builds: -1, MaxMinutes: 30}, MonthStart(runnerTime), runnerTime); err != nil {
			t.Fatal(err)
		}
		workspaces = append(workspaces, workspace.ID)
	}
	results := make([]error, len(workspaces))
	var wg sync.WaitGroup
	for i, id := range workspaces {
		wg.Go(func() {
			token := fmt.Sprintf("q%d", i)
			_, results[i] = st.LaunchNextBuild(ctx, id, Launch{WorkspaceMax: 5, PlatformMax: 50, TokenHash: token, RunnerSuffix: token, Budget: MachineTime{Day: 150 * time.Minute}}, runnerTime)
		})
	}
	wg.Wait()
	started := 0
	for _, err := range results {
		if err == nil {
			started++
		} else if !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
	}
	if started != 2 {
		t.Fatalf("%d builds started in a budget for two", started)
	}
}

func TestMemoryBuildSent(t *testing.T)   { testBuildSent(t, NewMemory()) }
func TestPostgresBuildSent(t *testing.T) { testBuildSent(t, testStore(t)) }

func testBuildSent(t *testing.T, st Store) {
	ctx := context.Background()
	launch, workspaceID := newLaunching(t, st, 964)
	build := launch("launch")
	sent := func(want int64) {
		t.Helper()
		if got, err := st.BuildByID(ctx, workspaceID, build.ID); err != nil || got.SentBytes != want {
			t.Fatalf("sent = %d, %v, want %d", got.SentBytes, err, want)
		}
	}
	set := func(bytes int64) {
		t.Helper()
		if err := st.SetBuildSent(ctx, build.ID, bytes); err != nil {
			t.Fatal(err)
		}
	}
	set(5)
	sent(0)
	if _, err := st.ClaimBuild(ctx, "launch", "session", runnerTime); err != nil {
		t.Fatal(err)
	}
	set(7)
	sent(7)
	if _, _, err := st.FinishBuild(ctx, build.ID, BuildSucceeded, "", runnerTime); err != nil {
		t.Fatal(err)
	}
	set(9)
	sent(7)
}

func TestSizeText(t *testing.T) {
	for bytes, want := range map[int64]string{0: "0 MiB", 1: "1 MiB", 5 << 20: "5 MiB", 1<<30 - 1<<20: "1023 MiB", 1<<30 - 1: "1 GiB", 1 << 30: "1 GiB", 1<<30 + 1: "1.1 GiB", 5 << 30: "5 GiB", 1<<40 - 1: "1024 GiB", 1 << 40: "1 TiB", 3 << 39: "1.5 TiB", 1<<41 + 1: "2.1 TiB"} {
		if got := SizeText(bytes); got != want {
			t.Errorf("SizeText(%d) = %q, want %q", bytes, got, want)
		}
	}
}

func TestPostgresCostsOfMonth(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	launch, workspaceID := newLaunching(t, st, 965)
	month := MonthStart(runnerTime)
	build := launch("launch")
	for _, step := range []error{
		st.BuildMachineLaunched(ctx, build.RunnerID, runnerTime),
		func() error { _, err := st.ClaimBuild(ctx, "launch", "session", runnerTime); return err }(),
	} {
		if step != nil {
			t.Fatal(step)
		}
	}
	artifact, err := st.ReserveBuildArtifact(ctx, BuildArtifact{BuildID: build.ID, Name: "app", Size: 1 << 30, SHA256: "a", StorageKey: "k", ExpiresAt: runnerTime.Add(time.Hour)}, ArtifactLimits{Bytes: 1 << 40, Files: 5})
	if err != nil {
		t.Fatal(err)
	}
	// Two commits of one package count it once.
	for range 2 {
		if err := st.CommitBuildArtifact(ctx, artifact.ID, runnerTime.AddDate(0, 0, 7)); err != nil {
			t.Fatal(err)
		}
	}
	// The retention starts when the build ends, so a build that runs has stored nothing for a day yet.
	if running, _, err := st.CostsOfMonth(ctx, month, runnerTime.Add(time.Minute)); err != nil || len(running) != 1 || running[0].StoredGiBDays != 0 || running[0].Machine != time.Minute {
		t.Fatalf("costs of a running build = %+v, %v", running, err)
	}
	if err := st.SetBuildSent(ctx, build.ID, 2<<30); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.FinishBuild(ctx, build.ID, BuildSucceeded, "", runnerTime.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := st.BuildMachineDeleted(ctx, build.RunnerID, runnerTime.Add(12*time.Minute)); err != nil {
		t.Fatal(err)
	}
	// The package expired and is gone. What it took until then still counts.
	if err := st.DeleteBuildArtifact(ctx, artifact.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.AddPackageDownload(ctx, workspaceID, month, 30, 12); err != nil {
		t.Fatal(err)
	}

	check := func(start, now time.Time, want []BuildCost) {
		t.Helper()
		got, _, err := st.CostsOfMonth(ctx, start, now)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("costs = %+v, want %+v", got, want)
		}
	}
	cost := BuildCost{WorkspaceID: workspaceID, Workspace: "runner-user-965", Plan: "", Target: "linux_x64", Builds: 1, Machine: 12 * time.Minute, StoredGiBDays: 7, Sent: 2 << 30}
	check(month, month.AddDate(0, 1, 5), []BuildCost{cost})
	cost.StoredGiBDays = 1
	check(month, runnerTime.Add(24*time.Hour+10*time.Minute), []BuildCost{cost})
	check(month.AddDate(0, 1, 0), month.AddDate(0, 2, 0), []BuildCost{})
	_, downloads, err := st.CostsOfMonth(ctx, month, runnerTime)
	if err != nil || !slices.Equal(downloads, []DownloadCost{{WorkspaceID: workspaceID, Workspace: "runner-user-965", Served: 30, Linked: 12}}) {
		t.Fatalf("downloads = %+v, %v", downloads, err)
	}
}

// TestPostgresUsageLimitsRunsLater adds 038 to a database that has every other migration and a stored package.
func TestPostgresUsageLimitsRunsLater(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	const name = "038_usage_limits.sql"
	launch, workspaceID := newLaunching(t, st, 966)
	build := launch("launch")
	if _, err := st.pool.Exec(ctx, `
		alter table builds drop column package_bytes, drop column sent_bytes;
		drop table package_downloads;
		delete from schema_migrations where version = '`+name+`'`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.pool.Exec(ctx, `insert into build_artifacts (build_id, name, size, sha256, storage_key, expires_at, pending)
		values ($1, 'a', 3, 'a', 'k1', $2, false), ($1, 'b', 4, 'b', 'k2', $2, false), ($1, 'c', 5, 'c', 'k3', $2, true)`, build.ID, runnerTime); err != nil {
		t.Fatal(err)
	}
	if schema, err := st.Schema(ctx); err != nil || !slices.Equal(schema.Pending, []string{name}) || len(schema.Unknown) != 0 {
		t.Fatalf("schema = %+v, %v", schema, err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var size int64
	if err := st.pool.QueryRow(ctx, `select package_bytes from builds where id = $1`, build.ID).Scan(&size); err != nil || size != 7 {
		t.Fatalf("package bytes = %d, %v", size, err)
	}
	if u, err := st.PackageUsage(ctx, workspaceID, MonthStart(runnerTime)); err != nil || u != (PackageUsage{Stored: 7}) {
		t.Fatalf("usage = %+v, %v", u, err)
	}
}
