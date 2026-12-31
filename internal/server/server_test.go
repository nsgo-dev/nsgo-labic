package server

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/gcp"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/secretbox"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

type fakeGitHub struct {
	contents map[string]string
	// tokenErr fails SourceToken.
	tokenErr error
	fakeRunners
	fakeHook
	mu    sync.Mutex
	codes map[string]string
	// grants are the tokens of codes that expire, and refreshes what each
	// refresh token returns once.
	grants    map[string]githubclient.Token
	refreshes map[string]githubclient.Token
	refreshed int
	// refreshErr is an outage. ended holds tokens that GitHub refuses.
	refreshErr error
	ended      map[string]bool
	repoErrs   map[int64]error
	users      map[string]githubclient.User
	insts      map[string][]githubclient.Installation
	repos      map[string]map[int64][]githubclient.Repo
	// files holds the paths in a repository, by its id, and fileErr is an outage. fileDeadline is when the last lookup had to end.
	files        map[int64][]string
	fileErr      error
	fileDeadline time.Time
	// head is the commit of every ref, when it is set. onResolve runs before a ref is looked up.
	head      string
	onResolve func()
	removeErr error
	removed   []string
	// revokeErr is why GitHub does not end an authorization, and revoked holds the tokens of those that it ended.
	revokeErr error
	revoked   []string
	statuses  []string
	// access is what a user may do with the repositories that they see, by the user's id. Others may write. accessErr is an outage.
	access    map[int64]githubclient.Access
	accessErr error
	// onStatus runs before a status is stored, and can refuse it.
	onStatus func(githubclient.CommitStatus) error
	// statusTexts holds what the statuses say.
	statusTexts []string
}

func (f *fakeGitHub) AuthorizeURL(state string) string {
	return "https://github.test/authorize?state=" + url.QueryEscape(state)
}

func (f *fakeGitHub) InstallURL(state string) string {
	return "https://github.test/install?state=" + url.QueryEscape(state)
}

func (f *fakeGitHub) ExchangeCode(_ context.Context, code string) (githubclient.Token, error) {
	if token, ok := f.grants[code]; ok {
		return token, nil
	}
	token, ok := f.codes[code]
	if !ok {
		return githubclient.Token{}, errors.New("bad code")
	}
	return githubclient.Token{Access: token}, nil
}

func (f *fakeGitHub) RefreshToken(_ context.Context, refresh string) (githubclient.Token, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refreshErr != nil {
		return githubclient.Token{}, f.refreshErr
	}
	token, ok := f.refreshes[refresh]
	if !ok {
		return githubclient.Token{}, githubclient.ErrUnauthorized
	}
	delete(f.refreshes, refresh)
	f.refreshed++
	return token, nil
}

func (f *fakeGitHub) User(_ context.Context, token string) (githubclient.User, error) {
	user, ok := f.users[token]
	if !ok {
		return githubclient.User{}, errors.New("bad token")
	}
	return user, nil
}

func (f *fakeGitHub) LookupUser(_ context.Context, token, login string) (githubclient.User, error) {
	if f.ended[token] {
		return githubclient.User{}, githubclient.ErrUnauthorized
	}
	for _, user := range f.users {
		if strings.EqualFold(user.Login, login) {
			return user, nil
		}
	}
	return githubclient.User{}, githubclient.ErrUserNotFound
}

func (f *fakeGitHub) Installations(_ context.Context, token string) ([]githubclient.Installation, error) {
	if f.ended[token] {
		return nil, githubclient.ErrUnauthorized
	}
	return f.insts[token], nil
}

func (f *fakeGitHub) InstallationRepositories(_ context.Context, token string, id int64) ([]githubclient.Repo, error) {
	if f.ended[token] {
		return nil, githubclient.ErrUnauthorized
	}
	if err := f.repoErrs[id]; err != nil {
		return nil, err
	}
	return f.repos[token][id], nil
}

func (f *fakeGitHub) RemoveRunner(_ context.Context, installationID int64, owner, repo, runnerName string) error {
	if f.removeErr != nil {
		return f.removeErr
	}
	f.removed = append(f.removed, fmt.Sprintf("%d:%s/%s:%s", installationID, owner, repo, runnerName))
	return nil
}

