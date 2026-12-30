package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestMemoryBuildMachines(t *testing.T)   { testBuildMachines(t, NewMemory()) }
func TestPostgresBuildMachines(t *testing.T) { testBuildMachines(t, testStore(t)) }

func testBuildMachines(t *testing.T, st Store) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	user, err := st.UpsertUser(ctx, 931, "machine-user", "", "")
	must(err)
	workspace, err := st.PersonalWorkspace(ctx, user.ID)
	must(err)
	create := func() Build {
		t.Helper()
		b, err := st.CreateBuild(ctx, Build{WorkspaceID: workspace.ID, UserID: user.ID, Repository: "acme/app", Ref: "main", CommitSHA: "abc", AppDir: ".",
			Target: "linux_x64", HostOS: OSLinux, Pool: PoolPlatform, CreditsPerMinute: 1}, BuildLimits{Credits: -1, Builds: -1, MaxMinutes: 5}, MonthStart(now), now)
		must(err)
		return b
	}
	launch := func(token string, platform int, at time.Time) (Build, error) {
		return st.LaunchNextBuild(ctx, workspace.ID, Launch{WorkspaceMax: 5, PlatformMax: platform, TokenHash: token, RunnerSuffix: token}, at)
	}
	build := create()

	first, err := launch("t1", 1, now)
	must(err)
	must(st.PlaceBuildMachine(ctx, first.RunnerID, "zone-a", "e2-standard-4"))
	machine, err := st.BuildMachine(ctx, first.RunnerID)
	must(err)
	if machine.BuildID != build.ID || machine.Zone != "zone-a" || machine.MachineType != "e2-standard-4" || !machine.CreatedAt.Equal(now) || machine.LaunchedAt != nil || !machine.Needed {
		t.Fatalf("machine = %+v", machine)
	}
	must(st.BuildMachineLaunched(ctx, first.RunnerID, now.Add(time.Second)))
	if machine, err = st.BuildMachine(ctx, first.RunnerID); err != nil || machine.LaunchedAt == nil {
		t.Fatalf("machine = %+v, %v", machine, err)
	}
	if left, _ := st.UnneededBuildMachines(ctx); len(left) != 0 {
		t.Fatalf("a machine in use is not needed: %+v", left)
	}

	later := now.Add(3 * time.Minute)
	if _, err := st.RequeueBuild(ctx, build.ID, "labic-build-other", later, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("requeued for another machine: %v", err)
	}
	queued, err := st.RequeueBuild(ctx, build.ID, first.RunnerID, later, true)
	must(err)
	if queued.Status != BuildQueued || queued.LaunchAttempts != 1 || queued.RunnerID != "" || queued.LaunchedAt != nil || queued.NotBefore == nil || !queued.NotBefore.Equal(later) {
		t.Fatalf("queued = %+v", queued)
	}
	if _, err := st.ClaimBuild(ctx, "t1", "session", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the old machine claimed the build: %v", err)
	}
	left, err := st.UnneededBuildMachines(ctx)
	must(err)
	if len(left) != 1 || left[0].Name != first.RunnerID {
		t.Fatalf("unneeded = %+v", left)
	}
	if _, err := launch("t2", 5, later.Add(-time.Second)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("launched before its time: %v", err)
	}
	// A machine takes a slot of the platform until it is gone.
	if _, err := launch("t2", 1, later); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a machine that still exists has no slot: %v", err)
	}
	must(st.BuildMachineDeleted(ctx, first.RunnerID, later))
	must(st.BuildMachineDeleted(ctx, first.RunnerID, later.Add(time.Hour)))
	if machine, err = st.BuildMachine(ctx, first.RunnerID); err != nil || machine.DeletedAt == nil || !machine.DeletedAt.Equal(later) {
		t.Fatalf("machine = %+v, %v", machine, err)
	}
	second, err := launch("t2", 1, later)
	must(err)
	if second.ID != build.ID || second.RunnerID == first.RunnerID || second.RunnerReleased {
		t.Fatalf("second launch = %+v", second)
	}
	if queued, err = st.RequeueBuild(ctx, build.ID, second.RunnerID, later, false); err != nil || queued.LaunchAttempts != 1 {
		t.Fatalf("an uncounted launch = %+v, %v", queued, err)
	}
	must(st.BuildMachineDeleted(ctx, second.RunnerID, later))

	// A build with a waiting time lets the next one pass, and a claimed build keeps its machine.
	third, err := launch("t3", 5, later)
	must(err)
	if _, err := st.ClaimBuild(ctx, "t3", "session", later); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RequeueBuild(ctx, build.ID, third.RunnerID, later, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a running build went back to the queue: %v", err)
	}

	// Nothing starts during a pause.
	next := create()
	if pause, err := st.BuildPause(ctx); err != nil || pause.Reason != "" {
		t.Fatalf("pause = %+v, %v", pause, err)
	}
	must(st.SetBuildPause(ctx, "GitHub is down.", later))
	must(st.SetBuildPause(ctx, "Compute Engine is down.", later))
	if pause, err := st.BuildPause(ctx); err != nil || pause.Reason != "Compute Engine is down." || !pause.ChangedAt.Equal(later) {
		t.Fatalf("pause = %+v, %v", pause, err)
	}
	if _, err := launch("t4", 5, later); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a build started during a pause: %v", err)
	}
	must(st.SetBuildPause(ctx, "", later))
	if started, err := launch("t4", 5, later); err != nil || started.ID != next.ID {
		t.Fatalf("after the pause = %+v, %v", started, err)
	}
	if _, err := st.BuildMachine(ctx, "labic-build-unknown"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown machine = %v", err)
	}
}

