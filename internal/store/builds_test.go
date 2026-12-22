package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestMemoryBuilds(t *testing.T)   { testBuilds(t, NewMemory()) }
func TestPostgresBuilds(t *testing.T) { testBuilds(t, testStore(t)) }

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

	plan, err := st.AccountPlan(ctx, alice.ID)
	must(err)
	if plan != "" {
		t.Fatalf("default plan = %q", plan)
	}
	must(st.SetAccountPlan(ctx, alice.ID, "starter", now))
	must(st.SetAccountPlan(ctx, alice.ID, "team", now))
	if plan, _ = st.AccountPlan(ctx, alice.ID); plan != "team" {
		t.Fatalf("plan = %q", plan)
	}

	if _, err := st.StripeCustomer(ctx, alice.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("customer = %v", err)
	}
	must(st.SetStripeCustomer(ctx, alice.ID, "cus_1"))
	if customer, err := st.StripeCustomer(ctx, alice.ID); err != nil || customer != "cus_1" {
		t.Fatalf("customer = %q, %v", customer, err)
	}
	if owner, err := st.UserByStripeCustomer(ctx, "cus_1"); err != nil || owner != alice.ID {
		t.Fatalf("owner = %d, %v", owner, err)
	}
	if _, err := st.UserByStripeCustomer(ctx, "cus_2"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown customer = %v", err)
	}

	limits := BuildLimits{Credits: 50, Builds: 4, MaxMinutes: 30}
	spec := Build{UserID: alice.ID, RepositoryGitHubID: 7, Repository: "acme/app", InstallationGitHubID: 10,
		Private: true, Ref: "main", CommitSHA: "abc", AppDir: ".", Target: "linux_x64", CreditsPerMinute: 1, RetentionDays: 7}
	first, err := st.CreateBuild(ctx, spec, limits, period, now)
	must(err)
	second, err := st.CreateBuild(ctx, spec, limits, period, now)
	must(err)
	if first.Status != BuildQueued || first.MaxMinutes != 30 || second.MaxMinutes != 20 {
		t.Fatalf("first = %+v second = %+v", first, second)
	}
	var quota *QuotaError
	if _, err := st.CreateBuild(ctx, spec, limits, period, now); !errors.As(err, &quota) {
		t.Fatalf("a build passed the reserved allowance: %v", err)
	}

	launched, err := st.LaunchNextBuild(ctx, alice.ID, 1, 10, "launch-1", "aa", now)
	must(err)
	if launched.ID != first.ID || launched.Status != BuildLaunching || launched.RunnerID != buildRunnerID(first.ID, "aa") {
		t.Fatalf("launched = %+v", launched)
	}
	if _, err := st.LaunchNextBuild(ctx, alice.ID, 1, 10, "launch-2", "bb", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("user concurrency ignored: %v", err)
	}
	if _, err := st.LaunchNextBuild(ctx, alice.ID, 5, 1, "launch-2", "bb", now); !errors.Is(err, ErrNotFound) {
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
	artifact, err = st.AddBuildArtifact(ctx, artifact)
	must(err)
	if _, err := st.AddBuildArtifact(ctx, BuildArtifact{BuildID: first.ID, Name: "app.deb", StorageKey: "k2", ExpiresAt: now}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate artifact: %v", err)
	}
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
	unreleased, err := st.UnreleasedBuilds(ctx)
	must(err)
	if len(unreleased) != 1 || unreleased[0].ID != first.ID {
		t.Fatalf("unreleased = %+v", unreleased)
	}
	must(st.MarkBuildReleased(ctx, first.ID))
	if unreleased, _ = st.UnreleasedBuilds(ctx); len(unreleased) != 0 {
		t.Fatalf("still unreleased: %+v", unreleased)
	}

	// A platform fault before the claim costs neither credits nor a build.
	_, err = st.LaunchNextBuild(ctx, alice.ID, 1, 10, "launch-2", "bb", now)
	must(err)
	if _, _, err := st.FinishBuild(ctx, second.ID, BuildError, "launch failed", now); err != nil {
		t.Fatal(err)
	}
	usage, err := st.BuildUsage(ctx, alice.ID, period)
	must(err)
	if usage != (BuildUsage{Builds: 1, Credits: 2}) {
		t.Fatalf("usage = %+v", usage)
	}
	if next, _ := st.BuildUsage(ctx, alice.ID, period.AddDate(0, 1, 0)); next != (BuildUsage{}) {
		t.Fatalf("usage carried over: %+v", next)
	}
	if _, err := st.CreateBuild(ctx, spec, BuildLimits{Credits: -1, Builds: 1, MaxMinutes: 5}, period, now); !errors.As(err, &quota) {
		t.Fatalf("build count ignored: %v", err)
	}

	if _, err := st.BuildByID(ctx, bob.ID, first.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob read alice's build: %v", err)
	}
	if list, _ := st.BuildsByUser(ctx, bob.ID, 10); len(list) != 0 {
		t.Fatalf("bob lists %+v", list)
	}
	list, err := st.BuildsByUser(ctx, alice.ID, 10)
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

	secret := BuildSecret{UserID: alice.ID, RepositoryGitHubID: 7, Kind: "env", Name: "NSGO_KEY_PASSWORD", Ciphertext: []byte("one"), UpdatedAt: now}
	must(st.SetBuildSecret(ctx, secret))
	secret.Ciphertext = []byte("two")
	must(st.SetBuildSecret(ctx, secret))
	secrets, err := st.BuildSecrets(ctx, alice.ID, 7)
	must(err)
	if len(secrets) != 1 || string(secrets[0].Ciphertext) != "two" {
		t.Fatalf("secrets = %+v", secrets)
	}
	if other, _ := st.BuildSecrets(ctx, bob.ID, 7); len(other) != 0 {
		t.Fatalf("bob reads %+v", other)
	}
	if _, err := st.DeleteBuildSecret(ctx, bob.ID, secrets[0].ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob deleted alice's secret: %v", err)
	}
	if _, err := st.DeleteBuildSecret(ctx, alice.ID, secrets[0].ID); err != nil {
		t.Fatal(err)
	}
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
	if got := buildCharge(Build{MaxMinutes: 10}, BuildCancelled, start); got != 0 {
		t.Errorf("unclaimed build charged %d", got)
	}
}
