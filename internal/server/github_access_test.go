package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// expiringHarness signs alice in with a token of eight hours. Its refresh token
// gives "alice-token-2" once.
func expiringHarness(t *testing.T) *buildHarness {
	t.Helper()
	h := newBuildHarness(t, "", "starter")
	h.app.now = func() time.Time { return h.clock }
	gh := h.github
	gh.grants = map[string]githubclient.Token{
		"alice-code": {Access: "alice-token", Refresh: "refresh-1", ExpiresAt: h.clock.Add(8 * time.Hour)},
	}
	gh.refreshes = map[string]githubclient.Token{
		"refresh-1": {Access: "alice-token-2", Refresh: "refresh-2", ExpiresAt: h.clock.Add(17 * time.Hour)},
	}
	gh.users["alice-token-2"] = gh.users["alice-token"]
	gh.insts["alice-token-2"] = gh.insts["alice-token"]
	gh.repos["alice-token-2"] = gh.repos["alice-token"]
	gh.ended = map[string]bool{}
	h.logout(t)
	h.login(t, "alice-code")
	return h
}

// endToken moves the clock to when the first token no longer works.
func (b *buildHarness) endToken() {
	b.clock = b.clock.Add(9 * time.Hour)
	b.github.ended["alice-token"] = true
}

// overlapStore returns the token only when all expected requests have read it.
type overlapStore struct {
	store.Store
	reads sync.WaitGroup
}

func (o *overlapStore) GitHubToken(ctx context.Context, userID int64) ([]byte, error) {
	token, err := o.Store.GitHubToken(ctx, userID)
	o.reads.Done()
	o.reads.Wait()
	return token, err
}

func TestGitHubTokenIsRefreshed(t *testing.T) {
	h := expiringHarness(t)
	h.start(t)
	if h.github.refreshed != 0 {
		t.Fatal("a token with hours left was refreshed")
	}
	h.endToken()
	overlap := &overlapStore{Store: h.app.store}
	h.app.store = overlap
	var wait sync.WaitGroup
	statuses := make([]int, 2)
	overlap.reads.Add(len(statuses))
	for i := range statuses {
		wait.Go(func() {
			resp, err := h.client.PostForm(h.server.URL+"/builds", h.form(t, nil))
			if err != nil {
				t.Error(err)
				return
			}
			resp.Body.Close()
			statuses[i] = resp.StatusCode
		})
	}
	wait.Wait()
	if !slices.Equal(statuses, []int{http.StatusSeeOther, http.StatusSeeOther}) || h.github.refreshed != 1 {
		t.Fatalf("builds = %v after %d refreshes", statuses, h.github.refreshed)
	}
	if builds, _ := h.store.BuildsByWorkspace(context.Background(), h.workspaceID, store.BuildFilter{Limit: 10}); len(builds) != 3 {
		t.Fatalf("%d builds started", len(builds))
	}
	ciphertext, err := h.store.GitHubToken(context.Background(), 1)
	if err != nil || strings.Contains(string(ciphertext), "alice-token") || strings.Contains(string(ciphertext), "refresh-2") {
		t.Fatalf("the stored token is not encrypted: %v", err)
	}
}

