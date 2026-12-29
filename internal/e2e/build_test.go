//go:build e2e

// Package e2e builds a real NSGo app through the whole system: PostgreSQL, the
// control plane, a disposable Docker container and the released nsgo. Only
// GitHub is a stand-in, which serves one private repository and enforces its
// tokens. scripts/ci-e2e.sh runs it. On a Mac, scripts/ci-e2e-macos.sh runs it
// through a build host instead, without isolation and without PostgreSQL.
package e2e

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/buildhost"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/gcp"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/launcher"
	"github.com/nsgo-dev/nsgo-labic/internal/secretbox"
	"github.com/nsgo-dev/nsgo-labic/internal/server"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	repoName = "acme/private-app"
	sha      = "0123456789abcdef0123456789abcdef01234567"
	secret   = "e2e-signing-password"
)

// github serves one private repository. A source token works until revoked.
type github struct {
	appDir string
	mu     sync.Mutex
	live   map[string]bool
	served int
	next   int
}

func (g *github) authorized(r *http.Request) (string, bool) {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	g.mu.Lock()
	defer g.mu.Unlock()
	return token, g.live[token]
}

func (g *github) handler(t *testing.T) http.Handler {
	reply := func(w http.ResponseWriter, status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(body)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]string{"access_token": "user-token"})
	})
	mux.HandleFunc("GET /user", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"id": 1, "login": "alice", "name": "Alice", "created_at": "2020-01-01T00:00:00Z"})
	})
	mux.HandleFunc("GET /user/installations", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"installations": []any{map[string]any{"id": 10, "account": map[string]string{"login": "acme"}}}})
	})
	mux.HandleFunc("GET /user/installations/10/repositories", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"repositories": []any{map[string]any{"id": 101, "full_name": repoName, "private": true}}})
	})
	mux.HandleFunc("POST /app/installations/10/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.next++
		token := fmt.Sprintf("source-token-%d", g.next)
		g.live[token] = true
		g.mu.Unlock()
		reply(w, 201, map[string]string{"token": token})
	})
	mux.HandleFunc("DELETE /installation/token", func(w http.ResponseWriter, r *http.Request) {
		token, ok := g.authorized(r)
		if !ok {
			w.WriteHeader(401)
			return
		}
		g.mu.Lock()
		delete(g.live, token)
		g.mu.Unlock()
		w.WriteHeader(204)
	})
	mux.HandleFunc("GET /repos/acme/private-app/commits/{ref}", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := g.authorized(r); !ok {
			w.WriteHeader(404)
			return
		}
		io.WriteString(w, sha)
	})
	mux.HandleFunc("GET /repos/acme/private-app/git/ref/heads/main", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := g.authorized(r); !ok {
			w.WriteHeader(404)
		}
	})
	mux.HandleFunc("GET /repos/acme/private-app/tarball/"+sha, func(w http.ResponseWriter, r *http.Request) {
		if _, ok := g.authorized(r); !ok {
			w.WriteHeader(404)
			return
		}
		g.mu.Lock()
		g.served++
		g.mu.Unlock()
		if err := writeTarball(w, g.appDir); err != nil {
			t.Errorf("serve the source: %v", err)
		}
	})
	return mux
}

func writeTarball(w io.Writer, dir string) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		name, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		header := &tar.Header{Name: "acme-private-app-0123456/" + filepath.ToSlash(name), Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(header); err != nil {
			return err
		}
		_, err = tw.Write(body)
		return err
	})
	if err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

type browser struct {
	t      *testing.T
	base   string
	client *http.Client
}

func (b *browser) do(method, path string, form url.Values) (*http.Response, string) {
	b.t.Helper()
	var body io.Reader
	if form != nil {
		base, _ := url.Parse(b.base)
		for _, cookie := range b.client.Jar.Cookies(base) {
			if cookie.Name == "labic_csrf" {
				form.Set("csrf", cookie.Value)
			}
		}
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, b.base+path, body)
	if err != nil {
		b.t.Fatal(err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := b.client.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		b.t.Fatal(err)
	}
	return resp, string(raw)
}

func (b *browser) state(path string) string {
	b.t.Helper()
	resp, _ := b.do("GET", path, nil)
	location, err := resp.Location()
	if err != nil {
		b.t.Fatalf("%s = %d: %v", path, resp.StatusCode, err)
	}
	return url.QueryEscape(location.Query().Get("state"))
}

func env(t *testing.T, name string) string {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		t.Fatalf("%s is required", name)
	}
	return value
}

