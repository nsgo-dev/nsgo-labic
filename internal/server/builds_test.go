package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/buildrunner"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/githubstub"
	"github.com/nsgo-dev/nsgo-labic/internal/launcher"
	"github.com/nsgo-dev/nsgo-labic/internal/secretbox"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// fakeLauncher records machines instead of creating them.
type fakeLauncher struct {
	mu         sync.Mutex
	launched   []launcher.Request
	destroyed  []string
	launchErr  error
	destroyErr error
	// onLaunch runs during each launch.
	onLaunch func(launcher.Request)
}

func (f *fakeLauncher) Places() []launcher.Place {
	return []launcher.Place{{Zone: "a", MachineType: "e2"}}
}

func (f *fakeLauncher) List(context.Context) ([]launcher.Machine, error) { return nil, nil }

func (f *fakeLauncher) Launch(_ context.Context, req launcher.Request) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.onLaunch != nil {
		f.onLaunch(req)
	}
	if f.launchErr != nil {
		return f.launchErr
	}
	f.launched = append(f.launched, req)
	return nil
}

func (f *fakeLauncher) Destroy(_ context.Context, name, _ string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.destroyErr != nil {
		return false, f.destroyErr
	}
	f.destroyed = append(f.destroyed, name)
	return true, nil
}

func (f *fakeLauncher) last(t *testing.T) launcher.Request {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.launched) == 0 {
		t.Fatal("nothing was launched")
	}
	return f.launched[len(f.launched)-1]
}

// sourceServer is GitHub's side of a build: acme/one with one commit, and others that the token can be for. It refuses requests without the token of the build, and any request after the token is revoked.
type sourceServer struct {
	*httptest.Server
	git *githubstub.Git
	mu  sync.Mutex
	// token is what the runner gets, and ids what the repositories in it are called.
	token   string
	ids     map[string]string
	revoked bool
}

func newSourceServer(t *testing.T, files map[string]string) *sourceServer {
	t.Helper()
	s := &sourceServer{token: "source-10-101", ids: map[string]string{"acme/one": "101"}}
	allowed := func(token string) bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return !s.revoked && token == s.token
	}
	git, err := githubstub.NewGit(func(token, name string) bool {
		return allowed(token) && slices.Contains(strings.Split(token, "-")[2:], s.ids[name])
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { git.Close() })
	s.git = git
	if err := git.Add("acme/one", githubstub.Source{Files: files}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/acme/", git)
	mux.HandleFunc("DELETE /installation/token", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		s.mu.Lock()
		s.revoked = true
		s.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	s.Server = httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

// newSourceHarness is newBuildHarness with a source that a runner can fetch.
func newSourceHarness(t *testing.T, source *sourceServer, plan string) *buildHarness {
	t.Helper()
	h := newBuildHarness(t, source.URL, plan)
	h.github.head = source.git.Head("acme/one")
	return h
}

type buildHarness struct {
	*harness
	machines    *fakeLauncher
	clock       time.Time
	workspaceID int64
}

func newBuildHarness(t *testing.T, githubAPI, plan string) *buildHarness {
	t.Helper()
	return buildHarnessWith(t, githubAPI, plan, nil)
}

func newBuildHarnessWithStripe(t *testing.T) *buildHarness {
	t.Helper()
	return buildHarnessWith(t, "", "", func(b *config.Builds) {
		b.StripeKey, b.StripePrices = "rk_test_x", map[string]string{"starter": "price_starter", "team": "price_team", "credits": "price_credits"}
		b.StripeOldPrices = map[string]string{"price_starter_2025": "starter"}
	})
}

func buildHarnessWith(t *testing.T, githubAPI, plan string, edit func(*config.Builds)) *buildHarness {
	t.Helper()
	h := repoHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		singleUser(t, gh)
		cfg.GitHub.APIBaseURL, cfg.GitHub.OAuthBaseURL = githubAPI, githubAPI+"/login/oauth"
		// Tests move the clock across months.
		cfg.SessionTTL = 10 * 365 * 24 * time.Hour
		cfg.Builds = config.Builds{Enabled: true, ArtifactDir: t.TempDir(), MaxRunners: 10, RunnerURL: "http://runner.test", Apple: config.AppleOn}
		if edit != nil {
			edit(&cfg.Builds)
		}
	})
	box, err := secretbox.New([]byte(strings.Repeat("s", 32)))
	if err != nil {
		t.Fatal(err)
	}
	b := &buildHarness{harness: h, machines: &fakeLauncher{}, clock: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	h.app.UseBuilds(b.machines, secretbox.NewVault(box, nil))
	h.app.background = func(work func()) { work() }
	user, err := h.store.UserByLogin(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	personal, err := h.store.PersonalWorkspace(context.Background(), user.ID)
	if err != nil {
		t.Fatal(err)
	}
	b.workspaceID = personal.ID
	if plan != "" {
		if err := h.store.SetWorkspacePlan(context.Background(), personal.ID, plan); err != nil {
			t.Fatal(err)
		}
	}
	return b
}

func (b *buildHarness) form(t *testing.T, changes url.Values) url.Values {
	form := url.Values{"csrf": {b.cookie(t, csrfCookie)}, "repository": {"101"}, "ref": {"main"}, "target": {"linux_x64"}, "app_dir": {"."}, "systems": {"linux"}}
	for key, value := range changes {
		form[key] = value
	}
	return form
}

// allowSigning replaces the branches and tags that may sign.
func (b *buildHarness) allowSigning(t *testing.T, branches, tags string) {
	t.Helper()
	if resp := b.postForm(t, "/builds/signing-refs", b.form(t, url.Values{"branches": {branches}, "tags": {tags}})); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save branches and tags = %d", resp.StatusCode)
	}
}

func (b *buildHarness) start(t *testing.T) store.Build {
	t.Helper()
	if resp := b.postForm(t, "/builds", b.form(t, nil)); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("start = %d", resp.StatusCode)
	}
	return b.latest(t)
}

func (b *buildHarness) latest(t *testing.T) store.Build {
	t.Helper()
	builds, err := b.store.BuildsByWorkspace(context.Background(), b.workspaceID, store.BuildFilter{Limit: 1})
	if err != nil || len(builds) == 0 {
		t.Fatalf("builds = %v, %v", builds, err)
	}
	return builds[0]
}

func (b *buildHarness) runnerPost(t *testing.T, path, token, body string) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, b.server.URL+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	// The answer to a finished build comes before the work that follows it.
	for deadline := time.Now().Add(5 * time.Second); b.handling.Load() > 0 && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	return resp.StatusCode
}

