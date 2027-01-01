package store

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestMemoryGitHubAccess(t *testing.T) { testGitHubAccess(t, NewMemory()) }

func TestPostgresGitHubAccess(t *testing.T) { testGitHubAccess(t, testStore(t)) }

func testGitHubAccess(t *testing.T, st Store) {
	ctx := context.Background()
	alice, err := st.UpsertUser(ctx, 1, "alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUser(ctx, 2, "bob", "", "")
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	sees := func(user User, want ...string) {
		t.Helper()
		repos, err := st.RepositoriesByUser(ctx, user.ID)
		must(err)
		names := []string{}
		for _, repo := range repos {
			names = append(names, repo.FullName)
		}
		slices.Sort(names)
		if !slices.Equal(names, want) {
			t.Fatalf("%s sees %v, want %v", user.Login, names, want)
		}
	}
	one, two := Repository{GitHubID: 101, FullName: "acme/one", Private: true, DefaultBranch: "trunk"}, Repository{GitHubID: 102, FullName: "acme/two", Private: true}

	// Nobody owns an installation that people only see.
	acme, err := st.UpsertInstallation(ctx, 0, 10, "acme")
	if err != nil || acme.UserID != 0 {
		t.Fatalf("installation = %+v %v", acme, err)
	}
	must(st.ReplaceRepositories(ctx, alice.ID, acme.ID, []Repository{one, two, one}))
	must(st.ReplaceRepositories(ctx, bob.ID, acme.ID, []Repository{two}))
	sees(alice, "acme/one", "acme/two")
	sees(bob, "acme/two")
	if repo, err := st.RepositoryByGitHubID(ctx, alice.ID, 101); err != nil || repo.DefaultBranch != "trunk" {
		t.Fatalf("repository = %+v, %v", repo, err)
	}
	if _, err := st.RepositoryByGitHubID(ctx, bob.ID, 101); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob reads a hidden repository: %v", err)
	}
	if _, err := st.SetRepositoryActive(ctx, bob.ID, 101, false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob pauses a hidden repository: %v", err)
	}
	if list, err := st.InstallationsByUser(ctx, bob.ID); err != nil || len(list) != 1 || list[0].GitHubID != 10 {
		t.Fatalf("bob's installations = %+v %v", list, err)
	}
	if _, err := st.UserIDByInstallationGitHubID(ctx, 10); !errors.Is(err, ErrNotFound) {
		t.Fatalf("owner of an installation without one: %v", err)
	}
	if _, _, err := st.RepositoryOwner(ctx, "acme/two", 10); !errors.Is(err, ErrNotFound) {
		t.Fatalf("repository owner without one: %v", err)
	}
	if _, owner, installation, err := st.RepositoryDispatch(ctx, "acme/two"); err != nil || owner != 0 || installation != 10 {
		t.Fatalf("dispatch = %d %d %v", owner, installation, err)
	}

	// The first person who connects it stays the owner.
	for _, user := range []User{bob, alice} {
		if got, err := st.UpsertInstallation(ctx, user.ID, 10, "acme-inc"); err != nil || got.UserID != bob.ID || got.AccountLogin != "acme-inc" {
			t.Fatalf("connected by %s = %+v %v", user.Login, got, err)
		}
	}
	repo, owner, err := st.RepositoryOwner(ctx, "acme/two", 10)
	if err != nil || owner != bob.ID {
		t.Fatalf("owner = %d %v", owner, err)
	}
	// The owner's hosts get no registration token for a repository that only
	// another member can read.
	if _, _, err := st.RepositoryOwner(ctx, "acme/one", 10); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob owns the jobs of a hidden repository: %v", err)
	}
	if _, _, err := st.RepositoryForUser(ctx, bob.ID, "acme/one"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob's hosts may use a hidden repository: %v", err)
	}

	now := time.Now()
	job, err := st.UpsertJob(ctx, Job{GitHubJobID: 1, UserID: bob.ID, RepositoryID: repo.ID, InstallationGitHubID: 10, Labels: "linux"}, now)
	must(err)
	must(st.SaveWorkspaceRepository(ctx, WorkspaceRepository{WorkspaceID: personal(t, st, bob).ID, GitHubID: 102, InstallationGitHubID: 10, FullName: "acme/two", Private: true}))

	must(st.UpdateRepository(ctx, 102, "acme/deux", false))
	must(st.UpdateRepository(ctx, 999, "acme/unknown", false))
	sees(alice, "acme/deux", "acme/one")
	if list, err := st.WorkspaceRepositories(ctx, personal(t, st, bob).ID); err != nil || len(list) != 1 || list[0].FullName != "acme/deux" || list[0].Private {
		t.Fatalf("workspace repositories = %+v %v", list, err)
	}

	// Everyone pauses for themselves, and the owner's choice counts for jobs.
	active := func(user User, want bool) {
		t.Helper()
		if got, err := st.RepositoryByGitHubID(ctx, user.ID, 102); err != nil || got.Active != want {
			t.Fatalf("%s has %+v %v, want active %v", user.Login, got, err, want)
		}
	}
	dispatches := func(want bool) {
		t.Helper()
		owned, _, err := st.RepositoryOwner(ctx, "acme/deux", 10)
		must(err)
		prepared, _, err := st.RepositoryForUser(ctx, bob.ID, "acme/deux")
		must(err)
		shared, _, _, err := st.RepositoryDispatch(ctx, "acme/deux")
		must(err)
		if owned.Active != want || prepared.Active != want || shared.Active != want {
			t.Fatalf("active = %v %v %v, want %v", owned.Active, prepared.Active, shared.Active, want)
		}
	}
	if _, err := st.SetRepositoryActive(ctx, alice.ID, 102, false); err != nil {
		t.Fatal(err)
	}
	active(alice, false)
	active(bob, true)
	dispatches(true)
	if _, err := st.SetRepositoryActive(ctx, bob.ID, 102, false); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetRepositoryActive(ctx, alice.ID, 102, true); err != nil {
		t.Fatal(err)
	}
	dispatches(false)
	// Shared agents get no token for a repository that the owner cannot read.
	if hidden, _, _, err := st.RepositoryDispatch(ctx, "acme/one"); err != nil || hidden.Active {
		t.Fatalf("dispatch of a hidden repository = %+v %v", hidden, err)
	}
	// Without the webhook, a repository that was deleted and created again on
	// GitHub leaves its old row.
	must(st.ReplaceRepositories(ctx, bob.ID, acme.ID, []Repository{{GitHubID: 105, FullName: "acme/deux"}}))
	if again, _, _, err := st.RepositoryDispatch(ctx, "acme/deux"); err != nil || again.GitHubID != 105 || !again.Active {
		t.Fatalf("dispatch of a repository created again = %+v %v", again, err)
	}
	must(st.RemoveRepositories(ctx, 10, []int64{105}))
	must(st.ReplaceRepositories(ctx, bob.ID, acme.ID, []Repository{{GitHubID: 102, FullName: "acme/deux"}}))

	// A repository that leaves keeps its jobs.
	must(st.RemoveRepositories(ctx, 99, []int64{102}))
	sees(bob, "acme/deux")
	must(st.RemoveRepositories(ctx, 10, []int64{102}))
	sees(alice, "acme/one")
	sees(bob)
	if got, err := st.JobByID(ctx, bob.ID, job.ID); err != nil || got.RepositoryFullName != "acme/deux" {
		t.Fatalf("job of a removed repository = %+v %v", got, err)
	}
	if _, _, _, err := st.RepositoryDispatch(ctx, "acme/deux"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a removed repository gets runners: %v", err)
	}
	must(st.ReplaceRepositories(ctx, bob.ID, acme.ID, []Repository{{GitHubID: 102, FullName: "acme/deux"}}))
	if back, err := st.RepositoryByGitHubID(ctx, bob.ID, 102); err != nil || !back.Active || back.ID != repo.ID {
		t.Fatalf("repository that came back = %+v %v", back, err)
	}

	other, err := st.UpsertInstallation(ctx, 0, 20, "other")
	must(err)
	must(st.ReplaceRepositories(ctx, alice.ID, other.ID, []Repository{{GitHubID: 201, FullName: "other/one"}}))
	must(st.KeepInstallations(ctx, alice.ID, []int64{20}))
	sees(alice, "other/one")
	sees(bob, "acme/deux")
	must(st.RemoveInstallation(ctx, 99))
	must(st.RemoveInstallation(ctx, 10))
	sees(bob)
	if _, err := st.JobByID(ctx, bob.ID, job.ID); err != nil {
		t.Fatalf("job of a removed installation: %v", err)
	}
	if err := st.ReplaceRepositories(ctx, bob.ID, acme.ID, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("sync of a removed installation: %v", err)
	}
	must(st.KeepInstallations(ctx, alice.ID, nil))
	sees(alice)
}

