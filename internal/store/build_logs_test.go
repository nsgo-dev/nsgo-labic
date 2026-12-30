package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"
)

func TestMemoryBuildLogParts(t *testing.T)   { testBuildLogParts(t, NewMemory()) }
func TestPostgresBuildLogParts(t *testing.T) { testBuildLogParts(t, testStore(t)) }

func testBuildLogParts(t *testing.T, st Store) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	user, err := st.UpsertUser(ctx, 1, "alice", "", "")
	must(err)
	workspace, err := st.PersonalWorkspace(ctx, user.ID)
	must(err)
	create := func() Build {
		t.Helper()
		build, err := st.CreateBuild(ctx, Build{
			WorkspaceID: workspace.ID, UserID: user.ID, Repository: "acme/app", Ref: "main", CommitSHA: "abc", AppDir: ".", Target: "linux_x64",
			HostOS: OSLinux, Pool: PoolPlatform, CreditsPerMinute: 1, RetentionDays: 7,
		}, BuildLimits{Credits: -1, Builds: -1, MaxMinutes: 60}, MonthStart(now), now)
		must(err)
		return build
	}
	build, other := create(), create()
	if status, more, err := st.BuildLogState(ctx, build.ID, 0); err != nil || more || status != BuildQueued {
		t.Fatalf("empty log = %s %v, %v", status, more, err)
	}
	for i := range 10 {
		must(st.AppendBuildLogs(ctx, build.ID, []string{strconv.Itoa(i)}, 100))
		must(st.AppendBuildLogs(ctx, other.ID, []string{"other"}, 100))
	}
	all, err := st.BuildLogsAfter(ctx, build.ID, 0, 100)
	must(err)
	if _, more, err := st.BuildLogState(ctx, build.ID, all[8].ID); err != nil || !more {
		t.Errorf("after the last but one = %v, %v", more, err)
	}
	if _, more, err := st.BuildLogState(ctx, build.ID, all[9].ID); err != nil || more {
		t.Errorf("after the last = %v, %v", more, err)
	}
	if _, _, err := st.BuildLogState(ctx, 999, 0); !errors.Is(err, ErrNotFound) {
		t.Errorf("a missing build: %v", err)
	}
	part := func(what string, want []BuildLogLine) func([]BuildLogLine, error) {
		return func(got []BuildLogLine, err error) {
			t.Helper()
			if err != nil || !slices.Equal(got, want) {
				t.Errorf("%s = %v, %v, want %v", what, got, err, want)
			}
		}
	}
	part("the end", all[7:])(st.BuildLogsBefore(ctx, build.ID, 0, 3))
	part("before a line", all[2:4])(st.BuildLogsBefore(ctx, build.ID, all[4].ID, 2))
	part("before the second line", all[:1])(st.BuildLogsBefore(ctx, build.ID, all[1].ID, 5))
	part("before the first line", nil)(st.BuildLogsBefore(ctx, build.ID, all[0].ID, 5))

	part("no failure", nil)(st.BuildFailureLines(ctx, build.ID))
	must(st.SetBuildFailure(ctx, build.ID, all[3].ID, all[6].ID))
	part("the failure", all[3:7])(st.BuildFailureLines(ctx, build.ID))
	part("the failure of another build", nil)(st.BuildFailureLines(ctx, other.ID))

	launched, err := st.LaunchNextBuild(ctx, workspace.ID, Launch{WorkspaceMax: 5, PlatformMax: 5, TokenHash: "launch", RunnerSuffix: "aa", Held: []int64{build.ID}}, now)
	if err != nil || launched.ID != other.ID {
		t.Fatalf("launched %d with %d held, %v", launched.ID, build.ID, err)
	}
	if _, err := st.LaunchNextBuild(ctx, workspace.ID, Launch{WorkspaceMax: 5, PlatformMax: 5, TokenHash: "second", RunnerSuffix: "bb", Held: []int64{build.ID}}, now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a held build was launched: %v", err)
	}
	_, err = st.ClaimBuild(ctx, "launch", "session", now)
	must(err)
	_, _, err = st.FinishBuild(ctx, other.ID, BuildSucceeded, "", now.Add(90*time.Second))
	must(err)
	if minutes, err := st.BuildMinutesSince(ctx, now); err != nil || minutes != 2 {
		t.Errorf("minutes = %d, %v", minutes, err)
	}
	if minutes, err := st.BuildMinutesSince(ctx, now.Add(time.Second)); err != nil || minutes != 0 {
		t.Errorf("minutes later = %d, %v", minutes, err)
	}

	_, _, err = st.FinishBuild(ctx, build.ID, BuildFailed, "", now)
	must(err)
	must(st.PruneBuildLogs(ctx, now.AddDate(0, 0, 8)))
	part("the failure after the log is gone", nil)(st.BuildFailureLines(ctx, build.ID))
	if status, more, err := st.BuildLogState(ctx, build.ID, 0); err != nil || more || status != BuildFailed {
		t.Errorf("the log that is gone = %s %v, %v", status, more, err)
	}
}