// TestBuildPrivateRepository runs the real runner against the control plane
// with a stand-in for nsgo: private source in, packages out.
func TestBuildPrivateRepository(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the nsgo stand-in is a shell script")
	}
	source := newSourceServer(t, map[string]string{"app/go.mod": "module example.com/demo\n", "app/nsgo.yaml": "name: Demo\n", "app/main.go": "package main // private source\n"})
	h := newSourceHarness(t, source, "starter")
	ctx := context.Background()

	for _, form := range []url.Values{
		{"kind": {"env"}, "name": {"NSGO_CERTIFICATE_PASSWORD"}, "value": {"hunter2-secret"}},
		{"kind": {"file"}, "name": {"app/assets/codesign.pfx"}, "value": {base64.StdEncoding.EncodeToString([]byte("PFX-BYTES"))}},
	} {
		if resp := h.postForm(t, "/builds/secrets", h.form(t, form)); resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("save secret = %d", resp.StatusCode)
		}
	}
	h.allowSigning(t, "main", "")
	secrets, _ := h.store.BuildSecrets(ctx, h.workspaceID, 101)
	for _, secret := range secrets {
		if bytes.Contains(secret.Ciphertext, []byte("hunter2")) || bytes.Contains(secret.Ciphertext, []byte("PFX")) {
			t.Fatal("a signing secret is stored in plain text")
		}
	}
	if _, page := h.get(t, "/signing"); strings.Contains(page, "hunter2") || !strings.Contains(page, "NSGO_CERTIFICATE_PASSWORD") {
		t.Fatal("the signing page must list secret names and never values")
	}

	if resp := h.postForm(t, "/builds", h.form(t, url.Values{"app_dir": {"app"}})); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("start = %d", resp.StatusCode)
	}
	launch := h.machines.last(t)

	nsgo := filepath.Join(t.TempDir(), "nsgo")
	script := `#!/bin/sh
set -eu
if [ "$1" = version ]; then echo "nsgo v0.8.0"; exit; fi
[ "$1 $2 $3 $4" = "build -target linux_x64 -output" ]
[ -f nsgo.yaml ]
[ "$(cat assets/codesign.pfx)" = PFX-BYTES ]
[ -z "${LABIC_LAUNCH_TOKEN:-}" ]
echo "password is $NSGO_CERTIFICATE_PASSWORD"
echo "started with ` + launch.LaunchToken + `"
mkdir -p "$5/releases/sub"
echo 1.0.0 > "$5/releases/.version"
printf package > "$5/releases/demo-1.0.0-linux-x64.deb"
printf extra > "$5/releases/sub/note.txt"
`
	if err := os.WriteFile(nsgo, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LABIC_LAUNCH_TOKEN", launch.LaunchToken)
	work := filepath.Join(t.TempDir(), "work")
	runner := &buildrunner.Runner{URL: h.server.URL, LaunchToken: launch.LaunchToken, WorkDir: work, Command: nsgo, Go: "go"}
	if err := runner.Run(ctx); err != nil {
		t.Fatal(err)
	}

	build := h.latest(t)
	resp, page := h.get(t, "/builds/"+strings.TrimPrefix(buildSubject(build.ID), "build:"))
	if resp.StatusCode != http.StatusOK || build.Status != store.BuildSucceeded {
		t.Fatalf("page = %d, build = %+v\n%s", resp.StatusCode, build, page)
	}
	if build.BilledMinutes != 1 || build.BilledCredits != 1 || !build.RunnerReleased {
		t.Fatalf("build = %+v", build)
	}
	if strings.Contains(page, "hunter2") || !strings.Contains(page, "password is [masked]") {
		t.Fatal("the log does not mask the secret")
	}
	if !strings.Contains(page, "started with [masked]") {
		t.Fatal("the log does not mask the launch token")
	}
	if !source.revoked {
		t.Fatal("the source token was not revoked")
	}
	if _, err := os.Stat(work); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the runner left its workspace: %v", err)
	}
	if len(h.machines.destroyed) != 1 || h.machines.destroyed[0] != launch.RunnerID {
		t.Fatalf("destroyed = %v", h.machines.destroyed)
	}
	if err := runner.Run(ctx); err == nil {
		t.Fatal("the launch token worked twice")
	}

	link := regexp.MustCompile(`/builds/\d+/packages/\d+`).FindString(page)
	resp, body := h.get(t, link)
	if resp.StatusCode != http.StatusOK || body != "package" || !strings.Contains(resp.Header.Get("Content-Disposition"), "demo-1.0.0-linux-x64.deb") {
		t.Fatalf("download = %d %q %v", resp.StatusCode, body, resp.Header)
	}
	if !strings.Contains(page, "sub_note.txt") {
		t.Fatal("a nested file is missing")
	}
	if anonymous, err := http.Get(h.server.URL + link); err != nil || anonymous.Request.URL.Path != "/login" {
		t.Fatalf("a signed-out download was not sent to sign in: %v %v", anonymous, err)
	}

	// No stored file may hold source code.
	stored := []string{}
	if err := filepath.WalkDir(h.cfg.Builds.ArtifactDir, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			stored = append(stored, path)
		}
		return err
	}); err != nil || len(stored) != 2 {
		t.Fatalf("stored files = %v, %v", stored, err)
	}
	// Retention removes the files and the rows.
	h.app.now = func() time.Time { return time.Now().AddDate(0, 0, 31) }
	if err := h.app.MaintainBuilds(ctx); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(h.cfg.Builds.ArtifactDir); len(entries) != 0 {
		t.Fatalf("expired files remain: %v", entries)
	}

	audit, _ := h.store.WorkspaceEvents(ctx, h.workspaceID, 0, 50)
	seen := map[string]bool{}
	for _, event := range audit {
		seen[event.Action] = true
		if strings.Contains(event.Subject, "hunter2") {
			t.Fatal("the audit trail holds a secret")
		}
	}
	for _, action := range []string{"build_secret_saved", "build_created", "build_claimed", "build_secret_used", "build_succeeded", "build_package_downloaded"} {
		if !seen[action] {
			t.Errorf("no %s audit event", action)
		}
	}
}