func (f *fakeGitHub) RegistrationToken(_ context.Context, installationID int64, owner, repo string) (string, error) {
	return "reg-" + owner + "/" + repo, nil
}

// SourceToken puts the repositories into the token, such as "source-10-101-102".
func (f *fakeGitHub) SourceToken(_ context.Context, installationID int64, repositoryIDs ...int64) (string, error) {
	token := fmt.Sprintf("source-%d", installationID)
	for _, id := range repositoryIDs {
		token += fmt.Sprintf("-%d", id)
	}
	return token, f.tokenErr
}

// FirstFile knows the files in contents, by their path.
func (f *fakeGitHub) FirstFile(_ context.Context, _, _ int64, _, _ string, files []string) (string, []byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, file := range files {
		if content, ok := f.contents[file]; ok {
			return file, []byte(content), f.fileErr
		}
	}
	return "", nil, f.fileErr
}

// HasFile finds every file of a repository without a list of its own.
func (f *fakeGitHub) HasFile(ctx context.Context, _, repositoryID int64, _, _, file string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fileDeadline, _ = ctx.Deadline()
	if f.fileErr != nil {
		return false, f.fileErr
	}
	files, listed := f.files[repositoryID]
	return !listed || slices.Contains(files, file), nil
}

// ResolveRef knows "both" as a branch and a tag, names that start with v as tags, pull requests and ids as commits, and other names as branches.
func (f *fakeGitHub) ResolveRef(_ context.Context, _, _ int64, _, kind, name string) (githubclient.Ref, error) {
	if f.onResolve != nil {
		f.onResolve()
	}
	ref := githubclient.Ref{Kind: githubclient.Branch, CommitSHA: cmp.Or(f.head, strings.Repeat("a", 40))}
	switch {
	case name == "missing":
		return githubclient.Ref{}, githubclient.ErrRefNotFound
	case name == "both" && kind == "":
		return githubclient.Ref{}, githubclient.ErrAmbiguousRef
	case name == "both":
		ref.Kind = kind
	case strings.HasPrefix(name, "pull/"):
		ref.Kind = ""
	case len(name) >= 40:
		ref = githubclient.Ref{CommitSHA: name}
	case strings.HasPrefix(name, "v"):
		ref.Kind = githubclient.Tag
	}
	if kind != "" && ref.Kind != kind {
		return githubclient.Ref{}, githubclient.ErrRefNotFound
	}
	return ref, nil
}

func (f *fakeGitHub) Access(_ context.Context, installationID, repositoryID int64, _ string, user githubclient.User) (githubclient.Access, error) {
	if f.accessErr != nil {
		return githubclient.NoAccess, f.accessErr
	}
	for token, known := range f.users {
		if known.ID != user.ID {
			continue
		}
		for _, repo := range f.repos[token][installationID] {
			if repo.ID == repositoryID {
				return cmp.Or(f.access[user.ID], githubclient.Write), nil
			}
		}
	}
	return githubclient.NoAccess, nil
}

