package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

func TestFailedBuildShowsWhyFirst(t *testing.T) {
	h := start(t, setup{})
	h.openBuild("3")
	excerpt := h.wait("id:excerpt")
	h.wait("text:nsgo build failed: exit status 1")
	h.wait("text:undefined: conflictOf")
	if log, about := h.Find("id:open-log"), h.wait("text:feature/sync"); excerpt.WindowFrame().Origin.Y >= log.WindowFrame().Origin.Y || excerpt.WindowFrame().Origin.Y >= about.WindowFrame().Origin.Y {
		t.Error("the reason of the failure is below other things")
	}
	h.says("id:elapsed", "3:05")
	h.Press("id:excerpt")
	h.wait("id:log-page")
	h.Back()
	h.wait("id:build-page")
	h.Back()
	h.wait("id:builds-page")
}

func TestShareBuild(t *testing.T) {
	h := start(t, setup{os: core.OSAndroid})
	h.openBuild("3")
	h.Press("id:share")
	h.until("the sheet shows", func() bool { return len(h.Shares) == 1 })
	if h.Shares[0].Text != defaultServer+"/builds/b3" {
		t.Errorf("shared %q", h.Shares[0].Text)
	}
}

func TestCancelBuild(t *testing.T) {
	h := start(t, setup{})
	h.openBuild("4")
	h.wait("id:cancel")
	choice := 0
	h.OnAlert = func(core.AlertConfig) int { return choice }
	h.Press("id:cancel")
	if n := h.net.count(http.MethodPost, "/cancel"); n != 0 {
		t.Fatalf("%d requests although the user kept the build", n)
	}
	sameWidth := func(other string) {
		t.Helper()
		if log, w := h.Find("id:open-log").Frame.Size.Width, h.Find(other).Frame.Size.Width; log != w {
			t.Errorf("the log's button is %v wide and %s %v", log, other, w)
		}
	}
	sameWidth("id:cancel")
	choice = 1
	h.Press("id:cancel")
	h.says("id:status", "Cancelled")
	h.gone("id:cancel")
	h.wait("id:again")
	sameWidth("id:again")
	h.Back()
	h.wait("text:Cancelled · #4 ·")
}

// TestCancelOutlastsAnOlderAnswer holds the answer to an earlier request until the build is cancelled. It must not bring the old state back.
func TestCancelOutlastsAnOlderAnswer(t *testing.T) {
	h := start(t, setup{})
	h.openBuild("4")
	h.wait("id:cancel")
	asked, release, answered := make(chan struct{}, 1), make(chan struct{}), make(chan struct{}, 1)
	h.net.set(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/builds/b4") {
			return nil, nil
		}
		resp, err := h.net.next.RoundTrip(r)
		select {
		case asked <- struct{}{}:
		default:
		}
		<-release
		select {
		case answered <- struct{}{}:
		default:
		}
		return resp, err
	})
	h.Advance(detailEvery)
	<-asked
	h.OnAlert = func(core.AlertConfig) int { return 1 }
	h.Press("id:cancel")
	h.says("id:status", "Cancelled")
	close(release)
	<-answered
	for range 20 {
		time.Sleep(5 * time.Millisecond)
		h.Advance(time.Millisecond)
		if text := h.Find("id:status").Text; text != "Cancelled" {
			t.Fatalf("the build is %q again", text)
		}
	}
}

func TestCancelTooLate(t *testing.T) {
	h := start(t, setup{})
	h.openBuild("4")
	h.wait("id:cancel")
	h.OnAlert = func(core.AlertConfig) int { return 1 }
	h.cloud.UpdateBuild("b4", func(b *cloudapi.BuildDetail) { b.Status = cloudapi.BuildSucceeded })
	h.Press("id:cancel")
	h.wait("id:problem >> text:already ended")
	h.says("id:status", "Succeeded")
}