// linkStore is a package store with download addresses, such as a bucket.
type linkStore struct{ files map[string]string }

func (l *linkStore) Put(_ context.Context, key, path string, _ int64, _ string) error {
	body, err := os.ReadFile(path)
	l.files[key] = string(body)
	return err
}

func (l *linkStore) Open(context.Context, string) (io.ReadCloser, error) {
	return nil, errors.New("downloads must use the link")
}

func (l *linkStore) Delete(_ context.Context, key string) error {
	delete(l.files, key)
	return nil
}

func (l *linkStore) Link(key, name string, _ time.Time) string {
	return "https://bucket.test/" + key + "?name=" + name
}

func TestPackagesInABucket(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	bucket := &linkStore{files: map[string]string{}}
	h.app.UsePackageStore(bucket)
	build := h.start(t)
	if _, err := h.store.ClaimBuild(context.Background(), hashToken(h.machines.last(t).LaunchToken), hashToken("session"), time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := h.sendPackage(t, "app.deb", "package"); got != http.StatusNoContent || len(bucket.files) != 1 {
		t.Fatalf("upload = %d, stored %v", got, bucket.files)
	}
	if entries, _ := os.ReadDir(h.cfg.Builds.ArtifactDir); len(entries) != 0 {
		t.Fatalf("uploads remain on disk: %v", entries)
	}
	page := "/builds/" + strings.TrimPrefix(buildSubject(build.ID), "build:")
	_, body := h.get(t, page)
	link := regexp.MustCompile(`/builds/\d+/packages/\d+`).FindString(body)
	resp, _ := h.get(t, link)
	if resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), "https://bucket.test/") {
		t.Fatalf("download = %d %v", resp.StatusCode, resp.Header)
	}
	if resp, _ := h.asUser(t, "mallory", 3).get(t, link); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("mallory's download = %d", resp.StatusCode)
	}
	h.app.now = func() time.Time { return time.Now().AddDate(0, 0, 31) }
	if err := h.app.MaintainBuilds(context.Background()); err != nil || len(bucket.files) != 0 {
		t.Fatalf("expired packages remain: %v, %v", bucket.files, err)
	}
}

