//go:build e2e

// Package e2e builds a real NSGo app through the whole system: PostgreSQL, the
// control plane, a disposable Docker container and the released nsgo. Only
// GitHub is a stand-in, which serves private repositories and enforces their
// tokens. scripts/ci-e2e.sh runs it. On a Mac, scripts/ci-e2e-macos.sh runs it
// through a build host instead, without isolation and without PostgreSQL.
package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/blob"
	"github.com/nsgo-dev/nsgo-labic/internal/blob/blobtest"
	"github.com/nsgo-dev/nsgo-labic/internal/buildhost"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/gcp"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/githubstub"
	"github.com/nsgo-dev/nsgo-labic/internal/launcher"
	"github.com/nsgo-dev/nsgo-labic/internal/secretbox"
	"github.com/nsgo-dev/nsgo-labic/internal/server"
	"github.com/nsgo-dev/nsgo-labic/internal/signing"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	repoName = "acme/private-app"
	// olderRepoName requires an earlier NSGo and does not declare its tool.
	olderRepoName = "acme/older-app"
	// strangerRepoName has a private submodule that nobody allowed.
	strangerRepoName = "acme/stranger-app"
	secret           = "e2e-signing-password"
)

var repoIDs = map[string]string{repoName: "101", olderRepoName: "102", strangerRepoName: "103"}

// privateCode returns the repositories of an app that compiles only with a private module, a private submodule and a Go file in Git LFS. The submodule and the module come first, because the commit of the app names theirs.
func privateCode(t *testing.T, dir string) []githubstub.Repository {
	t.Helper()
	module := map[string]string{"go.mod": "module github.com/acme/private-lib\n\ngo 1.26\n", "lib.go": "package lib\n\nconst Name = \"library\"\n"}
	sums, err := githubstub.GoSum("github.com/acme/private-lib", "v1.0.0", module)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"go.mod": "\nrequire github.com/acme/private-lib v1.0.0\n", "go.sum": sums,
		// nsgo packages no module without a license that it knows, unless the app allows it.
		"nsgo.yaml": "\nlicenses:\n  allow: [github.com/acme/private-lib]\n",
	}
	for name, more := range files {
		own, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		files[name] = string(own) + more
	}
	goMod, _, _ := strings.Cut(files["go.mod"], "\n")
	// It has no attribute, so nothing keeps the file it seems to point to.
	files["docs/pointer.md"] = "version https://git-lfs.github.com/spec/v1\noid sha256:" + strings.Repeat("0", 64) + "\nsize 1\n"
	files["private.go"] = "package main\n\nimport (\n\t\"" + strings.TrimPrefix(goMod, "module ") + "/shared\"\n\n\t\"github.com/acme/private-lib\"\n)\n\nvar _ = lib.Name + shared.Name + fromLFS\n"
	return []githubstub.Repository{
		{ID: 104, Name: "private-lib", Private: true, Source: githubstub.Source{Files: module, Tags: []string{"v1.0.0"}}},
		{ID: 105, Name: "shared", Private: true, Source: githubstub.Source{Files: map[string]string{"shared.go": "package shared\n\nconst Name = \"submodule\"\n"}}},
		{ID: 101, Name: "private-app", Private: true, Source: githubstub.Source{
			Dir: dir, Files: files, LFS: map[string]string{"large.go": "package main\n\nconst fromLFS = \"large file\"\n"}, Submodules: map[string]string{"shared": "acme/shared"},
		}},
		{ID: 103, Name: "stranger-app", Private: true, Source: githubstub.Source{Dir: dir, Submodules: map[string]string{"shared": "acme/shared"}}},
	}
}

type browser struct {
	t      *testing.T
	base   string
	client *http.Client
}

func (b *browser) csrf() string {
	base, _ := url.Parse(b.base)
	for _, cookie := range b.client.Jar.Cookies(base) {
		if cookie.Name == "labic_csrf" {
			return cookie.Value
		}
	}
	return ""
}

