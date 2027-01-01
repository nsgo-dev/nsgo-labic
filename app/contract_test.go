//go:build !android && !ios

package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"io/fs"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/mobile"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/buildrunner"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/gcp"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/githubstub"
	"github.com/nsgo-dev/nsgo-labic/internal/launcher"
	"github.com/nsgo-dev/nsgo-labic/internal/push"
	"github.com/nsgo-dev/nsgo-labic/internal/secretbox"
	"github.com/nsgo-dev/nsgo-labic/internal/server"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// machineTime is how long a test waits for what a build machine does, which sends its log every two seconds.
const machineTime = time.Minute

// control is the real server with real build runners, GitHub's stand-in and a browser in which Alice is signed in.
type control struct {
	t        *testing.T
	url      string
	browser  *http.Client
	packages string
	machines machines
	server   *server.Server
}

// machines runs the runner of each build in this process. Its nsgo is a script that does what the test says.
type machines struct {
	client *http.Client
	dir    string
	fail   func(error)
	mu     sync.Mutex
	all    []*machine
	work   sync.WaitGroup
}

type machine struct {
	name  string
	dir   string
	steps int
	stop  context.CancelFunc
	ended chan struct{}
}

// nsgoScript runs the files 0, 1 and so on of a directory, each as soon as it is there.
const nsgoScript = `#!/bin/sh
set -e
[ "$1" != version ] || exit 0
mkdir -p "$5/releases"
cd "$5/releases"
echo "compile the app"
step=0
while :; do
  until [ -e "%[1]s/$step" ]; do sleep 0.1; done
  . "%[1]s/$step"
  step=$((step + 1))
done
`

func (m *machines) Places() []launcher.Place { return []launcher.Place{{}} }

func (m *machines) List(context.Context) ([]launcher.Machine, error) { return nil, nil }

func (m *machines) Launch(_ context.Context, r launcher.Request) error {
	dir := filepath.Join(m.dir, r.RunnerID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	nsgo := filepath.Join(dir, "nsgo")
	if err := os.WriteFile(nsgo, fmt.Appendf(nil, nsgoScript, dir), 0o700); err != nil {
		return err
	}
	ctx, stop := context.WithCancel(context.Background())
	launched := &machine{name: r.RunnerID, dir: dir, stop: stop, ended: make(chan struct{})}
	m.mu.Lock()
	m.all = append(m.all, launched)
	m.mu.Unlock()
	runner := &buildrunner.Runner{URL: r.URL, LaunchToken: r.LaunchToken, WorkDir: filepath.Join(dir, "work"), Command: nsgo, Go: "go", HTTP: m.client}
	m.work.Go(func() {
		defer close(launched.ended)
		if err := runner.Run(ctx); err != nil && ctx.Err() == nil {
			m.fail(err)
		}
	})
	return nil
}

func (m *machines) Destroy(_ context.Context, name, _ string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, launched := range m.all {
		if launched.name == name {
			launched.stop()
		}
	}
	return true, nil
}

func (m *machines) close() {
	m.mu.Lock()
	for _, launched := range m.all {
		launched.stop()
	}
	m.mu.Unlock()
	m.work.Wait()
}

func newControl(t *testing.T) *control {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the nsgo of the build machine is a shell script")
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	front := httptest.NewUnstartedServer(nil)
	c := &control{t: t, url: "https://" + front.Listener.Addr().String(), packages: t.TempDir()}
	source := githubstub.Source{Files: map[string]string{"go.mod": "module example.com/notes\n", "nsgo.yaml": "name: Notes\n"}}
	stub, err := githubstub.New(c.url, []githubstub.Repository{{ID: 101, Name: "notes", Source: source}})
	must(err)
	t.Cleanup(func() { stub.Close() })
	github := httptest.NewServer(stub)
	t.Cleanup(github.Close)

	settings := map[string]string{
		"LABIC_SECRET_KEY": strings.Repeat("k", 32), "LABIC_BASE_URL": c.url, "LABIC_GITHUB_API_BASE_URL": github.URL, "LABIC_GITHUB_OAUTH_BASE_URL": github.URL + githubstub.OAuthPath,
		"LABIC_BUILDS_ENABLED": "true", "LABIC_BUILD_SECRETS_KEY": strings.Repeat("s", 32), "LABIC_BUILD_ARTIFACT_DIR": c.packages, "LABIC_BUILD_LAUNCHER": "hosts",
	}
	cfg, err := config.Load(func(name string) string { return settings[name] })
	must(err)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	must(err)
	box, err := secretbox.New(cfg.SecretKey)
	must(err)
	secrets, err := secretbox.New(cfg.Builds.SecretsKey)
	must(err)
	app, err := server.New(cfg, store.NewMemory(), githubclient.New(1, "client", "secret", "app", cfg.GitHub.APIBaseURL, cfg.GitHub.OAuthBaseURL, key, nil), gcp.New("", "", nil), box)
	must(err)
	app.UseBuilds(&c.machines, secretbox.NewVault(secrets, nil))
	c.server = app
	front.Config.Handler = app.Handler()
	front.StartTLS()
	t.Cleanup(front.Close)
	c.machines.client, c.machines.dir, c.machines.fail = front.Client(), t.TempDir(), func(err error) { t.Error("build machine: ", err) }
	t.Cleanup(c.machines.close)

	jar, err := cookiejar.New(nil)
	must(err)
	c.browser = &http.Client{Transport: front.Client().Transport, Jar: jar, CheckRedirect: func(r *http.Request, _ []*http.Request) error {
		if r.URL.Scheme == appID {
			return http.ErrUseLastResponse
		}
		return nil
	}}
	for _, path := range []string{"/auth/start", "/install"} {
		c.open(path)
	}
	return c
}

// open reads a page of the server in Alice's browser.
func (c *control) open(path string) string {
	c.t.Helper()
	resp, err := c.browser.Get(c.url + path)
	return c.page(resp, err)
}

func (c *control) page(resp *http.Response, err error) string {
	c.t.Helper()
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		c.t.Fatalf("%s answers %d, %v", resp.Request.URL.Path, resp.StatusCode, err)
	}
	return string(body)
}