func TestEndedAuthorizationIsRenewed(t *testing.T) {
	h := expiringHarness(t)
	h.endToken()
	gh := h.github
	user, _ := h.store.UserByLogin(context.Background(), "alice")

	// GitHub being down is no reason to authorize again.
	gh.refreshErr = errors.New("502")
	if resp := h.postForm(t, "/builds", h.form(t, nil)); resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("build during an outage = %d", resp.StatusCode)
	}
	gh.refreshErr = nil

	gh.refreshes = nil // The person revoked the App.
	setup := func() *http.Response {
		resp, _ := h.get(t, "/setup?installation_id=10")
		return resp
	}
	for name, request := range map[string]func() *http.Response{
		"build": func() *http.Response { return h.postForm(t, "/builds", h.form(t, nil)) },
		"trigger": func() *http.Response {
			return h.postForm(t, "/builds/triggers", h.form(t, url.Values{"ref_kind": {"tag"}, "pattern": {"v*"}}))
		},
		"refresh": func() *http.Response { return h.postForm(t, "/repositories/refresh", h.form(t, nil)) },
		"setup":   setup,
	} {
		if resp := request(); resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/auth/start" {
			t.Fatalf("%s = %d %q", name, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	// Browsers apply form-action to the redirects that follow a form.
	for _, page := range []string{"/builds", "/workspace", "/repositories"} {
		if resp, _ := h.get(t, page); !strings.Contains(resp.Header.Get("Content-Security-Policy"), "form-action 'self' https://github.test;") {
			t.Fatalf("%s policy = %s", page, resp.Header.Get("Content-Security-Policy"))
		}
	}

	authorize := func(code string) *http.Response {
		t.Helper()
		resp, _ := h.get(t, "/auth/start")
		if !strings.HasPrefix(resp.Header.Get("Location"), "https://github.test/authorize") {
			t.Fatalf("/auth/start leads to %q", resp.Header.Get("Location"))
		}
		resp, _ = h.get(t, "/auth/callback?code="+code+"&state="+url.QueryEscape(stateFromLocation(t, resp)))
		return resp
	}
	// Another GitHub account must not end up behind alice's session.
	gh.codes["bob-code"], gh.users["bob-token"] = "bob-token", githubclient.User{ID: 2, Login: "bob"}
	session := h.cookie(t, sessionCookie)
	if resp := authorize("bob-code"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("another account = %d", resp.StatusCode)
	}
	if _, err := h.app.userGitHubToken(context.Background(), user.ID); !errors.Is(err, githubclient.ErrUnauthorized) {
		t.Fatalf("another account changed the token: %v", err)
	}
	if _, err := h.store.UserByLogin(context.Background(), "bob"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("another account was created: %v", err)
	}

	gh.grants["alice-code"] = githubclient.Token{Access: "alice-token-2", Refresh: "refresh-2", ExpiresAt: h.clock.Add(8 * time.Hour)}
	if resp := authorize("alice-code"); resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/builds" {
		t.Fatalf("authorize again = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if h.cookie(t, sessionCookie) != session {
		t.Fatal("authorizing again changed the session")
	}
	if resp := h.postForm(t, "/builds", h.form(t, nil)); !strings.HasPrefix(resp.Header.Get("Location"), "/builds/") {
		t.Fatalf("build after authorizing again = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}

	// GitHub can also end a token before its time.
	gh.ended["alice-token-2"] = true
	if resp := h.postForm(t, "/builds", h.form(t, nil)); resp.Header.Get("Location") != "/auth/start" {
		t.Fatalf("revoked access token = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestUnreadableTokenNeedsAuthorization(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	bare, err := h.app.box.Seal([]byte("ghu_saved_before_refreshing"))
	if err != nil {
		t.Fatal(err)
	}
	for name, ciphertext := range map[string][]byte{"another key": []byte(strings.Repeat("x", 40)), "a bare token": bare} {
		if err := h.store.SaveGitHubToken(context.Background(), 1, ciphertext); err != nil {
			t.Fatal(err)
		}
		if resp := h.postForm(t, "/builds", h.form(t, nil)); resp.Header.Get("Location") != "/auth/start" {
			t.Errorf("%s = %d %q", name, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
}

// teamHarness has alice and bob in one organization. Bob cannot read the
// repository "acme/secret", and nobody has connected the installation.
func teamHarness(t *testing.T) (alice, bob *harness) {
	t.Helper()
	alice = newHarness(t, func(_ *config.Config, gh *fakeGitHub) {
		singleUser(t, gh)
		gh.repos["alice-token"][10] = []githubclient.Repo{{ID: 101, FullName: "acme/one", Private: true}, {ID: 102, FullName: "acme/secret", Private: true}}
		gh.codes["bob-code"] = "bob-token"
		gh.users["bob-token"] = githubclient.User{ID: 2, Login: "bob"}
		gh.insts["bob-token"] = []githubclient.Installation{{ID: 10, AccountLogin: "acme"}}
		gh.repos["bob-token"] = map[int64][]githubclient.Repo{10: {{ID: 101, FullName: "acme/one", Private: true}}}
	})
	other := *alice
	jar, _ := cookiejar.New(nil)
	other.client = &http.Client{Jar: jar, CheckRedirect: alice.client.CheckRedirect}
	alice.login(t, "alice-code")
	other.login(t, "bob-code")
	return alice, &other
}

func (h *harness) sees(t *testing.T, login string) []string {
	t.Helper()
	user, err := h.store.UserByLogin(context.Background(), login)
	if err != nil {
		t.Fatal(err)
	}
	repos, err := h.store.RepositoriesByUser(context.Background(), user.ID)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, repo := range repos {
		names = append(names, repo.FullName)
	}
	slices.Sort(names)
	return names
}

func TestMembersShareAnInstallation(t *testing.T) {
	alice, bob := teamHarness(t)
	ctx := context.Background()
	both, one := []string{"acme/one", "acme/secret"}, []string{"acme/one"}
	if a, b := alice.sees(t, "alice"), alice.sees(t, "bob"); !slices.Equal(a, both) || !slices.Equal(b, one) {
		t.Fatalf("after sign-in alice sees %v and bob %v", a, b)
	}
	// Signing in, refreshing or following a link does not make anyone run the
	// organization's jobs.
	if got := bob.send(t, "/repositories/refresh", nil); got != http.StatusSeeOther {
		t.Fatalf("refresh = %d", got)
	}
	for _, state := range []string{"", "&state=forged"} {
		if resp, _ := bob.get(t, "/setup?installation_id=10&setup_action=update"+state); resp.Header.Get("Location") != "/dashboard" {
			t.Fatalf("setup without our state = %d %q", resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	if owner, err := alice.store.UserIDByInstallationGitHubID(ctx, 10); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the installation belongs to %d", owner)
	}

	alice.connect(t, "10")
	bob.connect(t, "10")
	if a, b := alice.sees(t, "alice"), alice.sees(t, "bob"); !slices.Equal(a, both) || !slices.Equal(b, one) {
		t.Fatalf("after both connected alice sees %v and bob %v", a, b)
	}
	for name, h := range map[string]*harness{"alice": alice, "bob": bob} {
		if _, page := h.get(t, "/repositories"); !strings.Contains(page, "acme/one") || strings.Contains(page, "acme/secret") != (name == "alice") {
			t.Fatalf("%s has the wrong repositories page", name)
		}
	}
	// Bob can only pause the repository for himself.
	if got := bob.send(t, "/repositories/101/active", url.Values{"active": {"false"}}); got != http.StatusSeeOther {
		t.Fatalf("pause = %d", got)
	}
	job := webhookJob("queued", 900, []string{"self-hosted", "linux"}, "", "")
	alice.postWebhook(t, "workflow_job", "job-1", job)
	user, _ := alice.store.UserByLogin(ctx, "alice")
	if stored, err := alice.store.JobByGitHubID(ctx, 900); err != nil || stored.UserID != user.ID {
		t.Fatalf("job = %+v %v, want alice's", stored, err)
	}
}

// TestOwnerDoesNotRunHiddenRepositories covers a repository that only another
// member can read. The owner is not told its name either.
func TestOwnerDoesNotRunHiddenRepositories(t *testing.T) {
	alice, bob := teamHarness(t)
	bob.connect(t, "10")
	job := webhookJob("queued", 901, []string{"self-hosted", "linux"}, "", "")
	job["repository"] = map[string]any{"id": 102, "full_name": "acme/secret", "private": true}
	alice.postWebhook(t, "workflow_job", "job-2", job)
	if _, err := alice.store.JobByGitHubID(context.Background(), 901); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("bob runs a job of a repository that he cannot read: %v", err)
	}
	for _, path := range []string{"/dashboard", "/queue", "/jobs", "/events"} {
		if _, page := bob.get(t, path); strings.Contains(page, "acme/secret") {
			t.Fatalf("bob reads the name of a repository that he cannot read on %s", path)
		}
	}

	// One that he can read and has not synced still gives a notice.
	bob.github.repos["bob-token"][10] = append(bob.github.repos["bob-token"][10], githubclient.Repo{ID: 103, FullName: "acme/fresh", Private: true})
	job = webhookJob("queued", 902, []string{"self-hosted", "linux"}, "", "")
	job["repository"] = map[string]any{"id": 103, "full_name": "acme/fresh", "private": true}
	alice.postWebhook(t, "workflow_job", "job-3", job)
	if _, page := bob.get(t, "/jobs"); !strings.Contains(page, "acme/fresh") {
		t.Fatal("bob gets no notice of a job that did not run")
	}
}

func TestSetupFromGitHubSettings(t *testing.T) {
	h := newHarness(t, func(_ *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")
	h.github.repos["alice-token"][10] = []githubclient.Repo{{ID: 103, FullName: "acme/three"}}
	// Another installation that does not answer has nothing to do with this one.
	h.github.insts["alice-token"] = append(h.github.insts["alice-token"], githubclient.Installation{ID: 20, AccountLogin: "other"})
	h.github.repoErrs = map[int64]error{20: errors.New("403")}
	if resp, _ := h.get(t, "/setup?installation_id=10&setup_action=update"); resp.Header.Get("Location") != "/dashboard" {
		t.Fatalf("setup = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if got := h.sees(t, "alice"); !slices.Equal(got, []string{"acme/three"}) {
		t.Fatalf("alice sees %v", got)
	}
	if resp, _ := h.get(t, "/setup?installation_id=99"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("a foreign installation = %d", resp.StatusCode)
	}
	resp, _ := h.get(t, "/setup?setup_action=request")
	if resp.Header.Get("Location") != "/repositories?requested=1" {
		t.Fatalf("request = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, page := h.get(t, "/repositories?requested=1"); !strings.Contains(page, "must approve the installation") {
		t.Fatal("the page does not say that an owner must approve")
	}
}

func TestRefreshRepositories(t *testing.T) {
	h := newHarness(t, func(_ *config.Config, gh *fakeGitHub) {
		singleUser(t, gh)
		gh.insts["alice-token"] = append(gh.insts["alice-token"], githubclient.Installation{ID: 20, AccountLogin: "alice"})
		gh.repos["alice-token"][20] = []githubclient.Repo{{ID: 201, FullName: "alice/own"}}
	})
	h.login(t, "alice-code")
	if resp := h.postForm(t, "/repositories/refresh", url.Values{"csrf": {"wrong"}}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("refresh without a form = %d", resp.StatusCode)
	}

	// One organization that does not answer hides nothing and stops nothing.
	h.github.repoErrs = map[int64]error{10: errors.New("502")}
	h.github.repos["alice-token"][20] = []githubclient.Repo{{ID: 201, FullName: "alice/renamed"}}
	if got := h.send(t, "/repositories/refresh", nil); got != http.StatusBadGateway {
		t.Fatalf("partial refresh = %d", got)
	}
	if got := h.sees(t, "alice"); !slices.Equal(got, []string{"acme/one", "alice/renamed"}) {
		t.Fatalf("after a partial refresh alice sees %v", got)
	}

	h.github.repoErrs = nil
	h.github.insts["alice-token"] = h.github.insts["alice-token"][1:]
	if got := h.send(t, "/repositories/refresh", nil); got != http.StatusSeeOther {
		t.Fatalf("refresh = %d", got)
	}
	if got := h.sees(t, "alice"); !slices.Equal(got, []string{"alice/renamed"}) {
		t.Fatalf("after leaving the organization alice sees %v", got)
	}
}

func TestAccessWebhooks(t *testing.T) {
	alice, _ := teamHarness(t)
	alice.connect(t, "10")
	ctx := context.Background()
	send := func(event, action string, fields map[string]any) {
		t.Helper()
		payload := map[string]any{"action": action, "installation": map[string]any{"id": 10}}
		for key, value := range fields {
			payload[key] = value
		}
		if resp, _ := alice.postWebhook(t, event, event+action, payload); resp.StatusCode != http.StatusAccepted {
			t.Fatalf("%s %s = %d", event, action, resp.StatusCode)
		}
	}
	want := func(a, b []string) {
		t.Helper()
		if gotA, gotB := alice.sees(t, "alice"), alice.sees(t, "bob"); !slices.Equal(gotA, a) || !slices.Equal(gotB, b) {
			t.Fatalf("alice sees %v and bob %v, want %v and %v", gotA, gotB, a, b)
		}
	}
	added := []map[string]any{{"id": 102, "full_name": "acme/secret", "private": true}, {"id": 104, "full_name": "acme/new", "private": true}}
	send("installation", "created", map[string]any{"repositories": added})
	send("installation_repositories", "added", map[string]any{"repositories_added": added})
	send("repository", "created", map[string]any{"repository": added[1]})
	want([]string{"acme/one", "acme/secret"}, []string{"acme/one"})

	alice.postWebhook(t, "workflow_job", "job", webhookJob("queued", 910, []string{"self-hosted", "linux"}, "", ""))
	send("repository", "renamed", map[string]any{"repository": map[string]any{"id": 101, "full_name": "acme/uno", "private": true}})
	want([]string{"acme/secret", "acme/uno"}, []string{"acme/uno"})

	send("installation_repositories", "removed", map[string]any{"repositories_removed": []map[string]any{{"id": 101}}})
	want([]string{"acme/secret"}, []string{})
	if job, err := alice.store.JobByGitHubID(ctx, 910); err != nil || job.RepositoryFullName != "acme/uno" {
		t.Fatalf("the job of a removed repository = %+v %v", job, err)
	}
	send("installation", "deleted", nil)
	want([]string{}, []string{})
	if _, err := alice.store.UserIDByInstallationGitHubID(ctx, 10); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the installation is still there: %v", err)
	}
}

func TestRenamedAndReinstalledRepositoryBuilds(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	h.start(t)
	h.postWebhook(t, "repository", "rename", map[string]any{
		"action": "renamed", "installation": map[string]any{"id": 10}, "repository": map[string]any{"id": 101, "full_name": "acme/uno", "private": true},
	})
	if _, page := h.get(t, "/repositories"); !strings.Contains(page, "acme/uno") || strings.Contains(page, "acme/one") {
		t.Fatal("the workspace has the old name")
	}
	h.postWebhook(t, "installation", "gone", map[string]any{"action": "deleted", "installation": map[string]any{"id": 10}})
	h.github.insts["alice-token"] = []githubclient.Installation{{ID: 11, AccountLogin: "acme"}}
	h.github.repos["alice-token"] = map[int64][]githubclient.Repo{11: {{ID: 101, FullName: "acme/uno", Private: true}}}
	if got := h.send(t, "/repositories/refresh", nil); got != http.StatusSeeOther {
		t.Fatalf("refresh = %d", got)
	}
	h.start(t)
	if build := h.latest(t); build.InstallationGitHubID != 11 || build.Repository != "acme/uno" {
		t.Fatalf("build = %+v", build)
	}
}
