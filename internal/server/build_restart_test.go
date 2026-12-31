package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/blob"
	"github.com/nsgo-dev/nsgo-labic/internal/blob/blobtest"
	"github.com/nsgo-dev/nsgo-labic/internal/buildrunner"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func claimBody(seed string) string {
	return fmt.Sprintf(`{"protocol": %d, "session_token": %q}`, buildrunner.Protocol, strings.Repeat(seed, 32))
}

func (b *buildHarness) runnerSend(t *testing.T, method, path, token, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, b.server.URL+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(answer)
}

func announcement(name, content string) string {
	body, _ := json.Marshal(buildrunner.Upload{Name: name, Size: int64(len(content)), SHA256: hashToken(content)})
	return string(body)
}

// sendPackage uploads a package through the control plane and returns the status of the last step.
func (b *buildHarness) sendPackage(t *testing.T, name, content string) int {
	t.Helper()
	if status, body := b.runnerSend(t, http.MethodPost, buildrunner.UploadPath, "session", announcement(name, content)); status != http.StatusOK || strings.TrimSpace(body) != `{"stored":false}` {
		t.Fatalf("announce = %d %s", status, body)
	}
	status, _ := b.runnerSend(t, http.MethodPut, buildrunner.ArtifactPath+"?name="+url.QueryEscape(name), "session", content)
	return status
}

func newTestBucket(t *testing.T, client *http.Client) (*blobtest.Bucket, *blob.S3) {
	t.Helper()
	remote := blobtest.New(t.TempDir())
	packages, err := blob.NewS3("http://bucket.test/packages", blobtest.Region, blobtest.KeyID, blobtest.SecretKey, client)
	if err != nil {
		t.Fatal(err)
	}
	return remote, packages
}

// network connects the runner, the control plane, GitHub and the bucket in memory, so that the time of a synctest bubble can pass.
type network struct {
	mu    sync.Mutex
	hosts map[string]http.Handler
	// intercept answers a request instead of its host when it returns true.
	intercept func(*http.Request) (*http.Response, error, bool)
}

func (n *network) client() *http.Client { return &http.Client{Transport: n} }

func (n *network) RoundTrip(r *http.Request) (*http.Response, error) {
	if n.intercept != nil {
		if resp, err, done := n.intercept(r); done {
			return resp, err
		}
	}
	return n.serve(r)
}

func (n *network) serve(r *http.Request) (*http.Response, error) {
	n.mu.Lock()
	host := n.hosts[r.URL.Host]
	n.mu.Unlock()
	if host == nil {
		return nil, errors.New("connection refused")
	}
	received := r.Clone(r.Context())
	if received.Body == nil {
		received.Body = http.NoBody
	}
	received.Host, received.RequestURI = r.URL.Host, r.URL.RequestURI()
	answer := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		host.ServeHTTP(answer, received)
	}()
	select {
	case <-done:
		return answer.Result(), nil
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
}

// platform is a control plane whose process can stop and start again with the same database and packages.
type platform struct {
	*buildHarness
	*network
	source   *sourceServer
	bucket   *blobtest.Bucket
	packages blob.Store
}

const controlHost = "runner.test"

func newPlatform(t *testing.T, bucket bool) *platform {
	t.Helper()
	source := newSourceServer(t, map[string]string{"go.mod": "module example.com/one\n", "nsgo.yaml": "name: One\n"})
	p := &platform{buildHarness: newSourceHarness(t, source, "starter"), network: &network{hosts: map[string]http.Handler{}}, source: source}
	p.hosts[strings.TrimPrefix(source.URL, "http://")] = source.Config.Handler
	if bucket {
		p.bucket, p.packages = newTestBucket(t, &http.Client{Transport: p.network})
		p.hosts["bucket.test"] = p.bucket
	}
	p.app.now = time.Now
	if p.packages != nil {
		p.app.UsePackageStore(p.packages)
	}
	p.hosts[controlHost] = p.app.Handler()
	return p
}