func (b *browser) do(method, path string, form url.Values) (*http.Response, string) {
	b.t.Helper()
	if form == nil {
		return b.send(method, path, "", nil)
	}
	form.Set("csrf", b.csrf())
	return b.send(method, path, "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
}

// upload submits a form with a file, as the signing page does.
func (b *browser) upload(path string, form map[string]string, file []byte) (*http.Response, string) {
	b.t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	form["csrf"] = b.csrf()
	for name, value := range form {
		mw.WriteField(name, value)
	}
	part, err := mw.CreateFormFile("file", "credential.p12")
	if err != nil {
		b.t.Fatal(err)
	}
	part.Write(file)
	mw.Close()
	return b.send("POST", path, mw.FormDataContentType(), &body)
}

func (b *browser) send(method, path, contentType string, body io.Reader) (*http.Response, string) {
	b.t.Helper()
	req, err := http.NewRequest(method, b.base+path, body)
	if err != nil {
		b.t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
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

// follow opens the address of the bucket that a download leads to.
func (b *browser) follow(resp *http.Response) (*http.Response, string) {
	b.t.Helper()
	address, err := resp.Location()
	if err != nil {
		b.t.Fatalf("download = %d: %v", resp.StatusCode, err)
	}
	if resp, err = http.Get(address.String()); err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		b.t.Fatal(err)
	}
	return resp, string(raw)
}

// throughGitHub follows a page to GitHub and back.
func (b *browser) throughGitHub(path string) {
	b.t.Helper()
	resp, _ := b.do("GET", path, nil)
	for range 2 {
		location, err := resp.Location()
		if err != nil {
			b.t.Fatalf("%s leads nowhere: %d: %v", path, resp.StatusCode, err)
		}
		if resp, err = b.client.Get(location.String()); err != nil {
			b.t.Fatal(err)
		}
		resp.Body.Close()
	}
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
			output, err := exec.CommandContext(ctx, chrome, "--headless", "--password-store=basic", "--hide-scrollbars", "--window-size="+window,
				"--screenshot="+filepath.Join(out, "site-"+name+"-"+size+".png"), base+path).CombinedOutput()
			cancel()
			if err != nil {
				t.Logf("screenshot of %s: %v %s", path, err, output)
			}
		}
	}
}

// build is one build of the test. A target of E2E_TARGETS may end in /store, for
// an app store package.
type build struct{ repository, target, channel string }

func (b build) name() string {
	name := b.target
	if b.repository != repoName {
		name = strings.TrimPrefix(b.repository, "acme/") + "-" + name
	}
	if b.channel != "" {
		name += "-" + b.channel
	}
	return name
}