func personal(t *testing.T, st Store, user User) Workspace {
	t.Helper()
	workspace, err := st.PersonalWorkspace(context.Background(), user.ID)
	if err != nil {
		t.Fatal(err)
	}
	return workspace
}

func TestMemoryUpdateGitHubToken(t *testing.T) { testUpdateGitHubToken(t, NewMemory()) }

func TestPostgresUpdateGitHubToken(t *testing.T) { testUpdateGitHubToken(t, testStore(t)) }

func testUpdateGitHubToken(t *testing.T, st Store) {
	ctx := context.Background()
	user, err := st.UpsertUser(ctx, 1, "alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	keep := func(old []byte) ([]byte, error) { return old, nil }
	if err := st.UpdateGitHubToken(ctx, user.ID, keep); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update without a token = %v", err)
	}
	if err := st.SaveGitHubToken(ctx, user.ID, []byte("0")); err != nil {
		t.Fatal(err)
	}
	var wait sync.WaitGroup
	for range 8 {
		wait.Go(func() {
			if err := st.UpdateGitHubToken(ctx, user.ID, func(old []byte) ([]byte, error) {
				time.Sleep(5 * time.Millisecond)
				return append(slices.Clone(old), '1'), nil
			}); err != nil {
				t.Error(err)
			}
		})
	}
	wait.Wait()
	refused := errors.New("refused")
	if err := st.UpdateGitHubToken(ctx, user.ID, func([]byte) ([]byte, error) { return nil, refused }); !errors.Is(err, refused) {
		t.Fatalf("failed update = %v", err)
	}
	if got, err := st.GitHubToken(ctx, user.ID); err != nil || string(got) != "011111111" {
		t.Fatalf("token = %q %v, want every update", got, err)
	}
}

