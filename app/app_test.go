package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/cloudapi/sandbox"
)

// TestMain gives the platform the main thread under nsgo test -target.
func TestMain(m *testing.M) { nsgotest.Main(m) }

const soon = 10 * time.Second

// today is the date of the app and its server in tests.
var today = time.Date(2026, 12, 29, 9, 30, 0, 0, time.UTC)

// network stands between the app and its server, and lets a test break the way.
type network struct {
	mu       sync.Mutex
	next     http.RoundTripper
	requests []*http.Request
	// answer, when set, may answer a request in the server's place. Returning nil and no error lets it through.
	answer func(*http.Request) (*http.Response, error)
}

func (n *network) RoundTrip(r *http.Request) (*http.Response, error) {
	n.mu.Lock()
	n.requests = append(n.requests, r)
	answer := n.answer
	n.mu.Unlock()
	if answer != nil {
		if resp, err := answer(r); resp != nil || err != nil {
			return resp, err
		}
	}
	return n.next.RoundTrip(r)
}

func (n *network) set(answer func(*http.Request) (*http.Response, error)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.answer = answer
}

func (n *network) count(method, suffix string) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	count := 0
	for _, r := range n.requests {
		if r.Method == method && strings.HasSuffix(r.URL.Path, suffix) {
			count++
		}
	}
	return count
}

var errLost = errors.New("connection lost")

func lost(*http.Request) (*http.Response, error) { return nil, errLost }

// lose drops the requests whose path ends so. The server still gets them when it is told to.
func (n *network) lose(suffix string, delivered bool) {
	n.set(func(r *http.Request) (*http.Response, error) {
		if !strings.HasSuffix(r.URL.Path, suffix) {
			return nil, nil
		}
		if delivered {
			if _, err := n.next.RoundTrip(r); err != nil {
				return nil, err
			}
		}
		return nil, errLost
	})
}

func (n *network) refuse(suffix string, status int, code cloudapi.Code, field string) {
	n.set(func(r *http.Request) (*http.Response, error) {
		if !strings.HasSuffix(r.URL.Path, suffix) {
			return nil, nil
		}
		body, err := json.Marshal(cloudapi.ErrorBody{Error: &cloudapi.Error{Code: code, Field: field, Message: "Upgrade to the Team plan for $49.", RequestID: "req-7"}})
		return response(r, status, string(body)), err
	})
}

func response(r *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Status: http.StatusText(status), Header: http.Header{}, Body: io.NopCloser(bytes.NewReader([]byte(body))), Request: r, ContentLength: int64(len(body))}
}

// harness is the app with a server in memory.
type harness struct {
	*nsgotest.App
	t     *testing.T
	cloud *sandbox.Server
	net   *network
	setup setup
}

type setup struct {
	os      core.OS
	locale  string
	dark    bool
	offline bool
	camera  bool
	size    core.Size
	version core.OSVersion
	safe    core.Edges
	// scale is the text size that the user chose, 1 when zero.
	scale   float32
	options []nsgotest.Option
	// cloud is a team with a few builds when nil.
	cloud *sandbox.Server
	// next leads to another server than cloud, where the date is now.
	next http.RoundTripper
	now  time.Time
	// signedOut starts at the welcome page.
	signedOut bool
	storage   map[string]string
	// answer is the network's from the start.
	answer  func(*http.Request) (*http.Response, error)
	secrets map[string]string
}

func (s setup) environment() core.Environment {
	env := core.Environment{OS: s.os, Idiom: core.IdiomPhone, Locale: s.locale, Network: &core.Network{Online: !s.offline}, ScanCode: s.camera, DeviceName: "Test phone", Dark: s.dark, OSVersion: s.version, SafeArea: s.safe, FontScale: s.scale}
	if s.version.Major > 0 {
		// The heights of iOS's own bars.
		env.HeaderHeight, env.LargeHeaderHeight = 44, 96
	}
	return env
}

