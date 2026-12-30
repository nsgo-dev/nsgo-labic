package store

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

func TestMemorySourceRepositories(t *testing.T)   { testSourceRepositories(t, NewMemory()) }
func TestPostgresSourceRepositories(t *testing.T) { testSourceRepositories(t, testStore(t)) }

func testSourceRepositories(t *testing.T, st Store) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	alice, err := st.UpsertUser(ctx, 921, "src-alice", "", "")
	must(err)
	bob, err := st.UpsertUser(ctx, 922, "src-bob", "", "")
	must(err)
	team, err := st.CreateWorkspace(ctx, alice.ID, "Sources", now)
	must(err)
	other, err := st.CreateWorkspace(ctx, alice.ID, "Others", now)
	must(err)
	source := func(repository, id int64, name string, user User) SourceRepository {
		return SourceRepository{WorkspaceID: team.ID, RepositoryGitHubID: repository, GitHubID: id, FullName: name, UserID: user.ID, Login: user.Login, CreatedAt: now}
	}
	lists := func(want ...SourceRepository) {
		t.Helper()
		got, err := st.SourceRepositories(ctx, team.ID)
		must(err)
		for i := range got {
			got[i].CreatedAt = got[i].CreatedAt.UTC()
		}
		if !slices.Equal(got, want) {
			t.Fatalf("sources = %+v, want %+v", got, want)
		}
	}

	if err := st.AllowSourceRepository(ctx, source(7001, 7101, "acme/lib", alice), 2); !errors.Is(err, ErrNotFound) {
		t.Fatalf("allowed for a repository outside the workspace: %v", err)
	}
	for _, id := range []int64{7001, 7002} {
		must(st.SaveWorkspaceRepository(ctx, WorkspaceRepository{WorkspaceID: team.ID, GitHubID: id, InstallationGitHubID: 10, FullName: "acme/app"}))
		must(st.SaveWorkspaceRepository(ctx, WorkspaceRepository{WorkspaceID: other.ID, GitHubID: id, InstallationGitHubID: 10, FullName: "acme/app"}))
	}
	must(st.AllowSourceRepository(ctx, source(7002, 7101, "acme/lib", alice), 2))
	must(st.AllowSourceRepository(ctx, source(7001, 7102, "acme/Models", alice), 2))
	must(st.AllowSourceRepository(ctx, source(7001, 7101, "acme/lib", alice), 2))
	lists(source(7001, 7101, "acme/lib", alice), source(7001, 7102, "acme/Models", alice), source(7002, 7101, "acme/lib", alice))
	if none, err := st.SourceRepositories(ctx, other.ID); err != nil || len(none) != 0 {
		t.Fatalf("another workspace has %+v, %v", none, err)
	}

	// The limit holds for changes at the same time too. One round alone rarely makes them meet.
	for range 20 {
		var full atomic.Int32
		var changes sync.WaitGroup
		start := make(chan struct{})
		for id := range int64(8) {
			changes.Go(func() {
				<-start
				var quota *QuotaError
				switch err := st.AllowSourceRepository(ctx, source(7002, 7200+id, "acme/many", alice), 3); {
				case errors.As(err, &quota) && quota.Code == cloudapi.CodeLimitReached:
					full.Add(1)
				case err != nil:
					t.Error(err)
				}
			})
		}
		close(start)
		changes.Wait()
		if full.Load() != 6 {
			t.Fatalf("%d of 8 changes were refused", full.Load())
		}
		for id := range int64(8) {
			if _, err := st.DeleteSourceRepository(ctx, team.ID, 7002, 7200+id); err != nil && !errors.Is(err, ErrNotFound) {
				t.Fatal(err)
			}
		}
	}

	// Another admin can take over.
	must(st.AllowSourceRepository(ctx, source(7001, 7101, "acme/lib", bob), 2))
	must(st.UpdateRepository(ctx, 7101, "acme/library", true))
	lists(source(7001, 7101, "acme/library", bob), source(7001, 7102, "acme/Models", alice), source(7002, 7101, "acme/library", alice))

	if deleted, err := st.DeleteSourceRepository(ctx, team.ID, 7001, 7101); err != nil || deleted.FullName != "acme/library" || deleted.Login != bob.Login {
		t.Fatalf("deleted = %+v, %v", deleted, err)
	}
	if _, err := st.DeleteSourceRepository(ctx, team.ID, 7001, 7101); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted twice: %v", err)
	}
	if _, err := st.DeleteSourceRepository(ctx, other.ID, 7002, 7101); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another workspace deleted it: %v", err)
	}
	must(st.DeleteWorkspaceRepository(ctx, team.ID, 7002))
	lists(source(7001, 7102, "acme/Models", alice))
}

func TestMemoryBuildNSGoVersion(t *testing.T)   { testBuildNSGoVersion(t, NewMemory()) }
func TestPostgresBuildNSGoVersion(t *testing.T) { testBuildNSGoVersion(t, testStore(t)) }

func testBuildNSGoVersion(t *testing.T, st Store) {
	ctx, now := context.Background(), time.Now()
	user, err := st.UpsertUser(ctx, 923, "version-alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := st.PersonalWorkspace(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	created, err := st.CreateBuild(ctx, Build{WorkspaceID: workspace.ID, UserID: user.ID, Target: "linux_x64", HostOS: OSLinux, Pool: PoolPlatform, NSGoVersion: "v0.8.0"}, BuildLimits{Credits: -1, Builds: -1, MaxMinutes: 1}, now, now)
	if err != nil {
		t.Fatal(err)
	}
	if build, err := st.BuildByID(ctx, workspace.ID, created.ID); err != nil || build.NSGoVersion != "v0.8.0" {
		t.Fatalf("build = %+v, %v", build, err)
	}
}
