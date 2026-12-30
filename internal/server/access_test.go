package server

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

var testSupport = config.Support{Email: "support@example.com", TermsURL: "https://example.com/terms", PrivacyURL: "https://example.com/privacy"}

// closedHarness is a closed deployment that only builds packages. Alice is on its allowlist.
func closedHarness(t *testing.T, edit func(*config.Config)) *harness {
	t.Helper()
	return newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		singleUser(t, gh)
		cfg.Edition, cfg.Brand, cfg.SignupAllowlist = config.Official, "NSGo Cloud", map[string]bool{"alice": true}
		cfg.CloudEnabled, cfg.JobsEnabled, cfg.Support = false, false, testSupport
		cfg.Builds = config.Builds{Enabled: true, ArtifactDir: t.TempDir(), MaxRunners: 10, RunnerURL: "http://runner.test", Site: config.SitePublic, Apple: config.AppleWaitlist}
		if edit != nil {
			edit(cfg)
		}
	})
}

// signIn signs a GitHub account in with its own browser, and returns the answer to the callback.
func (h *harness) signIn(t *testing.T, login string, githubID int64) (*harness, *http.Response, string) {
	t.Helper()
	token := login + "-token"
	h.github.codes[login+"-code"], h.github.users[token] = token, githubclient.User{ID: githubID, Login: login}
	other := *h
	jar, _ := cookiejar.New(nil)
	other.client = &http.Client{Jar: jar, CheckRedirect: h.client.CheckRedirect}
	resp, _ := other.get(t, "/auth/start")
	resp, body := other.get(t, "/auth/callback?code="+login+"-code&state="+url.QueryEscape(stateFromLocation(t, resp)))
	return &other, resp, body
}

func TestClosedDeploymentAdmitsInvitedPeople(t *testing.T) {
	h, ctx := closedHarness(t, nil), context.Background()
	signIn := func(login string, githubID int64, status int, location string) *harness {
		t.Helper()
		other, resp, _ := h.signIn(t, login, githubID)
		if resp.StatusCode != status || resp.Header.Get("Location") != location {
			t.Fatalf("%s = %d %q, want %d %q", login, resp.StatusCode, resp.Header.Get("Location"), status, location)
		}
		return other
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	signIn("alice", 1, http.StatusFound, "/builds")

	// A stranger learns whom to ask.
	_, resp, body := h.signIn(t, "mallory", 66)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, `href="mailto:support@example.com?subject=Access%20to%20NSGo%20Cloud"`) || !strings.Contains(body, "write to support@example.com") {
		t.Fatalf("stranger = %d\n%s", resp.StatusCode, body)
	}
	if _, err := h.store.UserByLogin(ctx, "mallory"); err == nil {
		t.Fatal("a refused account was stored")
	}

	alice, err := h.store.UserByLogin(ctx, "alice")
	must(err)
	team, err := h.store.CreateWorkspace(ctx, alice.ID, "Acme", h.app.now())
	must(err)
	must(h.store.SetWorkspacePlan(ctx, team.ID, "team"))
	invitation, err := h.store.Invite(ctx, store.Invitation{WorkspaceID: team.ID, GitHubID: 2, Login: "bob", Role: store.RoleDeveloper, InvitedBy: "alice", ExpiresAt: h.app.now().Add(time.Hour)})
	must(err)
	// The login of an invited person can belong to someone else by now.
	signIn("bob", 99, http.StatusForbidden, "")
	bob := signIn("bob", 2, http.StatusFound, "/workspace")
	if got := bob.send(t, "/invitations/"+apiID(invitation.ID)+"/accept", nil); got != http.StatusSeeOther {
		t.Fatalf("accept = %d", got)
	}
	// The invitation is gone, and the team still admits its members.
	signIn("bob", 2, http.StatusFound, "/builds")

	// Whoever leaves the team has no access left, not even with a team of their own.
	member, err := h.store.UserByLogin(ctx, "bob")
	must(err)
	_, err = h.store.CreateWorkspace(ctx, member.ID, "Back door", h.app.now())
	must(err)
	must(h.store.RemoveMember(ctx, team.ID, member.ID))
	signIn("bob", 2, http.StatusForbidden, "")

	must(h.store.GrantAccess(ctx, store.AccessGrant{GitHubID: 3, Login: "carol", CreatedAt: h.app.now()}))
	carol := signIn("carol", 3, http.StatusFound, "/builds")
	must(h.store.RevokeAccess(ctx, 3, "carol", h.app.now()))
	if resp, _ := carol.get(t, "/builds"); resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/login" {
		t.Fatalf("the session of a revoked account = %d", resp.StatusCode)
	}
	signIn("carol", 3, http.StatusForbidden, "")
	// A revocation outranks everything else that admits people.
	must(h.store.RevokeAccess(ctx, 1, "alice", h.app.now()))
	signIn("alice", 1, http.StatusForbidden, "")
}

// The runner service sets no support address, and its pages stay as they were.
func TestDeploymentWithoutSupportAddress(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		singleUser(t, gh)
		cfg.Edition, cfg.SignupAllowlist = config.Official, map[string]bool{"alice": true}
	})
	_, resp, body := h.signIn(t, "mallory", 66)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "This deployment does not allow new accounts.") || strings.Contains(body, "mailto:") {
		t.Fatalf("stranger = %d\n%s", resp.StatusCode, body)
	}
	// Invitations come from builds, which are off here, so one left in the database admits nobody.
	owner, err := h.store.UpsertUser(t.Context(), 1, "alice", "", "")
	if err != nil {
		t.Fatal(err)
	}
	team, err := h.store.CreateWorkspace(t.Context(), owner.ID, "Left over", h.app.now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.Invite(t.Context(), store.Invitation{WorkspaceID: team.ID, GitHubID: 66, Login: "mallory", Role: store.RoleViewer, InvitedBy: "alice", ExpiresAt: h.app.now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, resp, _ := h.signIn(t, "mallory", 66); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("an invited stranger = %d", resp.StatusCode)
	}
	if _, body := h.get(t, "/login"); !strings.Contains(body, "Access is limited to allowlisted accounts.") || strings.Contains(body, "foot-links") {
		t.Fatalf("sign-in page:\n%s", body)
	}
	alice, resp, _ := h.signIn(t, "alice", 1)
	if resp.Header.Get("Location") != "/dashboard" {
		t.Fatalf("alice = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, body := alice.get(t, "/dashboard"); !strings.Contains(body, `href="/runners"`) || !strings.Contains(body, `href="/dashboard#agents"`) || strings.Contains(body, `href="/builds"`) || strings.Contains(body, "foot-links") {
		t.Fatalf("dashboard:\n%s", body)
	}
}

func TestSupportMailLinks(t *testing.T) {
	v := supportView{config.Support{Email: "help?x@example.com"}}
	if got, want := v.Mail("Build #7 & more"), "mailto:help%3Fx@example.com?subject=Build%20%237%20%26%20more"; got != want {
		t.Fatalf("link = %q, want %q", got, want)
	}
	if v := (supportView{}); v.Any() || v.Mail("x") != "" || v.contact("x", "y") != (pageLink{}) {
		t.Fatal("a deployment without a support address has links")
	}
}