func (f *fakeGitHub) SetCommitStatus(_ context.Context, _, _ int64, fullName, sha string, status githubclient.CommitStatus) error {
	if f.onStatus != nil {
		if err := f.onStatus(status); err != nil {
			return err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statuses = append(f.statuses, fmt.Sprintf("%s@%.1s %s %s", fullName, sha, status.Context, status.State))
	f.statusTexts = append(f.statusTexts, status.Description)
	return nil
}

type fakeGCP struct {
	validated      int
	createErr      error
	validateErr    error
	deleteErr      error
	stopErr        error
	startErr       error
	created        []gcp.Spec
	deleted        []string
	stopped        []string
	started        []string
	instanceStatus string
	statusErr      error
}

func (f *fakeGCP) Validate(context.Context, []byte, string, string, string, string) error {
	f.validated++
	return f.validateErr
}

func (f *fakeGCP) CreateInstance(_ context.Context, _ []byte, spec gcp.Spec) (string, error) {
	if f.createErr != nil {
		return "", f.createErr
	}
	f.created = append(f.created, spec)
	return spec.Name, nil
}

func (f *fakeGCP) WaitOperation(context.Context, []byte, string, string, string) error { return nil }

func (f *fakeGCP) ListInstances(context.Context, []byte, string, string, map[string]string) ([]gcp.Instance, error) {
	return nil, nil
}

func (f *fakeGCP) Preempted(context.Context, []byte, string, string, string) (bool, error) {
	return false, nil
}

func (f *fakeGCP) GetInstanceStatus(context.Context, []byte, string, string, string) (string, error) {
	if f.statusErr != nil {
		return "", f.statusErr
	}
	if f.instanceStatus == "" {
		return "RUNNING", nil
	}
	return f.instanceStatus, nil
}

func (f *fakeGCP) DeleteInstance(_ context.Context, _ []byte, _ string, _ string, name string) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	f.deleted = append(f.deleted, name)
	return nil
}

func (f *fakeGCP) StopInstance(_ context.Context, _ []byte, _ string, _ string, name string) error {
	if f.stopErr != nil {
		return f.stopErr
	}
	f.stopped = append(f.stopped, name)
	return nil
}

func (f *fakeGCP) StartInstance(_ context.Context, _ []byte, _ string, _ string, name string) error {
	if f.startErr != nil {
		return f.startErr
	}
	f.started = append(f.started, name)
	return nil
}

type harness struct {
	server *httptest.Server
	// handling is how many requests the server works on, also after their answer.
	handling *atomic.Int64
	app      *Server
	store    *store.Memory
	github   *fakeGitHub
	gcp      *fakeGCP
	cfg      config.Config
	client   *http.Client
}

func newHarness(t *testing.T, edit func(*config.Config, *fakeGitHub)) *harness {
	t.Helper()
	cfg := config.Config{
		Edition:         config.Community,
		Brand:           "Labic",
		BaseURL:         "http://example.test",
		SecretKey:       []byte(strings.Repeat("k", 32)),
		SessionTTL:      time.Hour,
		RunnerMaxActive: 20,
		CloudEnabled:    true,
		JobsEnabled:     true,
		Agents:          config.DefaultAgentLimits(),
		GitHub:          config.GitHub{WebhookSecret: "test-webhook-secret"},
		Billing: config.Billing{CreditsPerMinute: map[string]int64{
			"linux": 1, "windows": 2, "macos": 6,
		}},
	}
	gh := &fakeGitHub{
		codes: map[string]string{},
		users: map[string]githubclient.User{},
		insts: map[string][]githubclient.Installation{},
		repos: map[string]map[int64][]githubclient.Repo{},
	}
	if edit != nil {
		edit(&cfg, gh)
	}
	box, err := secretbox.New(cfg.SecretKey)
	if err != nil {
		t.Fatal(err)
	}
	st := store.NewMemory()
	cloud := &fakeGCP{}
	app, err := New(cfg, st, gh, cloud, box)
	if err != nil {
		t.Fatal(err)
	}
	handling, handler := &atomic.Int64{}, app.Handler()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handling.Add(1)
		defer handling.Add(-1)
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	jar, _ := cookiejar.New(nil)
	return &harness{
		server: ts, handling: handling,
		app:    app,
		store:  st,
		github: gh,
		gcp:    cloud,
		cfg:    cfg,
		client: &http.Client{
			Jar:           jar,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func (h *harness) get(t *testing.T, path string) (*http.Response, string) {
	t.Helper()
	resp, err := h.client.Get(h.server.URL + path)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, string(body)
}

func (h *harness) postForm(t *testing.T, path string, form url.Values) *http.Response {
	t.Helper()
	resp, err := h.client.PostForm(h.server.URL+path, form)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	resp.Body.Close()
	return resp
}

func (h *harness) cookie(t *testing.T, name string) string {
	t.Helper()
	parsed, _ := url.Parse(h.server.URL)
	for _, cookie := range h.client.Jar.Cookies(parsed) {
		if cookie.Name == name {
			return cookie.Value
		}
	}
	return ""
}

func stateFromLocation(t *testing.T, resp *http.Response) string {
	t.Helper()
	location, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatalf("location: %v", err)
	}
	state := location.Query().Get("state")
	if state == "" {
		t.Fatalf("no state in %q", location)
	}
	return state
}

func (h *harness) login(t *testing.T, code string) {
	t.Helper()
	resp, _ := h.get(t, "/auth/start")
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("/auth/start = %d", resp.StatusCode)
	}
	state := stateFromLocation(t, resp)
	resp, _ = h.get(t, "/auth/callback?code="+code+"&state="+url.QueryEscape(state))
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/dashboard" {
		t.Fatalf("callback = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func (h *harness) connect(t *testing.T, installationID string) {
	t.Helper()
	resp, _ := h.get(t, "/install")
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("/install = %d", resp.StatusCode)
	}
	state := stateFromLocation(t, resp)
	resp, _ = h.get(t, "/setup?installation_id="+installationID+"&state="+url.QueryEscape(state))
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/dashboard" {
		t.Fatalf("setup = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func singleUser(t *testing.T, gh *fakeGitHub) {
	gh.codes["alice-code"] = "alice-token"
	gh.users["alice-token"] = githubclient.User{ID: 1, Login: "alice", Name: "Alice"}
	gh.insts["alice-token"] = []githubclient.Installation{{ID: 10, AccountLogin: "acme"}}
	gh.repos["alice-token"] = map[int64][]githubclient.Repo{
		10: {{ID: 101, FullName: "acme/one", Private: true, DefaultBranch: "main"}},
	}
}

func TestLoginFlowStoresHashedSession(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")

	resp, body := h.get(t, "/dashboard")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dashboard = %d", resp.StatusCode)
	}
	if !strings.Contains(body, "alice") {
		t.Fatal("dashboard does not name the user")
	}

	raw := h.cookie(t, sessionCookie)
	if raw == "" {
		t.Fatal("session cookie missing")
	}
	sum := sha256.Sum256([]byte(raw))
	hash := hex.EncodeToString(sum[:])
	if _, err := h.store.SessionByHash(context.Background(), hash); err != nil {
		t.Fatalf("session not stored by hash: %v", err)
	}
	if _, err := h.store.SessionByHash(context.Background(), raw); err == nil {
		t.Fatal("raw session token is stored")
	}
}

func TestStateMismatchIsRejected(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	resp, _ := h.get(t, "/auth/callback?code=alice-code&state=forged")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("callback with forged state = %d", resp.StatusCode)
	}
}

func TestDashboardRequiresLogin(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	resp, _ := h.get(t, "/dashboard")
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/login" {
		t.Fatalf("dashboard = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestExpiredSessionIsRejected(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		cfg.SessionTTL = -time.Second
		singleUser(t, gh)
	})
	h.login(t, "alice-code")
	resp, _ := h.get(t, "/dashboard")
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/login" {
		t.Fatalf("expired session = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestLogoutNeedsCSRFAndClearsSession(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")

	resp := h.postForm(t, "/logout", url.Values{"csrf": {"wrong"}})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("logout with bad csrf = %d", resp.StatusCode)
	}

	token := h.cookie(t, csrfCookie)
	if token == "" {
		t.Fatal("csrf cookie missing")
	}
	resp = h.postForm(t, "/logout", url.Values{"csrf": {token}})
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/login" {
		t.Fatalf("logout = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	resp, _ = h.get(t, "/dashboard")
	if resp.StatusCode != http.StatusFound {
		t.Fatal("session survived logout")
	}
}