func TestFailedBuildIsReported(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the nsgo stand-in is a shell script")
	}
	source := newSourceServer(t, map[string]string{"go.mod": "module example.com/one\n", "main.go": "package main\n"})
	h := newSourceHarness(t, source, "team")
	h.start(t)
	launch := h.machines.last(t)
	nsgo := filepath.Join(t.TempDir(), "nsgo")
	if err := os.WriteFile(nsgo, []byte("#!/bin/sh\n[ $1 != version ] || exit 0\necho 'main.go:1: broken'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	runner := &buildrunner.Runner{URL: h.server.URL, LaunchToken: launch.LaunchToken, WorkDir: filepath.Join(t.TempDir(), "w"), Command: nsgo, Go: "go"}
	if err := runner.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	build := h.latest(t)
	if build.Status != store.BuildFailed || !strings.Contains(build.Reason, "nsgo build failed") || build.BilledCredits != 1 {
		t.Fatalf("build = %+v", build)
	}
	lines, _ := h.store.BuildLogsAfter(context.Background(), build.ID, 0, 100)
	if joined := strings.Join(func() (out []string) {
		for _, line := range lines {
			out = append(out, line.Text)
		}
		return
	}(), "\n"); !strings.Contains(joined, "main.go:1: broken") {
		t.Fatalf("log = %s", joined)
	}
}

func TestPlanLimitsRefuseBuilds(t *testing.T) {
	h := newBuildHarness(t, "", "")
	if resp := h.postForm(t, "/builds", h.form(t, nil)); resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("free plan built a private repository: %d", resp.StatusCode)
	}
	if resp := h.postForm(t, "/builds/secrets", h.form(t, url.Values{"kind": {"env"}, "name": {"NSGO_KEY_PASSWORD"}, "value": {"x"}})); resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("free plan saved a signing secret: %d", resp.StatusCode)
	}

	// The mirror still says private, and GitHub now says public.
	h.github.repos["alice-token"][10][0].Private = false
	h.app.now = func() time.Time { return h.clock }
	for i := range 7 {
		build := h.start(t)
		if build.MaxMinutes > 15 {
			t.Fatalf("max minutes = %d", build.MaxMinutes)
		}
		if _, err := h.store.ClaimBuild(context.Background(), hashToken(h.machines.last(t).LaunchToken), "session", h.clock); err != nil {
			t.Fatalf("claim %d: %v", i, err)
		}
		h.clock = h.clock.Add(15 * time.Minute)
		h.app.endBuild(context.Background(), build.ID, store.BuildSucceeded, "")
	}
	// Seven builds of fifteen minutes would be 105, so the last was cut to 10.
	usage, _ := h.store.BuildUsage(context.Background(), h.workspaceID, buildPeriodStart(h.clock))
	if usage.Credits != 100 {
		t.Fatalf("usage = %+v", usage)
	}
	if resp := h.postForm(t, "/builds", h.form(t, nil)); resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("build over the credit limit = %d", resp.StatusCode)
	}
	h.clock = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	h.start(t)
}