// startAhead starts a build at the time at which a synctest bubble begins. The page of the build cannot be used inside of one, because real connections do not belong to it.
func (p *platform) startAhead(t *testing.T) {
	t.Helper()
	epoch := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	p.app.now, p.app.started = func() time.Time { return epoch }, epoch
	p.start(t)
	p.app.now = time.Now
}

// restart ends the process and starts another one after the pause.
func (p *platform) restart(t *testing.T, pause time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.hosts, controlHost)
	old := p.app
	go func() {
		time.Sleep(pause)
		app, err := New(p.cfg, p.store, p.github, old.gcp, old.box)
		if err != nil {
			t.Error(err)
			return
		}
		app.background = old.background
		app.UseBuilds(p.machines, old.buildVault)
		if p.packages != nil {
			app.UsePackageStore(p.packages)
		}
		if err := app.MaintainBuilds(context.Background()); err != nil {
			t.Error(err)
		}
		p.mu.Lock()
		p.app = app
		p.hosts[controlHost] = app.Handler()
		p.mu.Unlock()
	}()
}

// run runs the machine that was launched last. The stand-in for nsgo runs the script with the package directory in $out.
func (p *platform) run(t *testing.T, script string) error {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the nsgo stand-in is a shell script")
	}
	nsgo := filepath.Join(t.TempDir(), "nsgo")
	if err := os.WriteFile(nsgo, []byte("#!/bin/sh\nset -e\n[ $1 != version ] || exit 0\nout=$5/releases\nmkdir -p \"$out\"\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	runner := &buildrunner.Runner{URL: "http://" + controlHost, LaunchToken: p.machines.last(t).LaunchToken, WorkDir: filepath.Join(t.TempDir(), "w"), Command: nsgo, Go: "go", HTTP: p.client()}
	return runner.Run(context.Background())
}

func (p *platform) log(t *testing.T, id int64) string {
	t.Helper()
	lines, err := p.store.BuildLogsAfter(context.Background(), id, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	out := ""
	for _, line := range lines {
		out += line.Text + "\n"
	}
	return out
}

const twoPackages = "printf one >\"$out/one.deb\"\nprintf two >\"$out/two.txt\"\n"

// TestRestartAtEveryStep stops the control plane for a minute at every request of a build. Each request is lost once before it arrives and once with its answer.
func TestRestartAtEveryStep(t *testing.T) {
	for _, kind := range []struct {
		name   string
		bucket bool
		steps  []string
	}{
		{"directory", false, []string{buildrunner.ClaimPath, buildrunner.StartPath, buildrunner.LogsPath, buildrunner.UploadPath, buildrunner.ArtifactPath, buildrunner.CommitPath, buildrunner.FinishPath}},
		{"bucket", true, []string{buildrunner.UploadPath, buildrunner.CommitPath, buildrunner.FinishPath}},
	} {
		for _, step := range kind.steps {
			for _, lost := range []string{"request", "answer"} {
				t.Run(kind.name+step[strings.LastIndex(step, "builds")+len("builds"):]+" "+lost, func(t *testing.T) {
					p := newPlatform(t, kind.bucket)
					p.startAhead(t)
					synctest.Test(t, func(t *testing.T) {
						hit := atomic.Bool{} // The runner has several requests under way.
						p.intercept = func(r *http.Request) (*http.Response, error, bool) {
							if r.URL.Host != controlHost || r.URL.Path != step || !hit.CompareAndSwap(false, true) {
								return nil, nil, false
							}
							if lost == "answer" {
								if _, err := p.serve(r); err != nil {
									t.Error(err)
								}
							}
							p.restart(t, time.Minute)
							return nil, errors.New("connection reset"), true
						}
						if err := p.run(t, twoPackages); err != nil {
							t.Fatal(err)
						}
						build := p.latest(t)
						if !hit.Load() || build.Status != store.BuildSucceeded || len(p.machines.launched) != 1 || build.LaunchAttempts != 0 {
							t.Fatalf("hit = %v, %d machines, build = %+v\n%s", hit.Load(), len(p.machines.launched), build, p.log(t, build.ID))
						}
						stored, err := p.store.BuildArtifacts(context.Background(), build.ID)
						if err != nil || len(stored) != 2 || stored[0].Size != 3 {
							t.Fatalf("stored = %+v, %v", stored, err)
						}
						usage, err := p.store.BuildUsage(context.Background(), p.workspaceID, buildPeriodStart(time.Now()))
						if err != nil || build.BilledCredits < 1 || build.BilledCredits > 3 || usage.Credits != build.BilledCredits || usage.Reserved != 0 || usage.Builds != 1 {
							t.Fatalf("build = %+v, usage = %+v, %v", build, usage, err)
						}
						events, _ := p.store.WorkspaceEvents(context.Background(), p.workspaceID, 0, 100)
						seen := map[string]int{}
						for _, event := range events {
							seen[event.Action]++
						}
						if seen["build_claimed"] != 1 || seen["build_succeeded"] != 1 {
							t.Fatalf("events = %v", seen)
						}
					})
				})
			}
		}
	}
}

func TestStorageFaultOutlivesARestart(t *testing.T) {
	for name, down := range map[string]func(*blobtest.Bucket){
		"the bucket is down": func(b *blobtest.Bucket) { b.Answer(http.StatusServiceUnavailable) },
		"the bucket is full": (*blobtest.Bucket).Fill,
	} {
		t.Run(name, func(t *testing.T) {
			p := newPlatform(t, true)
			p.startAhead(t)
			synctest.Test(t, func(t *testing.T) {
				down(p.bucket)
				commits, restarted := 0, false
				p.intercept = func(r *http.Request) (*http.Response, error, bool) {
					if r.URL.Path == buildrunner.CommitPath {
						commits++
					}
					// The process that saw the fault is not the one that ends the build.
					if r.URL.Path == buildrunner.FinishPath && !restarted {
						restarted = true
						p.restart(t, 10*time.Second)
						return nil, errors.New("connection reset"), true
					}
					return nil, nil, false
				}
				if err := p.run(t, twoPackages); err != nil {
					t.Fatal(err)
				}
				build := p.latest(t)
				if commits < 3 || !restarted || build.Status != store.BuildError || build.BilledCredits != 0 || !strings.Contains(build.Reason, "could not be stored") {
					t.Fatalf("%d commits, build = %+v\n%s", commits, build, p.log(t, build.ID))
				}
				if usage, err := p.store.BuildUsage(context.Background(), p.workspaceID, buildPeriodStart(time.Now())); err != nil || usage.Builds != 0 || usage.Credits != 0 {
					t.Fatalf("usage = %+v, %v", usage, err)
				}
			})
		})
	}
	t.Run("the bucket stops answering", func(t *testing.T) {
		p := newPlatform(t, true)
		p.startAhead(t)
		synctest.Test(t, func(t *testing.T) {
			p.intercept = func(r *http.Request) (*http.Response, error, bool) {
				if r.URL.Host != "bucket.test" || r.Method == http.MethodPut {
					return nil, nil, false
				}
				<-r.Context().Done()
				return nil, r.Context().Err(), true
			}
			err := p.run(t, twoPackages)
			// The last check ends after the build.
			p.app.WaitIdle(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if build := p.latest(t); build.Status != store.BuildError || build.BilledCredits != 0 {
				t.Fatalf("build = %+v\n%s", build, p.log(t, build.ID))
			}
		})
	})
	// The runner's own part of an upload is no fault of the platform.
	t.Run("the package never arrives", func(t *testing.T) {
		p := newPlatform(t, true)
		p.startAhead(t)
		synctest.Test(t, func(t *testing.T) {
			p.intercept = func(r *http.Request) (*http.Response, error, bool) {
				if r.URL.Host == "bucket.test" && r.Method == http.MethodPut && !strings.Contains(r.URL.Path, "/check/") {
					return nil, errors.New("connection reset"), true
				}
				return nil, nil, false
			}
			if err := p.run(t, twoPackages); err != nil {
				t.Fatal(err)
			}
			if build := p.latest(t); build.Status != store.BuildFailed || build.BilledCredits == 0 || !strings.Contains(build.Reason, "connection reset") {
				t.Fatalf("build = %+v", build)
			}
		})
	})
}

// TestLargePackageAvoidsTheProxy sends a package that is larger than the proxy in front of the control plane allows.
func TestLargePackageAvoidsTheProxy(t *testing.T) {
	const size, limit = 300 << 20, 100 << 20
	p := newPlatform(t, true)
	p.start(t)
	control := p.app.Handler()
	p.hosts[controlHost] = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > limit {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		control.ServeHTTP(w, r)
	})
	if err := p.run(t, fmt.Sprintf("dd if=/dev/zero of=\"$out/large.deb\" bs=1 count=0 seek=%d 2>/dev/null\n", size)); err != nil {
		t.Fatal(err)
	}
	build := p.latest(t)
	stored, err := p.store.BuildArtifacts(context.Background(), build.ID)
	if err != nil || build.Status != store.BuildSucceeded || len(stored) != 1 || stored[0].Size != size {
		t.Fatalf("build = %+v, stored = %+v, %v\n%s", build, stored, err, p.log(t, build.ID))
	}
	if left, _ := filepath.Glob(filepath.Join(p.cfg.Builds.ArtifactDir, "*")); len(left) != 0 {
		t.Fatalf("the control plane kept %v", left)
	}
}

func TestClaimBelongsToOneMachine(t *testing.T) {
	ctx := context.Background()
	h := newBuildHarness(t, "", "starter")
	h.app.now, h.app.started = func() time.Time { return h.clock }, h.clock
	h.start(t)
	launch := h.machines.last(t).LaunchToken
	for name, tc := range map[string]struct {
		body string
		want int
		code cloudapi.Code
		text string
	}{
		"an older runner":       {`{}`, http.StatusUpgradeRequired, cloudapi.CodeClientOutdated, "protocol 0"},
		"a newer runner":        {`{"protocol": 99}`, http.StatusUpgradeRequired, cloudapi.CodeClientOutdated, "same release"},
		"a short session token": {fmt.Sprintf(`{"protocol": %d, "session_token": "short"}`, buildrunner.Protocol), http.StatusBadRequest, cloudapi.CodeInvalidField, "too short"},
		"no JSON":               {`claim`, http.StatusBadRequest, cloudapi.CodeInvalidField, "invalid"},
	} {
		status, body := h.runnerSend(t, http.MethodPost, buildrunner.ClaimPath, launch, tc.body)
		var refused cloudapi.ErrorBody
		if err := json.Unmarshal([]byte(body), &refused); err != nil || status != tc.want || refused.Error.Code != tc.code || !strings.Contains(refused.Error.Message, tc.text) {
			t.Errorf("%s = %d %s", name, status, body)
		}
	}
	if build := h.latest(t); build.Status != store.BuildLaunching {
		t.Fatalf("build = %+v", build)
	}

	// GitHub does not answer. The build waits for the machine's next try.
	h.github.tokenErr = errors.New("github is down")
	if got := h.runnerPost(t, buildrunner.ClaimPath, launch, claimBody("a")); got != http.StatusServiceUnavailable {
		t.Fatalf("claim without GitHub = %d", got)
	}
	h.github.tokenErr = nil
	status, body := h.runnerSend(t, http.MethodPost, buildrunner.ClaimPath, launch, claimBody("a"))
	var spec buildrunner.Spec
	if err := json.Unmarshal([]byte(body), &spec); err != nil || status != http.StatusOK || spec.Protocol != buildrunner.Protocol || spec.SourceToken == "" {
		t.Fatalf("claim = %d %s", status, body)
	}
	for _, path := range []string{buildrunner.ClaimPath, buildrunner.StartPath} {
		if got := h.runnerPost(t, path, launch, claimBody("b")); got != http.StatusUnauthorized {
			t.Fatalf("%s of another machine = %d", path, got)
		}
	}
	if got := h.runnerPost(t, buildrunner.LogsPath, strings.Repeat("a", 32), `{}`); got != http.StatusUnauthorized {
		t.Fatalf("log before the start = %d", got)
	}

	// The machine is given up on before it starts, and another one gets the build.
	h.clock = h.clock.Add(buildLaunchTimeout + time.Minute)
	if err := h.app.MaintainBuilds(ctx); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{buildrunner.ClaimPath, buildrunner.StartPath} {
		if got := h.runnerPost(t, path, launch, claimBody("a")); got != http.StatusUnauthorized {
			t.Fatalf("%s after the machine was given up on = %d", path, got)
		}
	}
	h.clock = h.clock.Add(time.Hour)
	if err := h.app.MaintainBuilds(ctx); err != nil {
		t.Fatal(err)
	}
	launch = h.machines.last(t).LaunchToken
	if got := h.runnerPost(t, buildrunner.ClaimPath, launch, claimBody("c")); got != http.StatusOK {
		t.Fatalf("claim of the next machine = %d", got)
	}
	for range 2 {
		if got := h.runnerPost(t, buildrunner.StartPath, launch, claimBody("c")); got != http.StatusNoContent {
			t.Fatalf("start = %d", got)
		}
	}
	if build := h.latest(t); build.Status != store.BuildRunning || !build.ClaimedAt.Equal(h.clock) || build.LaunchAttempts != 1 {
		t.Fatalf("build = %+v", build)
	}
	if got := h.runnerPost(t, buildrunner.ClaimPath, launch, claimBody("c")); got != http.StatusUnauthorized {
		t.Fatalf("claim after the start = %d", got)
	}

	// Waiting does not help when GitHub no longer has the repository.
	h.start(t)
	h.github.tokenErr = fmt.Errorf("%w: 404", githubclient.ErrGone)
	if got := h.runnerPost(t, buildrunner.ClaimPath, h.machines.last(t).LaunchToken, claimBody("d")); got != http.StatusNotFound {
		t.Fatalf("claim without the repository = %d", got)
	}
	if build := h.latest(t); build.Status != store.BuildError || build.BilledCredits != 0 {
		t.Fatalf("build = %+v", build)
	}
}

func TestUploadRefusals(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	build := h.start(t)
	if _, err := h.store.ClaimBuild(context.Background(), hashToken(h.machines.last(t).LaunchToken), hashToken("session"), time.Now()); err != nil {
		t.Fatal(err)
	}
	announce := func(name string, size int64, digest string) (int, string) {
		body, _ := json.Marshal(buildrunner.Upload{Name: name, Size: size, SHA256: digest})
		return h.runnerSend(t, http.MethodPost, buildrunner.UploadPath, "session", string(body))
	}
	digest := hashToken("package")
	for i := range 5 {
		if status, body := announce(fmt.Sprintf("large-%d", i), 1<<30-7, digest); status != http.StatusOK {
			t.Fatalf("announce %d = %d %s", i, status, body)
		}
	}
	if status, body := announce("app.deb", 7, digest); status != http.StatusOK {
		t.Fatalf("announce = %d %s", status, body)
	}
	for name, tc := range map[string]struct {
		name   string
		size   int64
		digest string
		want   int
		code   cloudapi.Code
	}{
		"a path":            {"../app.deb", 7, digest, http.StatusBadRequest, cloudapi.CodeInvalidField},
		"too large":         {"b.deb", buildrunner.MaxArtifactBytes + 1, digest, http.StatusBadRequest, cloudapi.CodeInvalidField},
		"negative":          {"b.deb", -1, digest, http.StatusBadRequest, cloudapi.CodeInvalidField},
		"no digest":         {"b.deb", 7, "", http.StatusBadRequest, cloudapi.CodeInvalidField},
		"another size":      {"app.deb", 8, digest, http.StatusConflict, cloudapi.CodeAlreadyExists},
		"over the limit":    {"b.deb", 100, digest, http.StatusConflict, cloudapi.CodeLimitReached},
		"the same as first": {"app.deb", 7, digest, http.StatusOK, ""},
	} {
		status, body := announce(tc.name, tc.size, tc.digest)
		var refused cloudapi.ErrorBody
		json.Unmarshal([]byte(body), &refused)
		if status != tc.want || tc.code != "" && (refused.Error == nil || refused.Error.Code != tc.code) {
			t.Errorf("%s = %d %s", name, status, body)
		}
	}
	if status, body := announce("b.deb", 28, digest); status != http.StatusOK {
		t.Fatalf("up to the limit = %d %s", status, body)
	}

	put := func(name, content string) int {
		status, _ := h.runnerSend(t, http.MethodPut, buildrunner.ArtifactPath+"?name="+name, "session", content)
		return status
	}
	for name, tc := range map[string]struct {
		name, content string
		want          int
	}{
		"not announced": {"other.deb", "package", http.StatusNotFound},
		"other bytes":   {"app.deb", "PACKAGE", http.StatusBadRequest},
		"more bytes":    {"app.deb", "package and more", http.StatusBadRequest},
		"fewer bytes":   {"app.deb", "pack", http.StatusBadRequest},
	} {
		if got := put(tc.name, tc.content); got != tc.want {
			t.Errorf("%s = %d", name, got)
		}
	}
	commit := func() int {
		return h.runnerPost(t, buildrunner.CommitPath, "session", `{"name": "app.deb"}`)
	}
	if got := commit(); got != http.StatusNotFound {
		t.Fatalf("commit without a file = %d", got)
	}
	// None of that is a fault of the platform.
	if build, err := h.store.BuildByID(context.Background(), h.workspaceID, build.ID); err != nil || build.PlatformFault {
		t.Fatalf("build = %+v, %v", build, err)
	}
	for range 2 {
		if got := put("app.deb", "package"); got != http.StatusNoContent {
			t.Fatalf("put = %d", got)
		}
		if got := commit(); got != http.StatusNoContent {
			t.Fatalf("commit = %d", got)
		}
	}
	if status, body := announce("app.deb", 7, digest); status != http.StatusOK || strings.TrimSpace(body) != `{"stored":true}` {
		t.Fatalf("announce a stored package = %d %s", status, body)
	}
	left, _ := filepath.Glob(filepath.Join(h.cfg.Builds.ArtifactDir, uploadFiles))
	if len(left) != 0 {
		t.Fatalf("uploads remain: %v", left)
	}
}

// TestBucketGetsOnlyTheAnnouncedPackage sends other files with a grant, to a bucket that checks digests and to one that does not.
func TestBucketGetsOnlyTheAnnouncedPackage(t *testing.T) {
	for name, lax := range map[string]bool{"the bucket checks digests": false, "the bucket does not": true} {
		t.Run(name, func(t *testing.T) {
			p := newPlatform(t, true)
			if lax {
				p.bucket.IgnoreDigests()
			}
			build := p.start(t)
			if _, err := p.store.ClaimBuild(context.Background(), hashToken(p.machines.last(t).LaunchToken), hashToken("session"), time.Now()); err != nil {
				t.Fatal(err)
			}
			announce := func() buildrunner.Grant {
				t.Helper()
				status, body := p.runnerSend(t, http.MethodPost, buildrunner.UploadPath, "session", announcement("app.deb", "package"))
				var grant buildrunner.Grant
				if err := json.Unmarshal([]byte(body), &grant); err != nil || status != http.StatusOK || strings.Contains(body, blobtest.SecretKey) {
					t.Fatalf("announce = %d %s", status, body)
				}
				return grant
			}
			grant := announce()
			put := func(content string) int {
				t.Helper()
				req, _ := http.NewRequest(http.MethodPut, grant.URL, strings.NewReader(content))
				for name, value := range grant.Headers {
					req.Header.Set(name, value)
				}
				resp, err := p.client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				return resp.StatusCode
			}
			commit := func() int { return p.runnerPost(t, buildrunner.CommitPath, "session", `{"name": "app.deb"}`) }
			if got := put("package and more"); got != http.StatusForbidden {
				t.Fatalf("a larger file = %d", got)
			}
			if got := commit(); got != http.StatusNotFound {
				t.Fatalf("commit without a file = %d", got)
			}
			if got := put("PACKAGE"); (got == http.StatusOK) != lax {
				t.Fatalf("other bytes = %d", got)
			}
			if got, want := commit(), map[bool]int{false: http.StatusNotFound, true: http.StatusBadRequest}[lax]; got != want {
				t.Fatalf("commit of other bytes = %d, want %d", got, want)
			}
			if paths := p.bucket.Paths(); len(paths) != 0 {
				t.Fatalf("the bucket keeps %v", paths)
			}
			if again := announce(); again.URL != grant.URL {
				t.Fatalf("another key: %s, %s", grant.URL, again.URL)
			}
			if got := put("package"); got != http.StatusOK {
				t.Fatalf("put = %d", got)
			}
			if got := commit(); got != http.StatusNoContent {
				t.Fatalf("commit = %d", got)
			}
			if got := announce(); !got.Stored || got.URL != "" {
				t.Fatalf("a grant for a stored package: %+v", got)
			}
			if got, _ := p.runnerSend(t, http.MethodPut, buildrunner.ArtifactPath+"?name=app.deb", "session", "package"); got != http.StatusNotFound {
				t.Fatalf("a package through the control plane = %d", got)
			}
			if stored, err := p.store.BuildArtifacts(context.Background(), build.ID); err != nil || len(stored) != 1 {
				t.Fatalf("stored = %+v, %v", stored, err)
			}
		})
	}
}

// A package that is announced or uploaded and never finished goes away.
func TestUnfinishedUploadsAreDeleted(t *testing.T) {
	ctx := context.Background()
	p := newPlatform(t, true)
	p.start(t)
	if _, err := p.store.ClaimBuild(ctx, hashToken(p.machines.last(t).LaunchToken), hashToken("session"), time.Now()); err != nil {
		t.Fatal(err)
	}
	_, body := p.runnerSend(t, http.MethodPost, buildrunner.UploadPath, "session", announcement("app.deb", "package"))
	var grant buildrunner.Grant
	if err := json.Unmarshal([]byte(body), &grant); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPut, grant.URL, strings.NewReader("package"))
	for name, value := range grant.Headers {
		req.Header.Set(name, value)
	}
	if resp, err := p.client().Do(req); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("put = %v, %v", resp, err)
	}
	stale := filepath.Join(p.cfg.Builds.ArtifactDir, "upload-123")
	if err := os.WriteFile(stale, []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	p.app.UseBuilds(p.machines, p.app.buildVault)
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the file of a stopped process remains: %v", err)
	}
	p.app.now = func() time.Time { return time.Now().Add(uploadLife + time.Hour) }
	if err := p.app.MaintainBuilds(ctx); err != nil {
		t.Fatal(err)
	}
	if paths := p.bucket.Paths(); len(paths) != 0 {
		t.Fatalf("the bucket keeps %v", paths)
	}
}