func TestRepositoryAuthorization(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		singleUser(t, gh)
		gh.repos["alice-token"][10] = []githubclient.Repo{
			{ID: 101, FullName: "acme/one", Private: true},
			{ID: 102, FullName: "acme/two"},
		}
	})
	h.login(t, "alice-code")
	h.connect(t, "10")

	resp, body := h.get(t, "/api/repos")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("repos api = %d", resp.StatusCode)
	}
	var payload struct {
		Repositories []repoJSON `json:"repositories"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Repositories) != 2 {
		t.Fatalf("repos = %d", len(payload.Repositories))
	}

	resp, _ = h.get(t, "/api/repos/101")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("selected repo = %d", resp.StatusCode)
	}
	resp, _ = h.get(t, "/api/repos/999")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("unselected repo = %d", resp.StatusCode)
	}
}

func TestSelectedRepositoriesFollowInstallation(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		singleUser(t, gh)
		gh.repos["alice-token"][10] = []githubclient.Repo{{ID: 101, FullName: "acme/one"}}
	})
	h.login(t, "alice-code")
	h.connect(t, "10")

	resp, _ := h.get(t, "/api/repos")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("repos api = %d", resp.StatusCode)
	}
	if resp, _ := h.get(t, "/api/repos/102"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("repository outside the selection = %d", resp.StatusCode)
	}
}

func TestCrossTenantRepositoryIsForbidden(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		singleUser(t, gh)
		gh.codes["bob-code"] = "bob-token"
		gh.users["bob-token"] = githubclient.User{ID: 2, Login: "bob", Name: "Bob"}
		gh.insts["bob-token"] = []githubclient.Installation{{ID: 20, AccountLogin: "bob"}}
		gh.repos["bob-token"] = map[int64][]githubclient.Repo{
			20: {{ID: 201, FullName: "bob/one"}},
		}
	})
	h.login(t, "bob-code")
	h.connect(t, "20")

	if resp, _ := h.get(t, "/api/repos/101"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("alice's repo visible to bob: %d", resp.StatusCode)
	}
	if resp, _ := h.get(t, "/api/repos/201"); resp.StatusCode != http.StatusOK {
		t.Fatalf("bob's repo = %d", resp.StatusCode)
	}

	resp, body := h.get(t, "/dashboard")
	if resp.StatusCode != http.StatusOK || strings.Contains(body, "acme/one") {
		t.Fatal("dashboard leaked another account's repository")
	}
}

func TestInstallationOwnershipIsVerified(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")

	resp, _ := h.get(t, "/install")
	state := stateFromLocation(t, resp)
	resp, _ = h.get(t, "/setup?installation_id=999&state="+url.QueryEscape(state))
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("foreign installation = %d", resp.StatusCode)
	}
}

func TestAuditTrail(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")
	h.connect(t, "10")

	resp, body := h.get(t, "/dashboard")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dashboard = %d", resp.StatusCode)
	}
	for _, action := range []string{"login", "installation_synced"} {
		if !strings.Contains(body, action) {
			t.Fatalf("audit is missing %q", action)
		}
	}
}

func TestOfficialEditionRejectsUnknownAccounts(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		cfg.Edition = config.Official
		cfg.SignupAllowlist = map[string]bool{"someoneelse": true}
		singleUser(t, gh)
	})
	resp, _ := h.get(t, "/auth/start")
	state := stateFromLocation(t, resp)
	resp, _ = h.get(t, "/auth/callback?code=alice-code&state="+url.QueryEscape(state))
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("allowlisted edition accepted a stranger: %d", resp.StatusCode)
	}
}

func TestHealthEndpoint(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	resp, body := h.get(t, "/healthz")
	if resp.StatusCode != http.StatusOK || body != "ok" {
		t.Fatalf("health = %d %q", resp.StatusCode, body)
	}
}

func (h *harness) seedCredits(t *testing.T, credits int64) {
	t.Helper()
	if err := h.store.AddCredits(context.Background(), 1, credits, "", 0, 0, "test seed"); err != nil {
		t.Fatal(err)
	}
}

// repoHarness signs in, connects an installation and returns the harness.
func repoHarness(t *testing.T, edit func(*config.Config, *fakeGitHub)) *harness {
	t.Helper()
	h := newHarness(t, edit)
	h.login(t, "alice-code")
	h.connect(t, "10")
	return h
}

func (h *harness) postFormBody(t *testing.T, path string, form url.Values) (*http.Response, string) {
	t.Helper()
	resp, err := h.client.PostForm(h.server.URL+path, form)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(body)
}

func (h *harness) logout(t *testing.T) {
	t.Helper()
	form := url.Values{"csrf": {h.cookie(t, csrfCookie)}}
	if resp, _ := h.postFormBody(t, "/logout", form); resp.StatusCode != http.StatusFound {
		t.Fatalf("logout = %d", resp.StatusCode)
	}
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
