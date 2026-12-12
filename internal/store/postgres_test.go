package store

import (
	"context"
	"os"
	"testing"
	"time"
)

func testStore(t *testing.T) Store {
	t.Helper()
	dsn := os.Getenv("LABIC_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("LABIC_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	pg, err := OpenPostgres(ctx, dsn)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := Migrate(ctx, pg.pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := Migrate(ctx, pg.pool); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if _, err := pg.pool.Exec(ctx, `truncate users, installations, repositories, audit_events, sessions restart identity cascade`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	t.Cleanup(pg.Close)
	return pg
}

func TestPostgresTenantIsolation(t *testing.T) {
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

	aliceInstall, err := st.UpsertInstallation(ctx, alice.ID, 100, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceRepositories(ctx, aliceInstall.ID, []Repository{
		{GitHubID: 1001, FullName: "alice/one"},
		{GitHubID: 1002, FullName: "alice/two"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceRepositories(ctx, aliceInstall.ID, []Repository{
		{GitHubID: 1001, FullName: "alice/one"},
	}); err != nil {
		t.Fatal(err)
	}

	repos, err := st.RepositoriesByUser(ctx, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(repos) != 1 {
		t.Fatalf("repos after replace = %d, want 1", len(repos))
	}
	if _, err := st.RepositoryByGitHubID(ctx, bob.ID, 1001); err != ErrNotFound {
		t.Fatalf("bob can read alice's repo: %v", err)
	}
	if _, err := st.RepositoryByGitHubID(ctx, alice.ID, 1001); err != nil {
		t.Fatalf("alice cannot read her repo: %v", err)
	}

	session, err := st.CreateSession(ctx, alice.ID, "hash-1", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := st.SessionByHash(ctx, session.TokenHash)
	if err != nil || loaded.UserID != alice.ID {
		t.Fatalf("session lookup: %v %v", loaded, err)
	}
	if err := st.DeleteSession(ctx, session.TokenHash); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SessionByHash(ctx, session.TokenHash); err != ErrNotFound {
		t.Fatalf("session survived delete: %v", err)
	}

	if err := st.SaveGitHubToken(ctx, alice.ID, []byte("cipher")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GitHubToken(ctx, bob.ID); err != ErrNotFound {
		t.Fatalf("bob has a token: %v", err)
	}
	if token, err := st.GitHubToken(ctx, alice.ID); err != nil || string(token) != "cipher" {
		t.Fatalf("token round trip: %q %v", token, err)
	}

	if err := st.AddAudit(ctx, alice.ID, "login", "github"); err != nil {
		t.Fatal(err)
	}
	if events, err := st.AuditByUser(ctx, bob.ID, 10); err != nil || len(events) != 0 {
		t.Fatalf("bob sees audit: %v %v", events, err)
	}
	if events, err := st.AuditByUser(ctx, alice.ID, 10); err != nil || len(events) != 1 {
		t.Fatalf("alice audit: %v %v", events, err)
	}
}