// slowStore is a bucket whose check takes long.
type slowStore struct {
	*blob.S3
	wait time.Duration
}

func (s slowStore) Verify(ctx context.Context, key string, size int64, digest string) error {
	time.Sleep(s.wait)
	return s.S3.Verify(ctx, key, size, digest)
}

func TestSlowCheckGoesOn(t *testing.T) {
	p := newPlatform(t, true)
	p.packages = slowStore{p.packages.(*blob.S3), 3 * time.Minute}
	p.app.UsePackageStore(p.packages)
	p.startAhead(t)
	synctest.Test(t, func(t *testing.T) {
		puts := 0
		p.intercept = func(r *http.Request) (*http.Response, error, bool) {
			if r.URL.Host == "bucket.test" && r.Method == http.MethodPut && !strings.Contains(r.URL.Path, "/check/") {
				puts++
			}
			return nil, nil, false
		}
		done := make(chan error, 1)
		go func() { done <- p.run(t, "printf one >\"$out/one.deb\"\n") }()
		time.Sleep(2 * time.Minute)
		// A process that stops waits for the check.
		short, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if p.app.WaitIdle(short) {
			t.Error("the check of a package counts as nothing to do")
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if build := p.latest(t); build.Status != store.BuildSucceeded || puts != 1 {
			t.Fatalf("%d uploads, build = %+v", puts, build)
		}
		if !p.app.WaitIdle(context.Background()) {
			t.Fatal("something still runs")
		}
	})
}

func TestStoppingStartsNoMachines(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	h.app.StopLaunches()
	if build := h.start(t); build.Status != store.BuildQueued || len(h.machines.launched) != 0 {
		t.Fatalf("build = %+v", build)
	}
}

// outageStore is a database that does not answer for a while.
type outageStore struct {
	store.Store
	down bool
}

func (o *outageStore) OpenBuilds(ctx context.Context) ([]store.Build, error) {
	if o.down {
		return nil, errors.New("connection refused")
	}
	return o.Store.OpenBuilds(ctx)
}

// Runners cannot report while the database is down, and are not lost then.
func TestOutageDoesNotLoseBuilds(t *testing.T) {
	ctx := context.Background()
	h := newBuildHarness(t, "", "starter")
	h.app.now, h.app.started = func() time.Time { return h.clock }, h.clock
	h.start(t)
	if _, err := h.store.ClaimBuild(ctx, hashToken(h.machines.last(t).LaunchToken), hashToken("session"), h.clock); err != nil {
		t.Fatal(err)
	}
	db := &outageStore{Store: h.store, down: true}
	h.app.store = db
	h.clock = h.clock.Add(10 * time.Minute)
	if err := h.app.MaintainBuilds(ctx); err == nil {
		t.Fatal("no error without a database")
	}
	db.down = false
	for _, tc := range []struct {
		after time.Duration
		want  store.BuildStatus
	}{{time.Second, store.BuildRunning}, {time.Minute, store.BuildRunning}, {store.LostAfter, store.BuildFailed}} {
		h.clock = h.clock.Add(tc.after)
		if err := h.app.MaintainBuilds(ctx); err != nil {
			t.Fatal(err)
		}
		if build := h.latest(t); build.Status != tc.want {
			t.Fatalf("after %s: build = %+v", tc.after, build)
		}
	}
}

func TestStoppedUploadIsNoFault(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	build := h.start(t)
	if _, err := h.store.ClaimBuild(context.Background(), hashToken(h.machines.last(t).LaunchToken), hashToken("session"), time.Now()); err != nil {
		t.Fatal(err)
	}
	if status, body := h.runnerSend(t, http.MethodPost, buildrunner.UploadPath, "session", announcement("app.deb", "package")); status != http.StatusOK {
		t.Fatalf("announce = %d %s", status, body)
	}
	req := httptest.NewRequest(http.MethodPut, buildrunner.ArtifactPath+"?name=app.deb", io.MultiReader(bytes.NewReader([]byte("pack")), brokenReader{}))
	req.Header.Set("Authorization", "Bearer session")
	answer := httptest.NewRecorder()
	h.app.Handler().ServeHTTP(answer, req)
	if answer.Code != http.StatusBadRequest {
		t.Fatalf("a broken upload = %d", answer.Code)
	}
	if build, err := h.store.BuildByID(context.Background(), h.workspaceID, build.ID); err != nil || build.PlatformFault {
		t.Fatalf("build = %+v, %v", build, err)
	}
	// A directory that takes no files is one.
	h.app.cfg.Builds.ArtifactDir = "/dev/null/packages"
	if got := h.sendPackage(t, "app.deb", "package"); got != http.StatusInternalServerError {
		t.Fatalf("upload without a directory = %d", got)
	}
	if build, err := h.store.BuildByID(context.Background(), h.workspaceID, build.ID); err != nil || !build.PlatformFault {
		t.Fatalf("build = %+v, %v", build, err)
	}
}

type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error) { return 0, errors.New("connection reset") }