func TestConcurrencyQueuesBuilds(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	first := h.start(t)
	h.start(t)
	third := h.start(t)
	if len(h.machines.launched) != 2 || third.Status != store.BuildQueued {
		t.Fatalf("launched = %d, third = %s", len(h.machines.launched), third.Status)
	}
	if resp := h.postForm(t, "/builds/"+strings.TrimPrefix(buildSubject(first.ID), "build:")+"/cancel", h.form(t, nil)); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("cancel = %d", resp.StatusCode)
	}
	if len(h.machines.launched) != 3 || h.latest(t).Status != store.BuildLaunching {
		t.Fatal("cancelling did not start the queued build")
	}
	if len(h.machines.destroyed) != 1 {
		t.Fatalf("destroyed = %v", h.machines.destroyed)
	}
}

func TestBuildAccessAndInput(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	for name, tc := range map[string]struct {
		form url.Values
		want int
	}{
		"no csrf":       {url.Values{"csrf": {"wrong"}}, http.StatusForbidden},
		"other repo":    {url.Values{"repository": {"999"}}, http.StatusNotFound},
		"apple target":  {url.Values{"target": {"macos_arm64"}}, http.StatusBadRequest},
		"flag as ref":   {url.Values{"ref": {"--upload-pack"}}, http.StatusBadRequest},
		"parent dir":    {url.Values{"app_dir": {"../x"}}, http.StatusBadRequest},
		"nested parent": {url.Values{"app_dir": {"a/../../x"}}, http.StatusBadRequest},
		"missing ref":   {url.Values{"ref": {"missing"}}, http.StatusBadRequest},
	} {
		if resp := h.postForm(t, "/builds", h.form(t, tc.form)); resp.StatusCode != tc.want {
			t.Errorf("%s = %d, want %d", name, resp.StatusCode, tc.want)
		}
	}
	for name, form := range map[string]url.Values{
		"other variable": {"kind": {"env"}, "name": {"LD_PRELOAD"}, "value": {"x"}},
		"parent file":    {"kind": {"file"}, "name": {"../../etc/passwd"}, "value": {"eA=="}},
		"absolute file":  {"kind": {"file"}, "name": {"/etc/passwd"}, "value": {"eA=="}},
		"not base64":     {"kind": {"file"}, "name": {"a.pfx"}, "value": {"%%%"}},
		"no target":      {"kind": {"env"}, "name": {"NSGO_X"}, "value": {"x"}, "systems": nil},
		"unknown target": {"kind": {"env"}, "name": {"NSGO_X"}, "value": {"x"}, "systems": {"amiga"}},
	} {
		if resp := h.postForm(t, "/builds/secrets", h.form(t, form)); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s = %d", name, resp.StatusCode)
		}
	}
	// Access lost on GitHub refuses the build although the mirror is unchanged.
	h.github.repos["alice-token"][10] = nil
	if resp := h.postForm(t, "/builds", h.form(t, nil)); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("build without access = %d", resp.StatusCode)
	}
	if len(h.machines.launched) != 0 {
		t.Fatalf("launched = %v", h.machines.launched)
	}
	for path, body := range map[string]string{
		buildrunner.ClaimPath: claimBody("a"), buildrunner.StartPath: claimBody("a"), buildrunner.LogsPath: "{}", buildrunner.UploadPath: "{}", buildrunner.CommitPath: "{}", buildrunner.FinishPath: "{}",
	} {
		if got := h.runnerPost(t, path, "guess", body); got != http.StatusUnauthorized {
			t.Errorf("%s = %d", path, got)
		}
	}
}