func start(t *testing.T, s setup) *harness {
	t.Helper()
	if s.os == "" {
		s.os = core.OSIOS
	}
	if s.locale == "" {
		s.locale = "en"
	}
	if s.cloud == nil {
		s.cloud = team()
	}
	if s.next == nil {
		s.next, s.now = s.cloud.Transport(), today
	}
	h := &harness{t: t, setup: s, cloud: s.cloud, net: &network{next: s.next, answer: s.answer}}
	if s.secrets == nil && !s.signedOut {
		s.secrets = map[string]string{accountSecret: stored(s.cloud, defaultServer)}
	}
	opts := []nsgotest.Option{nsgotest.Environment(s.environment()), nsgotest.WallTime(s.now), nsgotest.Storage(s.storage), nsgotest.Secrets(s.secrets)}
	opts = append(opts, s.options...)
	if s.size.Width > 0 {
		opts = append(opts, nsgotest.Size(s.size.Width, s.size.Height))
	}
	h.App = nsgotest.Start(t, func(cx *core.Scope) core.Node {
		a := newApp(cx, h.net)
		a.demoStep = 20 * time.Millisecond
		return a.view()
	}, opts...)
	return h
}

// stored is an account as the app keeps it.
func stored(cloud *sandbox.Server, server string) string {
	text, err := json.Marshal(account{Server: server, Token: cloud.Token(cloudapi.AppScopes...), User: cloud.User})
	if err != nil {
		panic(err)
	}
	return string(text)
}

// team is a server with one workspace of a few builds, the newest running.
func team() *sandbox.Server {
	cloud := sandbox.New("ada")
	cloud.Now = func() time.Time { return today }
	addTeam(cloud, cloudapi.RoleDeveloper)
	return cloud
}

func addTeam(cloud *sandbox.Server, role cloudapi.Role) {
	pools := []cloudapi.Pool{cloudapi.PoolPlatform}
	cloud.AddWorkspace(cloudapi.Workspace{
		WorkspaceRef: cloudapi.WorkspaceRef{ID: "w1", Name: "acme", Role: role}, Plan: cloudapi.Plan{ID: "starter", Name: "Starter"},
		Usage: cloudapi.Usage{Builds: 41, IncludedBuilds: new(int64(150)), Credits: 268, IncludedCredits: new(int64(600)), Reserved: 30, ResetsAt: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)},
	}, []cloudapi.Repository{{ID: "r1", FullName: "acme/notes", Private: true}, {ID: "r2", FullName: "acme/site"}},
		[]cloudapi.Target{{ID: "android_arm64", Name: "Android", Store: true, Pools: pools}, {ID: "linux_x64", Name: "Linux", Pools: pools}})
	add := func(b cloudapi.Build, detail cloudapi.BuildDetail, log ...string) {
		b.Workspace, b.CommitSHA = "w1", "91ab44d0c7"
		if b.CreatedBy == "" {
			b.CreatedBy = "ada"
		}
		b.CreatedAt = today.Add(-time.Duration(10-b.Number) * 10 * time.Minute)
		b.StartedAt = new(b.CreatedAt.Add(time.Minute))
		if b.Status.Ended() {
			b.FinishedAt = new(b.StartedAt.Add(3*time.Minute + 5*time.Second))
		}
		detail.Build = b
		cloud.AddBuild(detail, log...)
	}
	add(cloudapi.Build{ID: "b1", Number: 1, Repository: "acme/site", Ref: "main", Target: "linux_x64", Status: cloudapi.BuildSucceeded, CreatedBy: "bob"}, cloudapi.BuildDetail{}, "done")
	apk := cloud.NewPackage("Notes-1.0-arm64.apk", []byte(strings.Repeat("package ", 4000)), today.Add(6*24*time.Hour))
	old := cloud.NewPackage("Notes-0.9-arm64.apk", []byte("old"), today.Add(-time.Hour))
	add(cloudapi.Build{ID: "b2", Number: 2, Repository: "acme/notes", Ref: "main", Target: "android_arm64", Status: cloudapi.BuildSucceeded, BilledCredits: 4}, cloudapi.BuildDetail{Packages: []cloudapi.Package{apk, old}}, "compile", "done")
	add(cloudapi.Build{ID: "b3", Number: 3, Repository: "acme/notes", Ref: "feature/sync", Target: "linux_x64", Status: cloudapi.BuildFailed},
		cloudapi.BuildDetail{Reason: "nsgo build failed: exit status 1", FailureExcerpt: []cloudapi.LogLine{{ID: "2", Text: "sync.go:84: error: undefined: conflictOf"}}}, "compile", "sync.go:84: error: undefined: conflictOf", "failed")
	add(cloudapi.Build{ID: "b4", Number: 4, Repository: "acme/notes", Ref: "main", Target: "android_arm64", Status: cloudapi.BuildRunning}, cloudapi.BuildDetail{}, "checkout", "compile")
}

