package store

import (
	"context"
	"errors"
	"testing"
)

func TestMemoryRepositoryActive(t *testing.T) {
	st := NewMemory()
	ctx := context.Background()
	alice, err := st.UpsertUser(ctx, 1, "alice", "Alice", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUser(ctx, 2, "bob", "Bob", "")
	if err != nil {
		t.Fatal(err)
	}
	install, err := st.UpsertInstallation(ctx, alice.ID, 10, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceRepositories(ctx, alice.ID, install.ID, []Repository{
		{GitHubID: 101, FullName: "acme/one"},
		{GitHubID: 102, FullName: "acme/two"},
	}); err != nil {
		t.Fatal(err)
	}
	repos, err := st.RepositoriesByUser(ctx, alice.ID)
	if err != nil || len(repos) != 2 {
		t.Fatalf("repos = %+v err = %v", repos, err)
	}
	for _, repo := range repos {
		if !repo.Active {
			t.Fatalf("new repository is inactive: %+v", repo)
		}
	}

	paused, err := st.SetRepositoryActive(ctx, alice.ID, 101, false)
	if err != nil || paused.Active {
		t.Fatalf("pause = %+v err = %v", paused, err)
	}
	if _, err := st.SetRepositoryActive(ctx, bob.ID, 101, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob changed alice's repository: %v", err)
	}

	// Resync keeps the pause for a known repository and activates new rows.
	if err := st.ReplaceRepositories(ctx, alice.ID, install.ID, []Repository{
		{GitHubID: 101, FullName: "acme/one"},
		{GitHubID: 103, FullName: "acme/three"},
	}); err != nil {
		t.Fatal(err)
	}
	repo, err := st.RepositoryByGitHubID(ctx, alice.ID, 101)
	if err != nil || repo.Active {
		t.Fatalf("resync reset active: %+v err = %v", repo, err)
	}
	fresh, err := st.RepositoryByGitHubID(ctx, alice.ID, 103)
	if err != nil || !fresh.Active {
		t.Fatalf("new repo after resync = %+v err = %v", fresh, err)
	}
	if _, err := st.RepositoryByGitHubID(ctx, alice.ID, 102); !errors.Is(err, ErrNotFound) {
		t.Fatalf("removed repository is still listed: %v", err)
	}

	activated, err := st.SetRepositoryActive(ctx, alice.ID, 101, true)
	if err != nil || !activated.Active {
		t.Fatalf("activate = %+v err = %v", activated, err)
	}
}

func TestPostgresRepositoryActive(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	alice, err := st.UpsertUser(ctx, 1, "alice", "Alice", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUser(ctx, 2, "bob", "Bob", "")
	if err != nil {
		t.Fatal(err)
	}
	install, err := st.UpsertInstallation(ctx, alice.ID, 10, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceRepositories(ctx, alice.ID, install.ID, []Repository{
		{GitHubID: 101, FullName: "acme/one"},
		{GitHubID: 102, FullName: "acme/two"},
	}); err != nil {
		t.Fatal(err)
	}
	repos, err := st.RepositoriesByUser(ctx, alice.ID)
	if err != nil || len(repos) != 2 {
		t.Fatalf("repos = %+v err = %v", repos, err)
	}
	for _, repo := range repos {
		if !repo.Active {
			t.Fatalf("new repository is inactive: %+v", repo)
		}
	}
	// An import writes rows that nobody sees yet.
	if _, err := st.pool.Exec(ctx, `
		insert into repositories (installation_id, github_id, full_name, private)
		values ($1, 104, 'acme/imported', false)`, install.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RepositoryByGitHubID(ctx, alice.ID, 104); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a repository is visible without a sync: %v", err)
	}

	paused, err := st.SetRepositoryActive(ctx, alice.ID, 101, false)
	if err != nil || paused.Active {
		t.Fatalf("pause = %+v err = %v", paused, err)
	}
	if _, err := st.SetRepositoryActive(ctx, bob.ID, 101, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob changed alice's repository: %v", err)
	}
	if _, _, err := st.RepositoryOwner(ctx, "acme/one", 10); err != nil {
		t.Fatal(err)
	}
	ownerRepo, _, err := st.RepositoryForUser(ctx, alice.ID, "acme/one")
	if err != nil || ownerRepo.Active {
		t.Fatalf("paused repository lookup = %+v err = %v", ownerRepo, err)
	}

	if err := st.ReplaceRepositories(ctx, alice.ID, install.ID, []Repository{
		{GitHubID: 101, FullName: "acme/one"},
		{GitHubID: 103, FullName: "acme/three"},
	}); err != nil {
		t.Fatal(err)
	}
	repo, err := st.RepositoryByGitHubID(ctx, alice.ID, 101)
	if err != nil || repo.Active {
		t.Fatalf("resync reset active: %+v err = %v", repo, err)
	}
	fresh, err := st.RepositoryByGitHubID(ctx, alice.ID, 103)
	if err != nil || !fresh.Active {
		t.Fatalf("new repo after resync = %+v err = %v", fresh, err)
	}

	activated, err := st.SetRepositoryActive(ctx, alice.ID, 101, true)
	if err != nil || !activated.Active {
		t.Fatalf("activate = %+v err = %v", activated, err)
	}
}

func TestMemoryWaitingRepositories(t *testing.T) { testWaitingRepositories(t, NewMemory()) }

func TestPostgresWaitingRepositories(t *testing.T) { testWaitingRepositories(t, testStore(t)) }

func testWaitingRepositories(t *testing.T, st Store) {
	ctx := context.Background()
	alice, err := st.UpsertUser(ctx, 1, "alice", "Alice", "")
	if err != nil {
		t.Fatal(err)
	}
	install, err := st.UpsertInstallation(ctx, alice.ID, 10, "acme")
	if err != nil {
		t.Fatal(err)
	}
	sync := func(waiting bool, ids ...int64) {
		t.Helper()
		repos := []Repository{}
		for _, id := range ids {
			repos = append(repos, Repository{GitHubID: id, FullName: "acme/" + string(rune('a'+id-101)), Waiting: waiting})
		}
		if err := st.ReplaceRepositories(ctx, alice.ID, install.ID, repos); err != nil {
			t.Fatal(err)
		}
	}
	want := func(when string, states map[int64]string) {
		t.Helper()
		repos, err := st.RepositoriesByUser(ctx, alice.ID)
		if err != nil || len(repos) != len(states) {
			t.Fatalf("%s: repos = %+v err = %v", when, repos, err)
		}
		for _, repo := range repos {
			state := "active"
			if repo.Waiting {
				state = "waiting"
			} else if repo.Paused() {
				state = "paused"
			}
			if state != states[repo.GitHubID] || repo.Active != (state == "active") {
				t.Errorf("%s: %s is %s (%+v), want %s", when, repo.FullName, state, repo, states[repo.GitHubID])
			}
		}
	}

	sync(true, 101, 102, 103)
	want("all shared", map[int64]string{101: "waiting", 102: "waiting", 103: "waiting"})
	if repo, err := st.SetRepositoryActive(ctx, alice.ID, 101, true); err != nil || !repo.Active || repo.Waiting {
		t.Fatalf("turned on = %+v err = %v", repo, err)
	}
	if repo, err := st.SetRepositoryActive(ctx, alice.ID, 102, false); err != nil || !repo.Paused() {
		t.Fatalf("turned off = %+v err = %v", repo, err)
	}
	sync(true, 101, 102, 103, 104)
	want("synced again", map[int64]string{101: "active", 102: "paused", 103: "waiting", 104: "waiting"})
	// The person then selects repositories on GitHub, which is a choice too.
	sync(false, 101, 102, 103)
	want("selected on GitHub", map[int64]string{101: "active", 102: "paused", 103: "active"})
	sync(true, 101, 102, 103)
	want("all shared again", map[int64]string{101: "active", 102: "paused", 103: "active"})
}