var (
	hiddenField = regexp.MustCompile(`<input type="hidden" name="([a-z]+)" value="([^"]*)">`)
	addressLine = regexp.MustCompile(`<dt>Address to paste</dt><dd class="copied"><code>([^<]+)</code>`)
	codeLine    = regexp.MustCompile(`<p class="pair-code">([^<]+)</p>`)
	endSignIn   = regexp.MustCompile(`action="(/devices/\d+/revoke)"`)
)

// form returns the hidden fields of a page.
func form(page string) url.Values {
	fields := url.Values{}
	for _, field := range hiddenField.FindAllStringSubmatch(page, -1) {
		fields.Set(field[1], html.UnescapeString(field[2]))
	}
	return fields
}

// find returns what an expression captures on a page.
func (c *control) find(what *regexp.Regexp, page string) string {
	c.t.Helper()
	match := what.FindStringSubmatch(page)
	if match == nil {
		c.t.Fatalf("the page has no %s", what)
	}
	return html.UnescapeString(match[1])
}

// submit sends a form of the Devices page and returns the page that follows.
func (c *control) submit(path string) string {
	c.t.Helper()
	resp, err := c.browser.PostForm(c.url+path, form(c.open("/devices")))
	return c.page(resp, err)
}

// machine returns the build machine that was launched as number n, counted from 0.
func (c *control) machine(h *harness, n int) *machine {
	c.t.Helper()
	var launched *machine
	h.until(fmt.Sprintf("machine %d is launched", n), func() bool {
		c.machines.mu.Lock()
		defer c.machines.mu.Unlock()
		if len(c.machines.all) > n {
			launched = c.machines.all[n]
		}
		return launched != nil
	})
	return launched
}