func TestBuildAgain(t *testing.T) {
	for name, test := range map[string]struct {
		choice int
		same   bool
	}{"the same commit": {0, true}, "the latest": {1, false}} {
		t.Run(name, func(t *testing.T) {
			h := start(t, setup{})
			h.openBuild("3")
			h.wait("id:again")
			var sent cloudapi.RetryBuild
			h.net.set(func(r *http.Request) (*http.Response, error) {
				if strings.HasSuffix(r.URL.Path, "/retry") {
					body, _ := io.ReadAll(r.Body)
					if err := json.Unmarshal(body, &sent); err != nil {
						return nil, err
					}
					r.Body = io.NopCloser(strings.NewReader(string(body)))
				}
				return nil, nil
			})
			h.OnAlert = func(core.AlertConfig) int { return test.choice }
			h.Press("id:again")
			h.wait("id:build-page >> text:Queued")
			if sent.SameCommit != test.same {
				t.Errorf("sent %+v", sent)
			}
			h.Back()
			h.wait("text:Queued · #5 ·")
		})
	}
}

// TestBuildAgainOnce repeats a build whose answer was lost. The second press must not start a second build.
func TestBuildAgainOnce(t *testing.T) {
	h := start(t, setup{})
	h.openBuild("3")
	h.wait("id:again")
	h.OnAlert = func(core.AlertConfig) int { return 0 }
	h.net.lose("/retry", true)
	h.Press("id:again")
	h.wait("id:problem >> text:may still have been made")
	h.net.set(nil)
	h.Press("id:again")
	h.wait("id:build-page >> text:Queued")
	h.Back()
	h.wait("text:· #5 ·")
	if h.Exists("text:· #6 ·") {
		t.Error("a second build was started")
	}
}

func TestRefusalsInTheAppsWords(t *testing.T) {
	h := start(t, setup{})
	h.openBuild("3")
	h.wait("id:again")
	h.OnAlert = func(core.AlertConfig) int { return 0 }
	h.net.refuse("/retry", http.StatusPaymentRequired, cloudapi.CodeCreditsExhausted, "")
	h.Press("id:again")
	h.wait("id:problem >> text:The workspace has no credits left.")
	if h.Exists("text:$49") || h.Exists("text:Upgrade") {
		t.Error("the app repeats what the server says about plans")
	}
}

func TestBuildOffline(t *testing.T) {
	h := start(t, setup{})
	h.openBuild("4")
	h.wait("id:cancel")
	h.online(false)
	h.wait("id:build-page >> id:stale")
	if h.Enabled("id:cancel") {
		t.Error("a build can be cancelled without a connection")
	}
	h.cloud.UpdateBuild("b4", func(b *cloudapi.BuildDetail) { b.Status = cloudapi.BuildSucceeded })
	h.online(true)
	h.says("id:status", "Succeeded")
	h.gone("id:stale")
}

func TestBuildFollowsUntilTheEnd(t *testing.T) {
	h := start(t, setup{})
	h.openBuild("4")
	h.says("id:status", "Running")
	h.cloud.UpdateBuild("b4", func(b *cloudapi.BuildDetail) { b.Status, b.FinishedAt = cloudapi.BuildSucceeded, new(today) })
	h.Advance(detailEvery)
	h.says("id:status", "Succeeded")
	h.wait("id:credits")
}

func TestBuildGone(t *testing.T) {
	h := start(t, setup{})
	h.wait("text:· #4 ·")
	h.net.refuse("/builds/b4", http.StatusNotFound, cloudapi.CodeNotFound, "")
	h.openBuild("4")
	h.wait("id:stale >> text:It no longer exists")
}

func TestPackagesOnIOS(t *testing.T) {
	h := start(t, setup{os: core.OSIOS})
	h.openBuild("2")
	h.wait("text:Notes-1.0-arm64.apk")
	if h.Exists("text:Install") {
		t.Error("an iPhone offers to install an Android package")
	}
	id := h.packageID(0)
	h.Press("id:web-" + id)
	h.until("the browser opens", func() bool { return len(h.OpenedURLs) == 1 })
	if h.OpenedURLs[0] != defaultServer+"/builds/b2" {
		t.Errorf("opened %s", h.OpenedURLs[0])
	}
}

// packageID is the id of a package of the build that has some.
func (h *harness) packageID(i int) string {
	h.t.Helper()
	client := cloudapi.New(defaultServer, cloudapi.Options{Token: h.cloud.Token(cloudapi.AppScopes...), Transport: h.cloud.Transport()})
	b, err := client.Build(h.t.Context(), "b2")
	if err != nil {
		h.t.Fatal(err)
	}
	return b.Packages[i].ID
}

