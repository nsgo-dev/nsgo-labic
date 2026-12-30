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
)

var runnerTime = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

// newLaunching returns a function that creates a build and launches it with a token.
func newLaunching(t *testing.T, st Store, githubID int64) (launch func(token string) Build, workspaceID int64) {
	t.Helper()
	ctx := context.Background()
	user, err := st.UpsertUser(ctx, githubID, fmt.Sprintf("runner-user-%d", githubID), "", "")
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := st.PersonalWorkspace(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	return func(token string) Build {
		t.Helper()
		_, err := st.CreateBuild(ctx, Build{WorkspaceID: workspace.ID, UserID: user.ID, Repository: "acme/app", Ref: "main", CommitSHA: "abc", AppDir: ".",
			Target: "linux_x64", HostOS: OSLinux, Pool: PoolPlatform, CreditsPerMinute: 1, RetentionDays: 7}, BuildLimits{Credits: -1, Builds: -1, MaxMinutes: 30}, MonthStart(runnerTime), runnerTime)
		if err != nil {
			t.Fatal(err)
		}
		build, err := st.LaunchNextBuild(ctx, workspace.ID, Launch{WorkspaceMax: 50, PlatformMax: 50, TokenHash: token, RunnerSuffix: token}, runnerTime)
		if err != nil {
			t.Fatal(err)
		}
		return build
	}, workspace.ID
}

func TestMemoryClaimIsRepeatable(t *testing.T)   { testClaimIsRepeatable(t, NewMemory()) }
func TestPostgresClaimIsRepeatable(t *testing.T) { testClaimIsRepeatable(t, testStore(t)) }

func testClaimIsRepeatable(t *testing.T, st Store) {
	ctx := context.Background()
	launch, _ := newLaunching(t, st, 951)
	build := launch("launch-1")
	for range 2 {
		offered, err := st.OfferBuild(ctx, "launch-1", "session-1")
		if err != nil || offered.ID != build.ID || offered.Status != BuildLaunching || offered.ClaimedAt != nil {
			t.Fatalf("offered = %+v, %v", offered, err)
		}
	}
	// Someone else with the launch token gets nothing, before and after the start.
	if _, err := st.OfferBuild(ctx, "launch-1", "session-2"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("offered twice: %v", err)
	}
	if _, err := st.ClaimBuild(ctx, "launch-1", "session-2", runnerTime); !errors.Is(err, ErrNotFound) {
		t.Fatalf("claimed by another machine: %v", err)
	}
	if _, err := st.TouchBuild(ctx, "session-1", runnerTime); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a build that did not start has a session: %v", err)
	}
	later := runnerTime.Add(2 * time.Minute)
	claimed, err := st.ClaimBuild(ctx, "launch-1", "session-1", later)
	if err != nil || claimed.Status != BuildRunning || !claimed.ClaimedAt.Equal(later) {
		t.Fatalf("claimed = %+v, %v", claimed, err)
	}
	for _, session := range []string{"session-1", "session-2"} {
		if _, err := st.OfferBuild(ctx, "launch-1", session); !errors.Is(err, ErrNotFound) {
			t.Fatalf("the launch token works after the start: %v", err)
		}
	}
	if _, err := st.TouchBuild(ctx, "session-1", later); err != nil {
		t.Fatal(err)
	}

	// A machine that was given up on can neither start nor ask again, and the next one can.
	build = launch("launch-2")
	if _, err := st.OfferBuild(ctx, "launch-2", "session-3"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RequeueBuild(ctx, build.ID, build.RunnerID, runnerTime, true); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LaunchNextBuild(ctx, build.WorkspaceID, Launch{WorkspaceMax: 50, PlatformMax: 50, TokenHash: "launch-3", RunnerSuffix: "3"}, runnerTime); err != nil {
		t.Fatal(err)
	}
	if _, err := st.OfferBuild(ctx, "launch-2", "session-3"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("offered to a machine that was given up on: %v", err)
	}
	if _, err := st.ClaimBuild(ctx, "launch-2", "session-3", runnerTime); !errors.Is(err, ErrNotFound) {
		t.Fatalf("claimed by a machine that was given up on: %v", err)
	}
	if _, err := st.OfferBuild(ctx, "launch-3", "session-4"); err != nil {
		t.Fatal(err)
	}
	if next, err := st.ClaimBuild(ctx, "launch-3", "session-4", runnerTime); err != nil || next.ID != build.ID {
		t.Fatalf("next = %+v, %v", next, err)
	}
}

func TestMemoryUploads(t *testing.T)   { testUploads(t, NewMemory()) }
func TestPostgresUploads(t *testing.T) { testUploads(t, testStore(t)) }

func testUploads(t *testing.T, st Store) {
	ctx := context.Background()
	launch, _ := newLaunching(t, st, 952)
	build := launch("launch")
	limits := ArtifactLimits{Bytes: 100, Files: 3}
	digest := strings.Repeat("a", 64)
	reserve := func(name string, size int64, digest, key string, life time.Duration) (BuildArtifact, error) {
		return st.ReserveBuildArtifact(ctx, BuildArtifact{BuildID: build.ID, Name: name, Size: size, SHA256: digest, StorageKey: key, ExpiresAt: runnerTime.Add(life)}, limits)
	}
	if _, err := reserve("app.deb", 60, digest, "k0", time.Hour); !errors.Is(err, ErrNotFound) {
		t.Fatalf("reserved for a build that does not run: %v", err)
	}
	if _, err := st.ClaimBuild(ctx, "launch", "session", runnerTime); err != nil {
		t.Fatal(err)
	}
	first, err := reserve("app.deb", 60, digest, "k1", time.Hour)
	if err != nil || !first.Pending || first.StorageKey != "k1" {
		t.Fatalf("first = %+v, %v", first, err)
	}
	// The same package again keeps its key.
	again, err := reserve("app.deb", 60, digest, "k2", 2*time.Hour)
	if err != nil || again.ID != first.ID || again.StorageKey != "k1" || !again.Pending || !again.ExpiresAt.Equal(runnerTime.Add(2*time.Hour)) {
		t.Fatalf("again = %+v, %v", again, err)
	}
	for name, change := range map[string]struct {
		size   int64
		digest string
	}{"size": {61, digest}, "digest": {60, strings.Repeat("b", 64)}} {
		if _, err := reserve("app.deb", change.size, change.digest, "k2", time.Hour); !errors.Is(err, ErrConflict) {
			t.Errorf("another %s = %v", name, err)
		}
	}
	// A pending package counts towards the limit, and nobody sees it.
	var quota *QuotaError
	if _, err := reserve("big.deb", 41, digest, "k2", time.Hour); !errors.As(err, &quota) || !strings.Contains(quota.Reason, "big.deb") {
		t.Fatalf("over the limit = %v", err)
	}
	if _, err := reserve("fits.deb", 40, digest, "k2", time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := reserve("empty.txt", 0, digest, "k3", time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := reserve("fourth.txt", 0, digest, "k4", time.Hour); !errors.As(err, &quota) {
		t.Fatalf("a fourth file = %v", err)
	}
	if stored, err := st.BuildArtifacts(ctx, build.ID); err != nil || len(stored) != 0 {
		t.Fatalf("stored = %+v, %v", stored, err)
	}
	if found, err := st.BuildArtifact(ctx, build.ID, "app.deb"); err != nil || found.ID != first.ID || !found.Pending {
		t.Fatalf("found = %+v, %v", found, err)
	}
	if _, err := st.BuildArtifact(ctx, build.ID, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing = %v", err)
	}

	if err := st.SetBuildFault(ctx, build.ID); err != nil {
		t.Fatal(err)
	}
	if touched, err := st.TouchBuild(ctx, "session", runnerTime); err != nil || !touched.PlatformFault {
		t.Fatalf("touched = %+v, %v", touched, err)
	}
	keep := runnerTime.AddDate(0, 0, 7)
	if err := st.CommitBuildArtifact(ctx, first.ID, keep); err != nil {
		t.Fatal(err)
	}
	if touched, err := st.TouchBuild(ctx, "session", runnerTime); err != nil || touched.PlatformFault {
		t.Fatalf("touched = %+v, %v", touched, err)
	}
	if stored, err := st.BuildArtifacts(ctx, build.ID); err != nil || len(stored) != 1 || stored[0].Name != "app.deb" || stored[0].Pending || !stored[0].ExpiresAt.Equal(keep) {
		t.Fatalf("stored = %+v, %v", stored, err)
	}
	// A repeated announcement cannot shorten the life of a stored package.
	if again, err := reserve("app.deb", 60, digest, "k9", time.Hour); err != nil || again.Pending || !again.ExpiresAt.Equal(keep) {
		t.Fatalf("again = %+v, %v", again, err)
	}

	if _, _, err := st.FinishBuild(ctx, build.ID, BuildFailed, "stopped", runnerTime.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	fits, err := st.BuildArtifact(ctx, build.ID, "fits.deb")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CommitBuildArtifact(ctx, fits.ID, keep); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stored after the end: %v", err)
	}
	expired, err := st.ExpiredBuildArtifacts(ctx, runnerTime.Add(3*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{}
	for _, artifact := range expired {
		keys = append(keys, artifact.StorageKey)
	}
	if slices.Sort(keys); !slices.Equal(keys, []string{"k2", "k3"}) {
		t.Fatalf("expired = %v", keys)
	}
}

func TestMemoryUploadsTakeTurns(t *testing.T)   { testUploadsTakeTurns(t, NewMemory()) }
func TestPostgresUploadsTakeTurns(t *testing.T) { testUploadsTakeTurns(t, testStore(t)) }

func testUploadsTakeTurns(t *testing.T, st Store) {
	ctx := context.Background()
	launch, _ := newLaunching(t, st, 953)
	build := launch("launch")
	if _, err := st.ClaimBuild(ctx, "launch", "session", runnerTime); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make([]error, 8)
	for i := range results {
		wg.Go(func() {
			_, results[i] = st.ReserveBuildArtifact(ctx, BuildArtifact{BuildID: build.ID, Name: fmt.Sprint(i), Size: 40, SHA256: "a", StorageKey: fmt.Sprint(i), ExpiresAt: runnerTime},
				ArtifactLimits{Bytes: 100, Files: 50})
		})
	}
	wg.Wait()
	reserved := 0
	for _, err := range results {
		var quota *QuotaError
		if err == nil {
			reserved++
		} else if !errors.As(err, &quota) {
			t.Fatal(err)
		}
	}
	if reserved != 2 {
		t.Fatalf("reserved %d packages of 40 in 100", reserved)
	}
}

func TestMemoryPlatformFault(t *testing.T)   { testPlatformFault(t, NewMemory()) }
func TestPostgresPlatformFault(t *testing.T) { testPlatformFault(t, testStore(t)) }

func testPlatformFault(t *testing.T, st Store) {
	ctx := context.Background()
	launch, workspaceID := newLaunching(t, st, 954)
	for i, tc := range []struct {
		fault  bool
		status BuildStatus
		want   BuildStatus
		billed int64
	}{
		{false, BuildFailed, BuildFailed, 3},
		{true, BuildFailed, BuildError, 0},
		{true, BuildSucceeded, BuildSucceeded, 3},
		{true, BuildCancelled, BuildCancelled, 3},
	} {
		token := fmt.Sprintf("launch-%d", i)
		build := launch(token)
		if _, err := st.ClaimBuild(ctx, token, "session-"+token, runnerTime); err != nil {
			t.Fatal(err)
		}
		end := runnerTime.Add(3 * time.Minute)
		if tc.fault {
			if err := st.SetBuildFault(ctx, build.ID); err != nil {
				t.Fatal(err)
			}
		}
		ended, changed, err := st.FinishBuild(ctx, build.ID, tc.status, "why", end)
		if err != nil || !changed || ended.Status != tc.want || ended.BilledCredits != tc.billed || (ended.Reason == faultReason) != (tc.want == BuildError) {
			t.Fatalf("%+v ended as %+v, %v", tc, ended, err)
		}
	}
	// The build that ended by a fault of the platform does not use up one of the month.
	if usage, err := st.BuildUsage(ctx, workspaceID, MonthStart(runnerTime)); err != nil || usage.Builds != 3 || usage.Credits != 9 {
		t.Fatalf("usage = %+v, %v", usage, err)
	}
}

// TestPostgresRunnerProtocolRunsLater adds 031 to a database that has every other migration and a stored package.
func TestPostgresRunnerProtocolRunsLater(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	const name = "031_runner_protocol.sql"
	launch, _ := newLaunching(t, st, 955)
	build := launch("launch")
	if _, err := st.pool.Exec(ctx, `
		alter table builds drop column platform_fault;
		alter table build_artifacts drop column pending;
		delete from schema_migrations where version = '`+name+`'`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.pool.Exec(ctx, `insert into build_artifacts (build_id, name, size, sha256, storage_key, expires_at) values ($1, 'app.deb', 3, 'a', 'k', $2)`, build.ID, runnerTime); err != nil {
		t.Fatal(err)
	}
	if schema, err := st.Schema(ctx); err != nil || !slices.Equal(schema.Pending, []string{name}) || len(schema.Unknown) != 0 {
		t.Fatalf("schema = %+v, %v", schema, err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if stored, err := st.BuildArtifacts(ctx, build.ID); err != nil || len(stored) != 1 || stored[0].Pending {
		t.Fatalf("stored = %+v, %v", stored, err)
	}
	if got, err := st.BuildByID(ctx, build.WorkspaceID, build.ID); err != nil || got.PlatformFault {
		t.Fatalf("build = %+v, %v", got, err)
	}
}