func TestMaintenanceEndsOverdueBuilds(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		claim   bool
		silent  bool
		after   time.Duration
		status  store.BuildStatus
		credits int64
	}{
		{"lost machine", true, true, 4 * time.Minute, store.BuildFailed, 1},
		{"over the limit", true, false, 33 * time.Minute, store.BuildFailed, 30},
		{"in time", true, false, 20 * time.Minute, store.BuildRunning, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newBuildHarness(t, "", "starter")
			h.app.now, h.app.started = func() time.Time { return h.clock }, h.clock
			h.start(t)
			if tc.claim {
				if _, err := h.store.ClaimBuild(ctx, hashToken(h.machines.last(t).LaunchToken), "session", h.clock); err != nil {
					t.Fatal(err)
				}
			}
			h.clock = h.clock.Add(tc.after)
			if !tc.silent {
				if _, err := h.store.TouchBuild(ctx, "session", h.clock); err != nil {
					t.Fatal(err)
				}
			}
			// A machine that cannot be destroyed is tried again.
			h.machines.destroyErr = errors.New("cloud is down")
			if err := h.app.MaintainBuilds(ctx); err != nil {
				t.Fatal(err)
			}
			build := h.latest(t)
			if build.Status != tc.status || build.BilledCredits != tc.credits {
				t.Fatalf("build = %+v", build)
			}
			if !build.Status.Terminal() {
				return
			}
			if build.RunnerReleased {
				t.Fatal("released although destroying failed")
			}
			h.machines.destroyErr = nil
			if err := h.app.MaintainBuilds(ctx); err != nil {
				t.Fatal(err)
			}
			if !h.latest(t).RunnerReleased {
				t.Fatal("cleanup was not retried")
			}
		})
	}
}

// Runners cannot report while the control plane is down, and are not lost then.
func TestRestartDoesNotLoseBuilds(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	seen := now.Add(-10 * time.Minute)
	build := store.Build{Status: store.BuildRunning, ClaimedAt: &seen, LastSeenAt: &seen, MaxMinutes: 30}
	if _, _, overdue := overdueBuild(build, store.BuildPause{}, now.Add(-time.Minute), now); overdue {
		t.Fatal("a build was lost right after the start")
	}
	if status, _, overdue := overdueBuild(build, store.BuildPause{}, now.Add(-time.Hour), now); !overdue || status != store.BuildFailed {
		t.Fatalf("a silent build = %s", status)
	}
	// A build that ended in the meantime still has to say so.
	build.LastSeenAt, build.MaxMinutes = &now, 5
	if _, _, overdue := overdueBuild(build, store.BuildPause{}, now.Add(-4*time.Minute), now); overdue {
		t.Fatal("a build reached its limit right after the start")
	}
	if status, _, overdue := overdueBuild(build, store.BuildPause{}, now.Add(-6*time.Minute), now); !overdue || status != store.BuildFailed {
		t.Fatalf("a build over its limit = %s", status)
	}
}

// brokenStore is a package store that is down.
type brokenStore struct{ linkStore }

func (*brokenStore) Put(context.Context, string, string, int64, string) error {
	return errors.New("the bucket is down")
}

func TestUnstoredPackageIsNotCharged(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	h.app.UsePackageStore(&brokenStore{})
	h.start(t)
	if _, err := h.store.ClaimBuild(context.Background(), hashToken(h.machines.last(t).LaunchToken), hashToken("session"), time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := h.sendPackage(t, "app.deb", "package"); got != http.StatusInternalServerError {
		t.Fatalf("upload = %d", got)
	}
	if got := h.runnerPost(t, buildrunner.FinishPath, "session", `{"reason":"upload app.deb"}`); got != http.StatusNoContent {
		t.Fatalf("finish = %d", got)
	}
	if build := h.latest(t); build.Status != store.BuildError || build.BilledCredits != 0 {
		t.Fatalf("build = %+v", build)
	}
}

func TestBuildsAreOffByDefault(t *testing.T) {
	h := repoHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	if resp, _ := h.get(t, "/builds"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("/builds = %d", resp.StatusCode)
	}
	if _, body := h.get(t, "/dashboard"); strings.Contains(body, `href="/builds"`) {
		t.Fatal("the sidebar links to disabled builds")
	}
}
