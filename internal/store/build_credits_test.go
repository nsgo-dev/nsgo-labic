package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestMemoryBuildCredits(t *testing.T)   { testBuildCredits(t, NewMemory()) }
func TestPostgresBuildCredits(t *testing.T) { testBuildCredits(t, testStore(t)) }

func testBuildCredits(t *testing.T, st Store) {
	ctx := context.Background()
	now := time.Date(2026, 12, 31, 23, 50, 0, 0, time.UTC)
	period := MonthStart(now)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	user, err := st.UpsertUser(ctx, 931, "credit-user", "", "")
	must(err)
	w, err := st.PersonalWorkspace(ctx, user.ID)
	must(err)
	limits := BuildLimits{Credits: 10, Builds: 1, MaxMinutes: 30}
	create := func() (Build, error) {
		return st.CreateBuild(ctx, Build{WorkspaceID: w.ID, UserID: user.ID, RepositoryGitHubID: 7, Repository: "acme/app", Ref: "main", CommitSHA: "abc",
			AppDir: ".", Target: "web", HostOS: OSLinux, Pool: PoolPlatform, CreditsPerMinute: 1, RetentionDays: 7}, limits, period, now)
	}
	run := func(b Build, minutes int) Build {
		t.Helper()
		name := b.CreatedAt.String() + string(rune('a'+b.ID%26))
		launched, err := st.LaunchNextBuild(ctx, w.ID, Launch{WorkspaceMax: 5, PlatformMax: 50, TokenHash: name, RunnerSuffix: "aa"}, now)
		must(err)
		if launched.ID != b.ID {
			t.Fatalf("launched %d, want %d", launched.ID, b.ID)
		}
		_, err = st.ClaimBuild(ctx, name, "session-"+name, now)
		must(err)
		done, changed, err := st.FinishBuild(ctx, b.ID, BuildSucceeded, "", now.Add(time.Duration(minutes)*time.Minute))
		if err != nil || !changed {
			t.Fatalf("finish = %v, %v", changed, err)
		}
		return done
	}

	purchase := CreditEntry{WorkspaceID: w.ID, Key: "checkout:1", Credits: 15, Description: "Purchase", PaymentIntent: "pi_1", CreatedAt: now}
	for i, want := range []bool{true, false} {
		if changed, err := st.SetBuildCredits(ctx, purchase); err != nil || changed != want {
			t.Fatalf("purchase %d = %v, %v", i, changed, err)
		}
	}
	if _, err := st.SetBuildCredits(ctx, CreditEntry{WorkspaceID: w.ID + 1000, Key: "x", Credits: 1, CreatedAt: now}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("credits for no workspace = %v", err)
	}

	// Ten credits of the plan and fifteen prepaid allow 25 minutes.
	first, err := create()
	must(err)
	if first.MaxMinutes != 25 || first.IncludedCredits != 10 {
		t.Fatalf("first = %+v", first)
	}
	// It ends in January and still counts for December.
	if done := run(first, 12); done.BilledCredits != 12 || done.PrepaidCredits != 2 {
		t.Fatalf("done = %+v", done)
	}
	usage, err := st.BuildUsage(ctx, w.ID, period)
	must(err)
	if usage != (BuildUsage{Builds: 1, Credits: 12, PrepaidUsed: 2, Balance: 13}) {
		t.Fatalf("usage = %+v", usage)
	}
	if next, _ := st.BuildUsage(ctx, w.ID, period.AddDate(0, 1, 0)); next != (BuildUsage{Balance: 13}) {
		t.Fatalf("january = %+v", next)
	}
	// Prepaid credits also lift the number of builds.
	second, err := create()
	must(err)
	if second.MaxMinutes != 13 {
		t.Fatalf("second = %+v", second)
	}
	// A refund while the build runs can take more than the build leaves.
	if changed, err := st.SetBuildCredits(ctx, CreditEntry{WorkspaceID: w.ID, Key: "reversal:pi_1", Credits: -10, CreatedAt: now}); err != nil || !changed {
		t.Fatalf("reversal = %v, %v", changed, err)
	}
	if done := run(second, 9); done.BilledCredits != 9 || done.PrepaidCredits != 3 {
		t.Fatalf("done = %+v", done)
	}
	var quota *QuotaError
	if _, err := create(); !errors.As(err, &quota) {
		t.Fatalf("a build without credits = %v", err)
	}
	if changed, err := st.SetBuildCredits(ctx, CreditEntry{WorkspaceID: w.ID, Key: "reversal:pi_1", Credits: -15, CreatedAt: now}); err != nil || !changed {
		t.Fatalf("full reversal = %v, %v", changed, err)
	}
	if usage, _ = st.BuildUsage(ctx, w.ID, period); usage.Balance != -5 {
		t.Fatalf("balance = %d", usage.Balance)
	}
	if got, err := st.CreditPurchase(ctx, "pi_1"); err != nil || got.Key != "checkout:1" || got.Credits != 15 {
		t.Fatalf("purchase = %+v, %v", got, err)
	}
	for _, id := range []string{"", "pi_2"} {
		if _, err := st.CreditPurchase(ctx, id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("purchase %q = %v", id, err)
		}
	}
	entries, err := st.BuildCreditEntries(ctx, w.ID, 10)
	must(err)
	if len(entries) != 4 || entries[3].Key != "checkout:1" || entries[0].Credits != -3 {
		t.Fatalf("entries = %+v", entries)
	}
}