func TestPrivateRepositoryToDownload(t *testing.T) {
	ctx := context.Background()
	repositories := privateCode(t, env(t, "E2E_APP_DIR"))
	builds := []build{}
	for _, target := range strings.Fields(env(t, "E2E_TARGETS")) {
		target, channel, _ := strings.Cut(target, "/")
		builds = append(builds, build{repoName, target, channel})
	}
	versions := map[string]string{repoName: env(t, "E2E_NSGO_VERSION")}
	if older := os.Getenv("E2E_OLDER_APP_DIR"); older != "" {
		repositories = append(repositories, githubstub.Repository{ID: 102, Name: "older-app", Private: true, Source: githubstub.Source{Dir: older}})
		versions[olderRepoName] = env(t, "E2E_OLDER_NSGO_VERSION")
		builds = append(builds, build{olderRepoName, builds[0].target, ""})
	}
	// The listener comes first, because GitHub and the runner need the final address.
	control := httptest.NewUnstartedServer(nil)
	base := "http://" + control.Listener.Addr().String()
	gh, err := githubstub.New(base, repositories)
	if err != nil {
		t.Fatal(err)
	}
	defer gh.Close()
	ghServer := httptest.NewServer(gh)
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
	settings := map[string]string{
		"LABIC_SECRET_KEY":            strings.Repeat("session-key-", 4),
		"LABIC_BASE_URL":              base,
		"LABIC_GITHUB_API_BASE_URL":   ghServer.URL,
		"LABIC_GITHUB_OAUTH_BASE_URL": ghServer.URL + githubstub.OAuthPath,
		"LABIC_BUILDS_ENABLED":        "true",
		"LABIC_BUILD_SECRETS_KEY":     strings.Repeat("secrets-key-", 4),
		"LABIC_BUILD_ARTIFACT_DIR":    t.TempDir(),
		"LABIC_BUILD_LAUNCHER":        "hosts",
		"LABIC_BUILD_SITE":            "preview",
		"LABIC_BUILD_DEMO":            "true",
		"LABIC_BUILD_APPLE":           "on",
		"LABIC_BUILD_DOCKER_NETWORK":  "host",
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
	client := githubclient.New(1, "client", "secret", "labic", ghServer.URL, ghServer.URL+githubstub.OAuthPath, key, nil)
	// Containers send their packages to a bucket. A build host keeps them in a directory of the control plane.
	var machines launcher.Launcher
	var packages *blob.S3
	if runner == "" {
		machines = launcher.Docker{Image: cfg.Builds.DockerImage, Network: cfg.Builds.DockerNetwork}
		bucket := httptest.NewServer(blobtest.New(t.TempDir()))
		defer bucket.Close()
		if packages, err = blob.NewS3(bucket.URL+"/packages", blobtest.Region, blobtest.KeyID, blobtest.SecretKey, bucket.Client()); err != nil {
			t.Fatal(err)
		}
	}
	front, err := newFront(func() (*server.Server, error) {
		app, err := server.New(cfg, db, client, gcp.New("", "", nil), box)
		if err != nil {
			return nil, err
		}
		app.UseBuilds(machines, secretbox.NewVault(buildBox, nil))
		if packages != nil {
			app.UsePackageStore(packages)
		}
		return app, nil
	}, packages != nil)
	if err != nil {
		t.Fatal(err)
	}
	control.Config.Handler = front
	// The same deadlines as production, so large transfers are covered.
	control.Config.ReadTimeout, control.Config.WriteTimeout = 15*time.Second, 30*time.Second
	control.Start()
	defer control.Close()
	var hostID int64
	if runner != "" {
		token, hash, err := server.NewBuildHostToken()
		if err != nil {
			t.Fatal(err)
		}
		system := store.OSLinux
		if runtime.GOOS == "darwin" {
			system = store.OSMacOS
		}
		host, err := db.CreateBuildHost(ctx, store.BuildHost{Name: "host", OS: system}, hash, time.Now())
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
	b.throughGitHub("/auth/start")
	b.throughGitHub("/install")
	if resp, body := b.do("GET", "/builds/new", nil); resp.StatusCode != 200 || !strings.Contains(body, repoName+" (private)") {
		t.Fatalf("the private repository is not connected: %d", resp.StatusCode)
	}

	start := func(build build) (*http.Response, string) {
		return b.do("POST", "/builds", url.Values{"repository": {repoIDs[build.repository]}, "ref": {"main"}, "target": {build.target}, "channel": {build.channel}, "app_dir": {"."}})
	}
	if resp, _ := start(builds[0]); resp.StatusCode != http.StatusPaymentRequired {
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
	if resp, body := b.do("POST", "/builds/secrets", url.Values{"repository": {"101"}, "kind": {"env"}, "name": {"NSGO_E2E_PASSWORD"}, "value": {secret}, "systems": {"linux", "windows", "android", "macos", "ios"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save secret = %d %s", resp.StatusCode, body)
	}
	// signers maps the system of a target to the certificate that must sign it.
	signers := map[string]string{}
	for system, kind := range map[string]string{"android": signing.AndroidKeystore, "windows": signing.WindowsCertificate} {
		file, print := signingFile(t, "NSGo Cloud e2e "+system)
		signers[system] = print
		if resp, body := b.upload("/builds/credentials", map[string]string{"repository": "101", "kind": kind, "password": filePassword}, file); resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("upload the %s credential = %d %s", system, resp.StatusCode, body)
		}
	}
	if resp, body := b.do("POST", "/builds/signing-refs", url.Values{"repository": {"101"}, "branches": {"main"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("allow signing = %d %s", resp.StatusCode, body)
	}

	for _, id := range []string{"104", "105"} {
		if resp, body := b.do("POST", "/workspace/source-repositories", url.Values{"repository": {repoIDs[repoName]}, "source": {id}}); resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("allow a repository = %d %s", resp.StatusCode, body)
		}
	}

	// The Starter plan runs two builds at once; others wait for a slot.
	pages := map[build]string{}
	stranger := build{strangerRepoName, builds[0].target, ""}
	for _, build := range append(slices.Clone(builds), stranger) {
		resp, body := start(build)
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("start %s = %d %s", build.name(), resp.StatusCode, body)
		}
		pages[build] = resp.Header.Get("Location")
	}

	close(front.ready)

	deadline := time.Now().Add(30 * time.Minute)
	for {
		open, err := db.OpenBuilds(ctx)
		if err != nil {
			t.Fatal(err)
		}
		app := front.running(t)
		if len(open) == 0 && app != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("builds did not end: %+v", open)
		}
		if app != nil {
			if err := app.MaintainBuilds(ctx); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(3 * time.Second)
	}

	magic := map[string]struct{ suffix, prefix string }{
		"linux_x64":           {".deb", "!<arch>\n"},
		"linux_arm64":         {".deb", "!<arch>\n"},
		"windows_x64":         {"-setup.exe", "MZ"},
		"android_arm64":       {".apk", "PK"},
		"android_arm64-store": {".aab", "PK"},
		"ios":                 {".ipa", "PK"},
		// A disk image has its signature at the end.
		"macos_arm64": {".dmg", ""},
		"macos_x64":   {".dmg", ""},
	}
	out := env(t, "E2E_OUT_DIR")
	link := regexp.MustCompile(`href="(/builds/\d+/packages/\d+)" aria-label="Download ([^"]+)" title="SHA-256 ([0-9a-f]{64})"`)
	_, body := b.do("GET", pages[stranger], nil)
	if !strings.Contains(body, `id="build-state"><span class="st st-failed"`) || !strings.Contains(body, "acme/shared does not exist, or is private and not open to builds of this repository") {
		t.Fatalf("a build read a repository that nobody allowed:\n%s", body)
	}
	delete(pages, stranger)
	for build, page := range pages {
		target := build.name()
		want := magic[strings.TrimPrefix(target, "older-app-")]
		_, body := b.do("GET", page, nil)
		if err := os.WriteFile(filepath.Join(out, "build-"+target+".html"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(body, `id="build-state"><span class="st st-succeeded"`) {
			t.Fatalf("%s did not succeed:\n%s", target, body)
		}
		if strings.Contains(body, secret) {
			t.Fatalf("%s: the page shows the secret", target)
		}
		if strings.Contains(body, filePassword) {
			t.Fatalf("%s: the page shows the password of a certificate", target)
		}
		if version := versions[build.repository]; !strings.Contains(body, ">nsgo "+version+"<") {
			t.Fatalf("%s: the log does not say that NSGo %s built it:\n%s", target, version, body)
		}
		found, scripts := false, false
		for _, match := range link.FindAllStringSubmatch(body, -1) {
			resp, raw := b.do("GET", match[1], nil)
			if packages != nil {
				resp, raw = b.follow(resp)
			}
			sum := sha256.Sum256([]byte(raw))
			if resp.StatusCode != 200 || hex.EncodeToString(sum[:]) != match[3] {
				t.Fatalf("download %s = %d, checksum differs", match[2], resp.StatusCode)
			}
			t.Logf("%s: %s, %d bytes", target, match[2], len(raw))
			scripts = scripts || match[2] == "install.sh" && strings.Contains(raw, build.repository)
			if strings.HasSuffix(match[2], want.suffix) {
				found = strings.HasPrefix(raw, want.prefix)
				path := filepath.Join(out, match[2])
				if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
					t.Fatal(err)
				}
				system, _, _ := strings.Cut(build.target, "_")
				if expected := signers[system]; expected != "" {
					got, err := signer(match[2], []byte(raw))
					if err != nil || got != expected {
						t.Fatalf("%s: %s is signed by %s, want %s: %v", target, match[2], got, expected, err)
					}
					// The machine reads the signature on its own, from the same file.
					if !strings.Contains(body, `<dt>Certificate</dt><dd class="mono mid">`+got) {
						t.Fatalf("%s: the page does not show the signer of %s", target, match[2])
					}
					t.Logf("%s: signed by the uploaded certificate, SHA-256 %s", target, got)
				}
				if system == "macos" {
					checkAdHoc(t, path)
				}
			}
		}
		if !found {
			t.Fatalf("%s has no valid %s package", target, want.suffix)
		}
		// nsgo takes the repository in the install scripts from the origin remote.
		if strings.HasPrefix(build.target, "linux_") && !scripts {
			t.Fatalf("%s has no install.sh for %s", target, build.repository)
		}
	}

	// A build that failed says more than a restart that it never reached, so this comes after the builds.
	if left := front.left(); len(left) != 0 {
		t.Fatalf("the control plane never stopped during %v", left)
	}

	// Metering, disposal and token lifetime.
	usage, err := db.BuildUsage(ctx, workspace.ID, time.Now().AddDate(0, -1, 0))
	if err != nil {
		t.Fatal(err)
	}
	ended, err := db.BuildsByWorkspace(ctx, workspace.ID, store.BuildFilter{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	charged := int64(0)
	for _, build := range ended {
		charged += build.BilledCredits
	}
	if started := len(builds) + 1; len(ended) != started || usage.Builds != int64(started) || usage.Credits < int64(len(builds)) || usage.Credits != charged || usage.Reserved != 0 {
		t.Fatalf("%d builds, usage = %+v, charged %d", len(ended), usage, charged)
	}
	t.Logf("usage: %+v", usage)
	// The runner's answer and the disposal overlap. Docker takes a while to remove a container with caches and refuses a second request meanwhile, so maintenance has to ask again.
	disposed := false
	for range 20 {
		if app := front.running(t); app != nil {
			if err := app.MaintainBuilds(ctx); err != nil {
				t.Fatal(err)
			}
		}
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
	// One answer to a claim was lost with its token, which ends by itself after an hour.
	served := map[string]int{}
	for _, build := range append(builds, stranger) {
		served[build.repository]++
	}
	for name, builds := range served {
		if times := gh.Served(strings.TrimPrefix(name, "acme/")); times != builds {
			t.Errorf("%s was fetched %d times for %d builds", name, times, builds)
		}
	}
	if live := gh.LiveTokens(); live != 1 {
		t.Fatalf("%d live tokens", live)
	}
}