// screenshots saves the product site for people who review a change. A browser
// problem does not fail the test.
func screenshots(t *testing.T, chrome, base, out string) {
	t.Helper()
	for name, path := range map[string]string{"home": "/", "pricing": "/pricing", "docs": "/docs/builds"} {
		for size, window := range map[string]string{"wide": "1280,2000", "narrow": "500,2600"} {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			output, err := exec.CommandContext(ctx, chrome, "--headless", "--hide-scrollbars", "--window-size="+window,
				"--screenshot="+filepath.Join(out, "site-"+name+"-"+size+".png"), base+path).CombinedOutput()
			cancel()
			if err != nil {
				t.Logf("screenshot of %s: %v %s", path, err, output)
			}
		}
	}
}

func TestPrivateRepositoryToDownload(t *testing.T) {
	ctx := context.Background()
	gh := &github{appDir: env(t, "E2E_APP_DIR"), live: map[string]bool{}}
	ghServer := httptest.NewServer(gh.handler(t))
	defer ghServer.Close()

	// E2E_RUNNER is the runner executable for a build host on this computer.
	runner := os.Getenv("E2E_RUNNER")
	var db store.Store = store.NewMemory()
	if runner == "" {
		pg, err := store.OpenPostgres(ctx, env(t, "LABIC_TEST_DATABASE_URL"))
		if err != nil {
			t.Fatal(err)
		}
		defer pg.Close()
		if err := pg.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		db = pg
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	// The listener comes first, because the runner needs the final address.
	front := httptest.NewUnstartedServer(nil)
	base := "http://" + front.Listener.Addr().String()
	settings := map[string]string{
		"LABIC_SECRET_KEY":           strings.Repeat("session-key-", 4),
		"LABIC_BASE_URL":             base,
		"LABIC_GITHUB_API_BASE_URL":  ghServer.URL,
		"LABIC_BUILDS_ENABLED":       "true",
		"LABIC_BUILD_SECRETS_KEY":    strings.Repeat("secrets-key-", 4),
		"LABIC_BUILD_ARTIFACT_DIR":   t.TempDir(),
		"LABIC_BUILD_LAUNCHER":       "hosts",
		"LABIC_BUILD_SITE":           "preview",
		"LABIC_BUILD_DEMO":           "true",
		"LABIC_BUILD_DOCKER_NETWORK": "host",
	}
	if runner == "" {
		settings["LABIC_BUILD_LAUNCHER"] = "docker"
		settings["LABIC_BUILD_DOCKER_IMAGE"] = env(t, "E2E_RUNNER_IMAGE")
	}
	cfg, err := config.Load(func(name string) string { return settings[name] })
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(cfg.SecretKey)
	if err != nil {
		t.Fatal(err)
	}
	buildBox, err := secretbox.New(cfg.Builds.SecretsKey)
	if err != nil {
		t.Fatal(err)
	}
	client := githubclient.New(1, "client", "secret", "labic", ghServer.URL, ghServer.URL+"/oauth", key, nil)
	app, err := server.New(cfg, db, client, gcp.New("", "", nil), box)
	if err != nil {
		t.Fatal(err)
	}
	var machines launcher.Launcher
	if runner == "" {
		machines = launcher.Docker{Image: cfg.Builds.DockerImage, Network: cfg.Builds.DockerNetwork}
	}
	app.UseBuilds(machines, buildBox)
	front.Config.Handler = app.Handler()
	// The same deadlines as production, so large transfers are covered.
	front.Config.ReadTimeout, front.Config.WriteTimeout = 15*time.Second, 30*time.Second
	front.Start()
	defer front.Close()
	var hostID int64
	if runner != "" {
		token, hash, err := server.NewBuildHostToken()
		if err != nil {
			t.Fatal(err)
		}
		host, err := db.CreateBuildHost(ctx, store.BuildHost{Name: "mac", OS: store.OSMacOS}, hash, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		hostID = host.ID
		hostCtx, stop := context.WithCancel(ctx)
		served := make(chan error, 1)
		go func() {
			served <- (&buildhost.Host{
				URL: base, Token: token, Version: "e2e", Slots: 2, Interval: time.Second,
				Driver: buildhost.Process{Runner: runner}, HTTP: &http.Client{},
			}).Serve(hostCtx)
		}()
		defer func() {
			stop()
			if err := <-served; err != nil {
				t.Errorf("build host: %v", err)
			}
		}()
	}

	if chrome := os.Getenv("E2E_CHROME"); chrome != "" {
		screenshots(t, chrome, base, env(t, "E2E_OUT_DIR"))
	}

	jar, _ := cookiejar.New(nil)
	b := &browser{t: t, base: base, client: &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	b.do("GET", "/auth/callback?code=c&state="+b.state("/auth/start"), nil)
	b.do("GET", "/setup?installation_id=10&state="+b.state("/install"), nil)
	if resp, body := b.do("GET", "/builds", nil); resp.StatusCode != 200 || !strings.Contains(body, repoName+" (private)") {
		t.Fatalf("the private repository is not connected: %d", resp.StatusCode)
	}

	start := func(target string) (*http.Response, string) {
		return b.do("POST", "/builds", url.Values{"repository": {"101"}, "ref": {"main"}, "target": {target}, "app_dir": {"."}})
	}
	targets := strings.Fields(env(t, "E2E_TARGETS"))
	if resp, _ := start(targets[0]); resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("the free plan started a private build: %d", resp.StatusCode)
	}
	user, err := db.UserByLogin(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := db.PersonalWorkspace(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetWorkspacePlan(ctx, workspace.ID, "starter"); err != nil {
		t.Fatal(err)
	}
	if resp, body := b.do("POST", "/builds/secrets", url.Values{"repository": {"101"}, "kind": {"env"}, "name": {"NSGO_E2E_PASSWORD"}, "value": {secret}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save secret = %d %s", resp.StatusCode, body)
	}

	// The Starter plan runs two builds at once; others wait for a slot.
	pages := map[string]string{}
	for _, target := range targets {
		resp, body := start(target)
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("start %s = %d %s", target, resp.StatusCode, body)
		}
		pages[target] = resp.Header.Get("Location")
	}

	deadline := time.Now().Add(20 * time.Minute)
	for {
		open, err := db.OpenBuilds(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(open) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("builds did not end: %+v", open)
		}
		if err := app.MaintainBuilds(ctx); err != nil {
			t.Fatal(err)
		}
		time.Sleep(3 * time.Second)
	}

	magic := map[string]struct{ suffix, prefix string }{
		"linux_x64":     {".deb", "!<arch>\n"},
		"windows_x64":   {"-setup.exe", "MZ"},
		"android_arm64": {".apk", "PK"},
		"ios":           {".ipa", "PK"},
		// A disk image has its signature at the end.
		"macos_arm64": {".dmg", ""},
	}
	out := env(t, "E2E_OUT_DIR")
	link := regexp.MustCompile(`href="(/builds/\d+/packages/\d+)">([^<]+)</a><br><span class="muted mono" title="([0-9a-f]{64})"`)
	for target, page := range pages {
		_, body := b.do("GET", page, nil)
		if err := os.WriteFile(filepath.Join(out, "build-"+target+".html"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(body, "state-succeeded") {
			t.Fatalf("%s did not succeed:\n%s", target, body)
		}
		if strings.Contains(body, secret) {
			t.Fatalf("%s: the page shows the secret", target)
		}
		found := false
		for _, match := range link.FindAllStringSubmatch(body, -1) {
			resp, raw := b.do("GET", match[1], nil)
			sum := sha256.Sum256([]byte(raw))
			if resp.StatusCode != 200 || hex.EncodeToString(sum[:]) != match[3] {
				t.Fatalf("download %s = %d, checksum differs", match[2], resp.StatusCode)
			}
			t.Logf("%s: %s, %d bytes", target, match[2], len(raw))
			if strings.HasSuffix(match[2], magic[target].suffix) {
				found = strings.HasPrefix(raw, magic[target].prefix)
				if err := os.WriteFile(filepath.Join(out, match[2]), []byte(raw), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
		if !found {
			t.Fatalf("%s has no valid %s package", target, magic[target].suffix)
		}
	}

	// Metering, disposal and token lifetime.
	usage, err := db.BuildUsage(ctx, workspace.ID, time.Now().AddDate(0, -1, 0))
	if err != nil {
		t.Fatal(err)
	}
	if usage.Builds != int64(len(targets)) || usage.Credits < int64(len(targets)) || usage.Reserved != 0 {
		t.Fatalf("usage = %+v", usage)
	}
	t.Logf("usage: %+v", usage)
	// The runner's answer and the disposal overlap briefly.
	disposed := false
	for range 20 {
		var names []byte
		builds, err := db.HostBuilds(ctx, hostID)
		left := len(builds)
		if runner == "" {
			if names, err = exec.Command("docker", "ps", "--all", "--filter", "name=labic-build-", "--format", "{{.Names}}").Output(); err != nil {
				t.Fatal(err)
			}
			var machines []store.BuildMachine
			machines, err = db.UnneededBuildMachines(ctx)
			left = len(machines)
		}
		if err != nil {
			t.Fatal(err)
		}
		if disposed = len(strings.TrimSpace(string(names))) == 0 && left == 0; disposed {
			break
		}
		time.Sleep(time.Second)
	}
	if !disposed {
		t.Fatal("a build machine still exists")
	}
	gh.mu.Lock()
	defer gh.mu.Unlock()
	if gh.served != len(targets) || len(gh.live) != 0 {
		t.Fatalf("source served %d times, live tokens %v", gh.served, gh.live)
	}
}