// do gives the build the next part of its script.
func (m *machine) do(t *testing.T, script string) {
	t.Helper()
	next := filepath.Join(m.dir, "next")
	if err := os.WriteFile(next, []byte(script+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The script must not see half a file.
	if err := os.Rename(next, filepath.Join(m.dir, fmt.Sprint(m.steps))); err != nil {
		t.Fatal(err)
	}
	m.steps++
}

// replacePackage changes the content of the only stored package that has it.
func (c *control) replacePackage(from, to string) {
	c.t.Helper()
	replaced := 0
	err := filepath.WalkDir(c.packages, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil || string(data) != from {
			return err
		}
		replaced++
		return os.WriteFile(path, []byte(to), 0o600)
	})
	if err != nil || replaced != 1 {
		c.t.Fatalf("replaced %d packages: %v", replaced, err)
	}
}

// start opens the app, signed out, with the real server on its network.
func (c *control) start(s setup) *harness {
	c.t.Helper()
	s.signedOut, s.next, s.now = true, c.browser.Transport, time.Now()
	return start(c.t, s)
}

// becomes lets time pass in the app until the build on the screen has a state.
func (h *harness) becomes(status string) {
	h.t.Helper()
	const shown = "id:build-page >> id:status"
	for end := time.Now().Add(machineTime); time.Now().Before(end); time.Sleep(500 * time.Millisecond) {
		h.Advance(detailEvery)
		if h.Exists(shown) && textsOf(h.Find(shown))[0] == status {
			return
		}
	}
	h.t.Fatalf("the build is %q, not %q", textsOf(h.Find(shown)), status)
}

// TestAppWithTheServer uses the app with the real server, from the pairing code to the package on the phone.
func TestAppWithTheServer(t *testing.T) {
	c := newControl(t)
	h := c.start(setup{os: core.OSAndroid})
	h.InstallAllowed = true

	// The app does not know the server of the address, so it asks first.
	h.OnAlert = func(core.AlertConfig) int { return 1 }
	h.Press("id:pair")
	h.Type("id:pair-code", c.find(addressLine, c.submit("/devices/pair")))
	h.Press("id:pair-submit")
	h.wait("id:no-builds")

	h.newBuild()
	h.wait("id:start-repository >> text:acme/notes")
	h.Press("id:start-platform")
	h.Press("id:target-android_arm64")
	h.Clear("id:start-ref")
	h.Type("id:start-ref", "missing")
	h.Press("id:start-build")
	h.wait("id:start-problem >> text:branch or tag does not exist")
	h.Clear("id:start-ref")
	h.Type("id:start-ref", "main")
	h.Press("id:start-build")
	h.wait("id:build-page >> id:cancel")

	// The log follows the machine until the build is cancelled.
	first := c.machine(h, 0)
	h.Press("id:open-log")
	h.WaitFor(`text:"compile the app"`, machineTime)
	h.says("id:log-state", "Following")
	first.do(t, `printf '\033[32mlink notes\033[0m\n'`)
	h.WaitFor(`text:"link notes"`, machineTime)
	h.Back()
	h.becomes("Running")
	h.Press("id:cancel")
	h.says("id:status", "Cancelled")
	select {
	case <-first.ended:
	case <-time.After(machineTime):
		t.Fatal("the machine of the cancelled build still runs")
	}
	h.Press("id:open-log")
	h.wait(`text:"link notes"`)
	h.says("id:log-state", "Cancelled")
	h.Back()

	// The same commit again, this time up to its package. The server then has other bytes than it described.
	apk := strings.Repeat("package ", 4000)
	h.OnAlert = func(core.AlertConfig) int { return 0 }
	h.Press("id:again")
	h.wait("id:build-page >> id:cancel")
	c.machine(h, 1).do(t, `awk 'BEGIN { while (n++ < 4000) printf "package " }' >Notes.apk; exit 0`)
	h.becomes("Succeeded")
	h.wait("text:Notes.apk")
	c.replacePackage(apk, strings.ToUpper(apk))
	h.Press(`text:"Install"`)
	h.wait("id:install-failed >> text:does not match its checksum")
	if len(h.Installs) != 0 {
		t.Fatal("the installer got a package with a wrong checksum")
	}
	c.replacePackage(strings.ToUpper(apk), apk)
	h.Press("id:install-retry")
	h.wait("id:install-opened")
	if data, err := os.ReadFile(h.Installs[0].Path); err != nil || string(data) != apk {
		t.Errorf("the installer got %d other bytes: %v", len(data), err)
	}

	// The link that the app shares leads to the build.
	h.Press("id:share")
	h.until("the sheet shows", func() bool { return len(h.Shares) == 1 })
	if path, ok := strings.CutPrefix(h.Shares[0].Text, c.url); !ok || !strings.Contains(c.open(path), "Notes.apk") {
		t.Errorf("shared %s", h.Shares[0].Text)
	}

	h.Press("id:again")
	h.wait("id:build-page >> id:cancel")
	c.machine(h, 2).do(t, `echo "note.go:7: error: undefined: title"; exit 1`)
	h.becomes("Failed")
	h.wait("id:excerpt >> text:undefined: title")
	h.says("id:reason", "nsgo build failed")

	h.Back()
	h.wait("label:/^notes #[0-9]+, Android, .+, Failed, .+, alice$/")
	h.wait("label:/, Succeeded, /")
	h.wait("label:/, Cancelled, /")
	h.Press("id:filter-failed")
	h.gone("label:/, Succeeded, /")
	h.wait("label:/, Failed, /")

	h.openUsage()
	h.PullToRefresh("id:usage-page-scroll")
	h.says("id:used-builds", "3 / ")

	h.Back()
	h.Press("id:devices")
	h.wait("text:Test phone")
	h.Back()
	h.OnAlert = func(core.AlertConfig) int { return 1 }
	h.Press("id:sign-out")
	h.wait("id:welcome")
	h.until("the server ends the session", func() bool { return !strings.Contains(c.open("/devices"), "Test phone") })
}

// TestSignInWithTheServer signs in on the server's own pages, is signed out there and comes back with a typed code.
func TestSignInWithTheServer(t *testing.T) {
	c := newControl(t)
	h := c.start(setup{storage: map[string]string{"server": persisted(c.url)}})
	answer := "deny"
	h.AuthAnswer = func(s nsgotest.AuthSession) (string, error) {
		page, err := c.browser.Get(s.URL)
		fields := form(c.page(page, err))
		fields.Set("answer", answer)
		resp, err := c.browser.PostForm(c.url+cloudapi.AuthorizePath, fields)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		return resp.Header.Get("Location"), nil
	}
	h.Press("id:sign-in")
	h.wait("id:sign-in-problem >> text:declined")
	answer = "allow"
	h.Press("id:sign-in")
	h.wait("id:no-builds")

	c.submit(c.find(endSignIn, c.open("/devices")))
	h.PullToRefresh("id:builds-page-scroll")
	h.wait("id:sign-in-problem >> text:Your sign-in ended")
	h.Press("id:pair")
	h.Type("id:pair-code", strings.ToLower(strings.ReplaceAll(c.find(codeLine, c.submit("/devices/pair")), "-", " ")))
	h.Press("id:pair-submit")
	h.wait("id:no-builds")
	h.tab(settingsTab)
	h.wait("id:account >> text:alice")
}

// TestDeleteAccountWithTheServer deletes the account on the server, which then signs the browser out too.
func TestDeleteAccountWithTheServer(t *testing.T) {
	c := newControl(t)
	h := c.start(setup{storage: map[string]string{"server": persisted(c.url)}})
	h.Press("id:pair")
	h.Type("id:pair-code", c.find(codeLine, c.submit("/devices/pair")))
	h.Press("id:pair-submit")
	h.wait("id:no-builds")
	h.tab(settingsTab)
	h.Press("id:delete")
	const signOutForm = `action="/logout"`
	if !strings.Contains(c.open("/account"), signOutForm) {
		t.Fatal("the browser is not signed in")
	}
	h.Press("id:delete-account")
	h.Answer(1)
	h.accountGone()
	if strings.Contains(c.open("/account"), signOutForm) {
		t.Error("the browser is still signed in")
	}
}

// pushService takes what the server sends to phones.
type pushService struct{ sent chan pushed }

type pushed struct {
	device  push.Device
	message push.Message
}

func (*pushService) Platforms() []string { return []string{push.Android} }

func (p *pushService) Send(_ context.Context, d push.Device, m push.Message) error {
	p.sent <- pushed{d, m}
	return nil
}

// TestNotificationFromTheServer fails a build and opens it from what the phone then shows.
func TestNotificationFromTheServer(t *testing.T) {
	c := newControl(t)
	service := &pushService{sent: make(chan pushed, 10)}
	c.server.UsePush(service)
	ctx, stop := context.WithCancel(t.Context())
	var outbox sync.WaitGroup
	outbox.Go(func() { c.server.RunOutbox(ctx) })
	defer outbox.Wait()
	defer stop()

	var h *harness
	mobile.OnPush(func(r *mobile.PushRun) error { return hearPush(h.net)(r) })
	defer mobile.OnPush(nil)
	h = c.start(setup{os: core.OSAndroid, storage: map[string]string{"server": persisted(c.url)}, options: []nsgotest.Option{nsgotest.Push(mobile.PushDistributor{ID: mobile.PushDistributorGMS})}})
	h.Press("id:pair")
	h.Type("id:pair-code", c.find(codeLine, c.submit("/devices/pair")))
	h.Press("id:pair-submit")
	h.wait("id:no-builds")
	h.settings()
	h.Press("id:notify-ended")
	h.registered()
	if err := h.deliver(mobile.PushEvent{Kind: mobile.PushRegistered, Instance: pushInstance, Endpoint: webEndpoint}); err != nil {
		t.Fatal(err)
	}

	h.tab(0)
	h.newBuild()
	h.wait("id:start-repository >> text:acme/notes")
	h.Press("id:start-platform")
	h.Press("id:target-android_arm64")
	h.Press("id:start-build")
	h.wait("id:build-page >> id:cancel")
	c.machine(h, 0).do(t, "exit 1")
	h.becomes("Failed")
	h.Back()
	h.wait("id:builds-page")
	select {
	case got := <-service.sent:
		text, err := json.Marshal(got.message)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.deliver(mobile.PushEvent{Kind: mobile.PushMessage, Instance: pushInstance, Message: seal(t, got.device.Token, string(text))}); err != nil {
			t.Fatal(err)
		}
	case <-time.After(machineTime):
		t.Fatal("the server sends nothing")
	}
	if len(h.Notifications) != 1 || !regexp.MustCompile(`^Build \d+ failed$`).MatchString(h.Notifications[0].Title) || h.Notifications[0].Body != "acme/notes · Android ARM64 · main" {
		t.Fatalf("the phone shows %+v", h.Notifications)
	}
	h.PressNotification(h.Notifications[0].ID)
	h.says("id:build-page >> id:status", "Failed")
}
