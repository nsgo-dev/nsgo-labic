package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestMemoryAccess(t *testing.T)   { testAccess(t, NewMemory()) }
func TestPostgresAccess(t *testing.T) { testAccess(t, testStore(t)) }

func testAccess(t *testing.T, st Store) {
	ctx := context.Background()
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.AccessGrant(ctx, 3301); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a grant nobody gave = %v", err)
	}
	must(st.GrantAccess(ctx, AccessGrant{GitHubID: 3301, Login: "ac-alice", Note: "asked on Monday", CreatedAt: now}))
	if grant, err := st.AccessGrant(ctx, 3301); err != nil || grant.Login != "ac-alice" || grant.Note != "asked on Monday" || !grant.CreatedAt.Equal(now) || grant.RevokedAt != nil {
		t.Fatalf("grant = %+v, %v", grant, err)
	}

	alice, err := st.UpsertUser(ctx, 3301, "ac-alice", "", "")
	must(err)
	bob, err := st.UpsertUser(ctx, 3302, "ac-bob", "", "")
	must(err)
	for hash, user := range map[string]User{"ac-session-alice": alice, "ac-session-bob": bob} {
		_, err := st.CreateSession(ctx, user.ID, hash, now.Add(24*time.Hour))
		must(err)
	}
	for name, user := range map[string]User{"ac-alice": alice, "ac-bob": bob} {
		_, err := st.CreateAPIToken(ctx, name+"-token", APIToken{UserID: user.ID, Name: "Phone", Client: "app", Scopes: []string{"read"}, CreatedAt: now, LastUsedAt: now, ExpiresAt: now.Add(24 * time.Hour)})
		must(err)
		must(st.SaveAPICode(ctx, name+"-code", APICode{Kind: CodePairing, UserID: user.ID, Scopes: []string{"read"}, ExpiresAt: now.Add(24 * time.Hour)}, now))
	}
	must(st.RevokeAccess(ctx, 3301, "ac-alice", now.Add(time.Hour)))
	_, tokenErr := st.APITokenByHash(ctx, "ac-alice-token", now)
	_, codeErr := st.TakeAPICode(ctx, "ac-alice-code", CodePairing, now)
	if !errors.Is(tokenErr, ErrNotFound) || !errors.Is(codeErr, ErrNotFound) {
		t.Fatalf("token and code of a revoked account = %v, %v", tokenErr, codeErr)
	}
	_, tokenErr = st.APITokenByHash(ctx, "ac-bob-token", now)
	_, codeErr = st.TakeAPICode(ctx, "ac-bob-code", CodePairing, now)
	if tokenErr != nil || codeErr != nil {
		t.Fatalf("token and code of another account = %v, %v", tokenErr, codeErr)
	}
	if grant, err := st.AccessGrant(ctx, 3301); err != nil || grant.RevokedAt == nil || !grant.RevokedAt.Equal(now.Add(time.Hour)) || grant.Note != "asked on Monday" {
		t.Fatalf("revoked grant = %+v, %v", grant, err)
	}
	if _, err := st.SessionByHash(ctx, "ac-session-alice"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the session of a revoked account = %v", err)
	}
	// A sign-in that passed the check before the revocation creates its session after it.
	_, err = st.CreateSession(ctx, alice.ID, "ac-session-late", now.Add(24*time.Hour))
	must(err)
	if _, err := st.SessionByHash(ctx, "ac-session-late"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a session created during the revocation = %v", err)
	}
	if _, err := st.SessionByHash(ctx, "ac-session-bob"); err != nil {
		t.Fatalf("the session of another account = %v", err)
	}
	// An account that no grant admitted can be kept out too.
	must(st.RevokeAccess(ctx, 3303, "ac-carol", now))
	grants, err := st.AccessGrants(ctx)
	if err != nil || len(grants) != 2 || grants[0].Login != "ac-alice" || grants[1].Login != "ac-carol" || grants[1].RevokedAt == nil {
		t.Fatalf("grants = %+v, %v", grants, err)
	}
	must(st.GrantAccess(ctx, AccessGrant{GitHubID: 3301, Login: "ac-alice-2", CreatedAt: now.Add(2 * time.Hour)}))
	if grant, err := st.AccessGrant(ctx, 3301); err != nil || grant.RevokedAt != nil || grant.Login != "ac-alice-2" || grant.Note != "asked on Monday" {
		t.Fatalf("renewed grant = %+v, %v", grant, err)
	}

	shares := func(githubID int64) bool {
		t.Helper()
		found, err := st.SharesTeam(ctx, githubID)
		must(err)
		return found
	}
	_, err = st.PersonalWorkspace(ctx, alice.ID)
	must(err)
	team, err := st.CreateWorkspace(ctx, alice.ID, "Access", now)
	must(err)
	if shares(3301) {
		t.Fatal("a team of one person counts as shared")
	}
	invitation, err := st.Invite(ctx, Invitation{WorkspaceID: team.ID, GitHubID: 3302, Login: "ac-bob", Role: RoleViewer, InvitedBy: "ac-alice", ExpiresAt: now.Add(time.Hour)})
	must(err)
	_, err = st.AcceptInvitation(ctx, invitation.ID, bob, -1, now)
	must(err)
	if !shares(3301) || !shares(3302) || shares(3303) {
		t.Fatalf("shared teams = %v %v %v", shares(3301), shares(3302), shares(3303))
	}
}