func TestMemorySigningPause(t *testing.T)   { testSigningPause(t, NewMemory()) }
func TestPostgresSigningPause(t *testing.T) { testSigningPause(t, testStore(t)) }

func testSigningPause(t *testing.T, st Store) {
	ctx, now := context.Background(), time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	user, err := st.UpsertUser(ctx, 1, "alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	created, err := st.CreateWorkspace(ctx, user.ID, "Acme", now)
	if err != nil || created.SigningPaused || created.SigningChangedAt != nil {
		t.Fatalf("new workspace = %+v, %v", created, err)
	}
	for i, paused := range []bool{true, false} {
		at := now.Add(time.Duration(i) * time.Hour)
		if err := st.SetSigningPause(ctx, created.ID, paused, at); err != nil {
			t.Fatal(err)
		}
		workspace, err := st.WorkspaceByID(ctx, created.ID)
		if err != nil || workspace.SigningPaused != paused || workspace.SigningChangedAt == nil || !workspace.SigningChangedAt.Equal(at) {
			t.Errorf("paused %v = %+v, %v", paused, workspace, err)
		}
		member, err := st.WorkspaceMember(ctx, created.ID, user.ID)
		if err != nil || member.SigningPaused != paused {
			t.Errorf("paused %v for a member = %+v, %v", paused, member, err)
		}
	}

	// A build that lost its machine to a pause does not wait longer than the pause.
	if _, err := st.CreateBuild(ctx, Build{
		WorkspaceID: created.ID, UserID: user.ID, Repository: "acme/app", Ref: "main", CommitSHA: "abc", AppDir: ".", Target: "linux_x64", HostOS: OSLinux, Pool: PoolPlatform, CreditsPerMinute: 1,
	}, BuildLimits{Credits: -1, Builds: -1, MaxMinutes: 60}, MonthStart(now), now); err != nil {
		t.Fatal(err)
	}
	launch := func(token string) (Build, error) {
		return st.LaunchNextBuild(ctx, created.ID, Launch{WorkspaceMax: 5, PlatformMax: 5, TokenHash: token, RunnerSuffix: token}, now)
	}
	launched, err := launch("one")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.RequeueBuild(ctx, launched.ID, launched.RunnerID, now.Add(time.Hour), false); err != nil {
		t.Fatal(err)
	}
	for _, paused := range []bool{true, false} {
		if err := st.SetSigningPause(ctx, created.ID, paused, now); err != nil {
			t.Fatal(err)
		}
		if _, err := launch("two"); paused && !errors.Is(err, ErrNotFound) || !paused && err != nil {
			t.Errorf("launch while paused is %v: %v", paused, err)
		}
	}
	if err := st.SetSigningPause(ctx, 999, true, now); !errors.Is(err, ErrNotFound) {
		t.Errorf("a missing workspace: %v", err)
	}
}