func TestInstallOnAndroid(t *testing.T) {
	h := start(t, setup{os: core.OSAndroid})
	h.openBuild("2")
	id := h.packageID(0)
	h.wait("text:expired")
	if h.Enabled("id:install-" + h.packageID(1)) {
		t.Error("an expired package can be installed")
	}

	// The system's setting comes first, and the app goes on when the user returns.
	h.Press("id:install-" + id)
	h.wait("id:install-ask")
	h.Press("id:install-allow")
	h.until("the setting opens", func() bool { return h.InstallSettings == 1 })
	away := h.setup.environment()
	away.Lifecycle = core.LifecycleBackground
	h.SetEnvironment(away)
	h.InstallAllowed = true
	h.SetEnvironment(h.setup.environment())
	h.wait("id:install-opened")

	if len(h.Installs) != 1 {
		t.Fatalf("%d packages handed to the installer", len(h.Installs))
	}
	data, err := os.ReadFile(h.Installs[0].Path)
	if err != nil || string(data) != strings.Repeat("package ", 4000) {
		t.Errorf("the installer got %d other bytes: %v", len(data), err)
	}
	for _, r := range h.net.requests {
		if strings.HasPrefix(r.URL.Path, "/files/") && r.Header.Get("Authorization") != "" {
			t.Error("the token went to the package store")
		}
	}
}

func TestInstallRefusesOtherBytes(t *testing.T) {
	h := start(t, setup{os: core.OSAndroid})
	h.InstallAllowed = true
	h.openBuild("2")
	id := h.packageID(0)
	client := cloudapi.New(defaultServer, cloudapi.Options{Token: h.cloud.Token(cloudapi.AppScopes...), Transport: h.cloud.Transport()})
	b, err := client.Build(t.Context(), "b2")
	if err != nil {
		t.Fatal(err)
	}
	h.cloud.ReplaceFile(b.Packages[0], []byte(strings.Repeat("PACKAGE ", 4000)))
	h.Press("id:install-" + id)
	h.wait("id:install-failed >> text:does not match its checksum")
	if len(h.Installs) != 0 {
		t.Fatal("the installer got a package with a wrong checksum")
	}
	h.cloud.ReplaceFile(b.Packages[0], []byte(strings.Repeat("package ", 4000)))
	h.Press("id:install-retry")
	h.wait("id:install-opened")
}

func TestInstallCancel(t *testing.T) {
	h := start(t, setup{os: core.OSAndroid})
	h.InstallAllowed = true
	h.openBuild("2")
	id := h.packageID(0)
	h.net.set(func(r *http.Request) (*http.Response, error) {
		if strings.HasPrefix(r.URL.Path, "/files/") {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		return nil, nil
	})
	h.Press("id:install-" + id)
	h.wait("id:install-progress")
	h.Press("id:install-cancel")
	h.gone("id:install-progress")
	if h.Exists("id:install-failed") || len(h.Installs) != 0 {
		t.Error("a cancelled download went on")
	}
	if !h.Enabled("id:install-" + id) {
		t.Error("the package cannot be installed again")
	}
}

func TestStorePackageIsNotInstalled(t *testing.T) {
	cloud := team()
	pkg := cloud.NewPackage("Notes-1.1.apk", []byte("store"), today.Add(24*time.Hour))
	cloud.AddBuild(cloudapi.BuildDetail{Build: cloudapi.Build{ID: "b5", Number: 5, Workspace: "w1", Repository: "acme/notes", Ref: "main", Target: "android_arm64", Channel: cloudapi.ChannelStore, Status: cloudapi.BuildSucceeded, CreatedBy: "ada", CreatedAt: today}, Packages: []cloudapi.Package{pkg}})
	h := start(t, setup{os: core.OSAndroid, cloud: cloud})
	h.openBuild("5")
	h.wait("id:web-" + pkg.ID)
	h.wait("text:Android, app store")
	if h.Exists("id:install-" + pkg.ID) {
		t.Error("a package for a store can be installed")
	}
}