// TestPostgresGitHubAccessMigration runs the migration over rows from before it.
func TestPostgresGitHubAccessMigration(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	user, err := st.UpsertUser(ctx, 1, "alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	installation, err := st.UpsertInstallation(ctx, user.ID, 10, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceRepositories(ctx, user.ID, installation.ID, []Repository{{GitHubID: 101, FullName: "acme/one"}, {GitHubID: 102, FullName: "acme/paused"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.pool.Exec(ctx, `
		drop table user_repositories;
		update repositories set active = false where github_id = 102;
		alter table repositories alter column installation_id set not null;
		alter table installations alter column user_id set not null;
		delete from schema_migrations where version in ('029_github_access.sql', '046_waiting_repositories.sql')`); err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if repos, err := st.RepositoriesByUser(ctx, user.ID); err != nil || len(repos) != 2 || !repos[0].Active || repos[1].Active {
		t.Fatalf("repositories after the migration = %+v %v", repos, err)
	}
	if _, owner, err := st.RepositoryOwner(ctx, "acme/one", 10); err != nil || owner != user.ID {
		t.Fatalf("owner after the migration = %d %v", owner, err)
	}
	// Deleting the owner leaves the installation to its other members.
	if _, err := st.pool.Exec(ctx, `delete from users where id = $1`, user.ID); err != nil {
		t.Fatal(err)
	}
	if left, err := st.UpsertInstallation(ctx, 0, 10, "acme"); err != nil || left.ID != installation.ID || left.UserID != 0 {
		t.Fatalf("installation without its owner = %+v %v", left, err)
	}
}