// tab selects a tab of the system's bar.
func (h *harness) tab(index int) {
	h.t.Helper()
	// The bar has no height where the system draws none, so a wait for it would never see it.
	h.wait("id:tabs")
	h.SelectTab("id:tab-bar", index)
}

// choose opens the system's menu of a button and takes the item at path.
func (h *harness) choose(selector string, path ...string) {
	h.t.Helper()
	h.Press(selector)
	h.ChoosePopup(path...)
}

// filter selects a segment of the build list's filter.
func (h *harness) filter(index int) {
	h.t.Helper()
	h.wait("id:filter")
	h.SelectTab("id:filter", index)
}

func (h *harness) wait(selector string) *nsgotest.View {
	h.t.Helper()
	return h.WaitFor(selector, soon)
}

func (h *harness) gone(selector string) {
	h.t.Helper()
	h.WaitForGone(selector, soon)
}

func (h *harness) until(what string, ok func() bool) {
	h.t.Helper()
	defer func() {
		if h.t.Failed() {
			h.t.Log("waited until ", what)
		}
	}()
	h.WaitUntil(soon, ok)
}

// online connects the device or takes its connection.
func (h *harness) online(is bool) {
	h.setup.offline = !is
	if is {
		h.net.set(nil)
	} else {
		h.net.set(lost)
	}
	h.SetEnvironment(h.setup.environment())
}

// persisted is a value as core.NewPersisted keeps it.
func persisted(v any) string {
	text, err := json.Marshal(map[string]any{"version": 0, "value": v})
	if err != nil {
		panic(err)
	}
	return string(text)
}

// openBuild opens a build from the list by its number.
func (h *harness) openBuild(number string) {
	h.t.Helper()
	h.listed(number)
	h.Press("text:/ #" + number + "$/")
	h.wait("id:build-page >> id:status")
}

// listed waits for the row of a build that says all of it, to the eye or to assistive technology.
func (h *harness) listed(number string, says ...string) {
	h.t.Helper()
	h.until("#"+number+" is listed with "+strings.Join(says, ", "), func() bool {
		for _, row := range h.Query("id:build-row") {
			words := append(textsOf(row), row.Props.Label)
			if slices.ContainsFunc(words, func(text string) bool { return strings.HasSuffix(text, " #"+number) }) && !slices.ContainsFunc(says, func(text string) bool { return !strings.Contains(strings.Join(words, "\n"), text) }) {
				return true
			}
		}
		return false
	})
}

// textsOf are the texts in a view, from its start to its end.
func textsOf(v *nsgotest.View) []string {
	var out []string
	if v.Text != "" {
		out = append(out, v.Text)
	}
	for _, child := range v.Children {
		out = append(out, textsOf(child)...)
	}
	return out
}

// newBuild opens the sheet for a new build.
func (h *harness) newBuild() {
	h.t.Helper()
	h.Press("id:new-build")
	h.wait("id:start-page")
}

func (h *harness) says(selector, want string) {
	h.t.Helper()
	h.until(selector+" says "+want, func() bool {
		all := h.Query(selector)
		if len(all) != 1 {
			return false
		}
		// A system button is one native view, without a text inside.
		title, _ := all[0].NativeProps["title"].(string)
		return strings.Contains(all[0].Text, want) || strings.Contains(title, want) || h.Exists(selector+" >> text:"+want)
	})
}

// Press waits until a view takes presses and presses it.
func (h *harness) Press(selector string) {
	h.t.Helper()
	h.wait(selector)
	h.until(selector+" takes presses", func() bool { return h.Enabled(selector) })
	h.App.Press(selector)
}