func TestMemoryAccountState(t *testing.T)   { testAccountState(t, NewMemory()) }
func TestPostgresAccountState(t *testing.T) { testAccountState(t, testStore(t)) }

func testAccountState(t *testing.T, st Store) {
	ctx := context.Background()
	user, err := st.UpsertUser(ctx, 932, "state-user", "", "")
	if err != nil {
		t.Fatal(err)
	}
	w, err := st.PersonalWorkspace(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	made := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	if user, _ = st.UserByID(ctx, user.ID); user.GitHubCreatedAt != nil {
		t.Fatalf("user = %+v", user)
	}
	if err := st.SetGitHubCreatedAt(ctx, user.ID, made); err != nil {
		t.Fatal(err)
	}
	if user, _ = st.UserByID(ctx, user.ID); user.GitHubCreatedAt == nil || !user.GitHubCreatedAt.Equal(made) {
		t.Fatalf("user = %+v", user)
	}
	if err := st.SuspendWorkspace(ctx, w.ID, "why"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSubscriptionPlan(ctx, w.ID, "team", true, &made); err != nil {
		t.Fatal(err)
	}
	if w, _ = st.WorkspaceByID(ctx, w.ID); w.Suspended != "why" || w.Plan != "team" || !w.PlanPastDue || w.PlanEndsAt == nil || !w.PlanEndsAt.Equal(made) {
		t.Fatalf("workspace = %+v", w)
	}
	// A plan set by an operator has no subscription state.
	if err := st.SetWorkspacePlan(ctx, w.ID, "starter"); err != nil {
		t.Fatal(err)
	}
	if w, _ = st.WorkspaceByID(ctx, w.ID); w.PlanPastDue || w.PlanEndsAt != nil || w.Suspended != "why" {
		t.Fatalf("workspace = %+v", w)
	}
}

func TestPrepaidShare(t *testing.T) {
	for _, tc := range []struct {
		included, credits, used, prepaid, balance, want int64
	}{
		{100, 10, 0, 0, 50, 0},  // the plan covers it
		{100, 10, 95, 0, 50, 5}, // half of it
		{100, 10, 150, 50, 50, 10},
		{100, 10, 100, 0, 4, 4},  // never below zero
		{100, 10, 100, 0, -4, 0}, // after a refund
		{-1, 10, 1000, 0, 50, 0}, // no limit
		{100, 0, 100, 0, 50, 0},  // own hosts
	} {
		if got := prepaidShare(Build{IncludedCredits: tc.included}, tc.credits, BuildUsage{Credits: tc.used, PrepaidUsed: tc.prepaid, Balance: tc.balance}); got != tc.want {
			t.Errorf("%+v = %d", tc, got)
		}
	}
}