// The control plane holds its own lock while it launches.
func TestPostgresLaunchBesideTheServerLock(t *testing.T) {
	st := testStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	lock, err := st.LockServer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	if _, err := st.LaunchNextBuild(ctx, 1, Launch{WorkspaceMax: 1, PlatformMax: 1, TokenHash: "t", RunnerSuffix: "aa"}, time.Now()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("launch = %v", err)
	}
}

// Production had 042 before 030 existed.
func TestLowerMigrationIsPending(t *testing.T) {
	names, err := migrationNames()
	if err != nil {
		t.Fatal(err)
	}
	const late = "030_build_machines.sql"
	applied := slices.DeleteFunc(slices.Clone(names), func(name string) bool { return name == late })
	if !slices.Contains(applied, "042_runner_machines.sql") {
		t.Fatalf("migrations = %v", names)
	}
	schema := compareSchema(names, applied)
	if !slices.Equal(schema.Pending, []string{late}) || schema.known() != nil {
		t.Fatalf("schema = %+v", schema)
	}
}

func TestPostgresLowerMigrationRunsLater(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	user, err := st.UpsertUser(ctx, 941, "early", "", "")
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := st.PersonalWorkspace(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	host, err := st.CreateBuildHost(ctx, BuildHost{Name: "mac", OS: OSMacOS}, "early", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.pool.Exec(ctx, `
		drop table build_machines, build_pause;
		alter table builds drop column launch_attempts, drop column not_before;
		delete from schema_migrations where version = '030_build_machines.sql'`); err != nil {
		t.Fatal(err)
	}
	insert := func(status, runner string, released bool, hostID any) {
		t.Helper()
		if _, err := st.pool.Exec(ctx, `
			insert into builds (workspace_id, user_id, repository_github_id, repository, installation_github_id, private, git_ref, commit_sha, target,
				credits_per_minute, max_minutes, retention_days, status, runner_id, runner_released, host_id, created_at, launched_at)
			values ($1, $2, 7, 'acme/app', 10, false, 'main', 'abc', 'linux_x64', 1, 5, 7, $3, $4, $5, $6, $7, $7)`,
			workspace.ID, user.ID, status, runner, released, hostID, now); err != nil {
			t.Fatal(err)
		}
	}
	insert("queued", "", false, nil)
	insert("running", "labic-build-running", false, nil)
	insert("failed", "labic-build-left", false, nil)
	insert("failed", "labic-build-gone", true, nil)
	insert("running", "labic-build-host", false, host.ID)

	schema, err := st.Schema(ctx)
	if err != nil || !slices.Equal(schema.Pending, []string{"030_build_machines.sql"}) || len(schema.Unknown) != 0 {
		t.Fatalf("schema = %+v, %v", schema, err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if schema, err = st.Schema(ctx); err != nil || schema.Current() != nil {
		t.Fatalf("schema = %+v, %v", schema, err)
	}
	if running, err := st.BuildMachine(ctx, "labic-build-running"); err != nil || !running.Needed || running.LaunchedAt == nil {
		t.Fatalf("running machine = %+v, %v", running, err)
	}
	if left, err := st.UnneededBuildMachines(ctx); err != nil || len(left) != 1 || left[0].Name != "labic-build-left" {
		t.Fatalf("unneeded = %+v, %v", left, err)
	}
	for _, name := range []string{"labic-build-gone", "labic-build-host"} {
		if _, err := st.BuildMachine(ctx, name); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s has a record: %v", name, err)
		}
	}
}

// TestPostgresMigrationsInEitherOrder migrates an empty database, and one with the tables of 042 that the lower numbers were added to later. Both must have the same columns.
func TestPostgresMigrationsInEitherOrder(t *testing.T) {
	base := testStore(t)
	ctx := context.Background()
	names, err := migrationNames()
	if err != nil {
		t.Fatal(err)
	}
	late := []string{"030_build_machines.sql", "031_runner_protocol.sql", "032_signing_policy.sql", "038_usage_limits.sql", "040_signing_results.sql", "043_default_branches.sql"}
	columns := map[string][]string{}
	for _, schema := range []string{"migrate_empty", "migrate_after_042"} {
		if _, err := base.pool.Exec(ctx, "drop schema if exists "+schema+" cascade; create schema "+schema); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { base.pool.Exec(context.Background(), "drop schema if exists "+schema+" cascade") })
		config := base.pool.Config()
		config.ConnConfig.RuntimeParams["search_path"] = schema
		pool, err := pgxpool.NewWithConfig(ctx, config)
		if err != nil {
			t.Fatal(err)
		}
		// This runs before the schema is dropped.
		t.Cleanup(pool.Close)
		if schema == "migrate_after_042" {
			if _, err := pool.Exec(ctx, `create table schema_migrations (version text primary key, applied_at timestamptz not null default now())`); err != nil {
				t.Fatal(err)
			}
			for _, name := range names {
				if slices.Contains(late, name) {
					continue
				}
				body, err := migrations.ReadFile("migrations/" + name)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := pool.Exec(ctx, string(body)); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				if _, err := pool.Exec(ctx, `insert into schema_migrations (version) values ($1)`, name); err != nil {
					t.Fatal(err)
				}
			}
			if state, err := readSchema(ctx, pool); err != nil || !slices.Equal(state.Pending, late) {
				t.Fatalf("schema = %+v, %v", state, err)
			}
		}
		if err := Migrate(ctx, pool); err != nil {
			t.Fatalf("%s: %v", schema, err)
		}
		rows, err := pool.Query(ctx, `
			select concat_ws(' ', table_name, column_name, data_type, is_nullable, replace(column_default, current_schema() || '.', ''))
			from information_schema.columns where table_schema = current_schema() order by 1`)
		if err != nil {
			t.Fatal(err)
		}
		if columns[schema], err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(columns["migrate_empty"], columns["migrate_after_042"]) {
		t.Fatalf("columns differ:\n%q\n%q", columns["migrate_empty"], columns["migrate_after_042"])
	}
	for _, table := range []string{"repositories", "workspace_repositories"} {
		if !slices.Contains(columns["migrate_empty"], table+" default_branch text NO ''::text") {
			t.Errorf("%s has no default branch: %q", table, columns["migrate_empty"])
		}
	}
}
