package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

// savedAccount is what the secure store holds.
func (h *harness) savedAccount() (string, bool) {
	for item, text := range h.Secrets.Items() {
		if item.Account == accountSecret {
			return text, true
		}
	}
	return "", false
}

func TestSignInThroughTheBrowser(t *testing.T) {
	for _, os := range []core.OS{core.OSIOS, core.OSAndroid} {
		h := start(t, setup{os: os, signedOut: true})
		h.AuthAnswer = func(s nsgotest.AuthSession) (string, error) {
			if u, err := url.Parse(s.URL); err != nil || u.Host != "cloud.nsgo.dev" || u.Path != cloudapi.AuthorizePath {
				t.Errorf("the browser opened %s", s.URL)
			}
			return h.cloud.Authorize(s.URL)
		}
		h.Press("id:sign-in")
		h.wait(`text:/ #4$/`)
		for _, key := range h.Storage().Keys() {
			if value, _ := h.Storage().GetItem(key); strings.Contains(value, "sandbox-token") {
				t.Errorf("the token is in the storage under %q", key)
			}
		}
	}
}

func TestSignInProblems(t *testing.T) {
	for name, test := range map[string]struct {
		callback string
		err      error
		says     string
	}{
		"cancelled":     {err: core.AuthCancelled},
		"timed out":     {err: core.AuthTimeout, says: "took too long"},
		"no browser":    {err: core.AuthUnavailable, says: "did not work"},
		"declined":      {callback: "error=access_denied", says: "declined"},
		"another state": {callback: "code=x&state=other", says: "did not work"},
	} {
		t.Run(name, func(t *testing.T) {
			h := start(t, setup{signedOut: true})
			h.AuthAnswer = func(s nsgotest.AuthSession) (string, error) {
				u, _ := url.Parse(s.URL)
				callback := s.Redirect + "?" + test.callback
				if !strings.Contains(callback, "state=") {
					callback += "&state=" + url.QueryEscape(u.Query().Get("state"))
				}
				return callback, test.err
			}
			h.Press("id:sign-in")
			if test.says == "" {
				h.until("the page is as before", func() bool { return len(h.AuthSessions) == 1 && h.Exists("id:sign-in") })
				if h.Exists("id:sign-in-problem") {
					t.Error("closing the browser is not a problem to report")
				}
				return
			}
			h.wait("text:" + test.says)
			h.wait("id:sign-in")
		})
	}
}

func TestSignInCancelButton(t *testing.T) {
	h := start(t, setup{signedOut: true})
	h.net.set(func(r *http.Request) (*http.Response, error) { <-r.Context().Done(); return nil, r.Context().Err() })
	h.Press("id:sign-in")
	h.says("id:sign-in-step", "Signing in")
	h.Press("id:sign-in-cancel")
	h.wait("id:sign-in")
	if h.Exists("id:sign-in-problem") || len(h.AuthSessions) != 0 {
		t.Error("a cancelled sign-in went on")
	}
}

// TestSignInCancelInTheBrowser leaves the browser open and cancels in the app, which must close it.
func TestSignInCancelInTheBrowser(t *testing.T) {
	h := start(t, setup{signedOut: true})
	h.Press("id:sign-in")
	h.says("id:sign-in-step", "Finish in the browser")
	h.until("the browser opens", func() bool { return len(h.AuthSessions) == 1 && h.AuthSessions[0].URL != "" })
	h.Press("id:sign-in-cancel")
	h.wait("id:sign-in")
	if !h.AuthSessions[0].Cancelled {
		t.Error("the browser stays open")
	}
	if h.Exists("id:sign-in-problem") {
		t.Error("cancelling is not a problem to report")
	}
}

func TestServerProblems(t *testing.T) {
	h := start(t, setup{signedOut: true})
	h.net.set(lost)
	h.Press("id:sign-in")
	h.wait("text:cannot be reached")
	h.net.set(func(r *http.Request) (*http.Response, error) {
		return response(r, http.StatusOK, "<html>Welcome to the hotel</html>"), nil
	})
	h.Press("id:sign-in")
	h.wait("text:cannot be reached")
	h.net.set(func(r *http.Request) (*http.Response, error) {
		return response(r, http.StatusNotFound, "<html>404</html>"), nil
	})
	h.Press("id:sign-in")
	h.wait("text:No NSGo Cloud server answers")
	if len(h.AuthSessions) != 0 {
		t.Error("the browser opened for a server that does not answer")
	}
}

func TestOutdatedBeforeSignIn(t *testing.T) {
	h := start(t, setup{signedOut: true})
	h.cloud.Meta.MinimumClients = map[string]string{"ios": "99.0.0"}
	h.Press("id:sign-in")
	h.wait("id:outdated")
	h.Press("id:outdated-back")
	h.wait("id:sign-in")
}

func TestServerAddress(t *testing.T) {
	h := start(t, setup{signedOut: true})
	h.Press("id:server")
	h.wait("id:server-page")
	h.Clear("id:server-address")
	h.Type("id:server-address", "http://builds.example.com")
	h.Press("id:server-save")
	h.wait("text:starts with https")
	h.Clear("id:server-address")
	h.Type("id:server-address", "not a server")
	h.Press("id:server-save")
	h.wait("text:Enter the address of a server")
	h.Clear("id:server-address")
	h.Type("id:server-address", "Builds.example.com/")
	h.Press("id:server-save")
	h.gone("id:server-page")
	h.says("id:server", "builds.example.com")
	h.AuthAnswer = func(s nsgotest.AuthSession) (string, error) {
		if !strings.HasPrefix(s.URL, "https://builds.example.com/") {
			t.Errorf("the browser opened %s", s.URL)
		}
		return "", core.AuthCancelled
	}
	h.Press("id:sign-in")
	h.until("the browser opened", func() bool { return len(h.AuthSessions) == 1 })
	h.wait("id:sign-in")
	h.Press("id:server")
	h.wait("id:server-page")
	h.Press("id:server-default")
	h.gone("id:server-page")
	h.says("id:server", "cloud.nsgo.dev")
}

func TestLocalServerAsksForTheNetwork(t *testing.T) {
	h := start(t, setup{signedOut: true, storage: map[string]string{"server": persisted("http://192.168.1.5:8080")}})
	h.PermissionAnswers = map[core.Permission]core.PermissionStatus{core.PermissionLocalNetwork: core.PermissionDenied}
	h.Press("id:sign-in")
	h.wait("text:Allow access to the local network")
	if n := h.net.count(http.MethodGet, "/meta"); n != 0 {
		t.Errorf("%d requests without the permission", n)
	}
}

func TestPairWithTypedCode(t *testing.T) {
	h := start(t, setup{signedOut: true})
	h.Press("id:pair")
	h.wait("id:pair-page")
	if h.Exists("id:scan") {
		t.Error("a device without a camera offers to scan")
	}
	h.Type("id:pair-code", "PAIR-wrong")
	h.Press("id:pair-submit")
	h.wait("text:expired or was already used")
	h.Clear("id:pair-code")
	// People write a code as they like.
	h.Type("id:pair-code", strings.ToLower(strings.ReplaceAll(h.cloud.PairingCode(), "-", " ")))
	h.Press("id:pair-submit")
	h.wait("id:builds-page")
}

// TestPairWithLongServerName has a server whose name is a word wider than the window.
func TestPairWithLongServerName(t *testing.T) {
	const name = "continuous-integration.internal-builds.engineering.example.com"
	h := start(t, setup{signedOut: true, size: core.Size{Width: 375, Height: 667}, scale: 2, storage: map[string]string{"server": persisted("https://" + name)}})
	h.Press("id:pair")
	h.wait("id:pair-page")
	h.Advance(400 * time.Millisecond)
	found := false
	var look func(n *nsgotest.LayoutNode)
	look = func(n *nsgotest.LayoutNode) {
		if n.View.Kind == nsgotest.KindText && strings.Contains(n.View.Text, name) && !n.Hidden {
			found = true
			if left, right := n.Frame.Origin.X, n.Frame.Origin.X+n.Frame.Size.Width; left < 0 || right > 375 {
				t.Errorf("%q goes from %v to %v", n.View.Text, left, right)
			}
		}
		for _, child := range n.Children {
			look(child)
		}
	}
	look(h.LayoutTree())
	if !found {
		t.Error("the page does not name the server")
	}
}

func TestPairByScanning(t *testing.T) {
	h := start(t, setup{signedOut: true, camera: true})
	h.Press("id:pair")
	h.wait("id:scan")
	scan := func(text string) {
		h.ScanCode = func(nsgotest.CodeScan) (*core.ScannedCode, error) { return &core.ScannedCode{Text: text}, nil }
		h.Press("id:scan")
	}
	h.ScanCode = func(nsgotest.CodeScan) (*core.ScannedCode, error) { return nil, errors.New("no permission") }
	h.Press("id:scan")
	h.wait("text:camera could not be used")
	scan("WIFI:S:home;;")
	h.wait("text:not a code of NSGo Cloud")

	// A code of a server the user did not choose asks first.
	other := cloudapi.PairingURL("https://evil.example", h.cloud.PairingCode())
	asked := ""
	h.OnAlert = func(a core.AlertConfig) int { asked = a.Title; return 0 }
	scan(other)
	h.until("the app asks", func() bool { return asked != "" })
	if !strings.Contains(asked, "evil.example") || h.net.count(http.MethodPost, "/auth/pair") != 0 {
		t.Errorf("asked %q, %d codes sent", asked, h.net.count(http.MethodPost, "/auth/pair"))
	}
	h.OnAlert = func(core.AlertConfig) int { return 1 }
	scan(other)
	h.wait("id:builds-page")
	var saved account
	text, _ := h.savedAccount()
	if err := json.Unmarshal([]byte(text), &saved); err != nil || saved.Server != "https://evil.example" {
		t.Errorf("the account belongs to %q: %v", saved.Server, err)
	}
}

func TestSessionOfTheLastRun(t *testing.T) {
	h := start(t, setup{})
	h.wait(`text:/ #4$/`)
	if len(h.AuthSessions) != 0 {
		t.Error("the browser opened again")
	}
}

func TestSecretsThatFail(t *testing.T) {
	h := start(t, setup{signedOut: true})
	h.AuthAnswer = func(s nsgotest.AuthSession) (string, error) { return h.cloud.Authorize(s.URL) }
	h.Secrets.Fail(errors.New("locked"))
	h.Press("id:sign-in")
	h.until("the app says so", func() bool {
		return len(h.Alerts()) == 1 && strings.Contains(h.Alerts()[0].Title, "until you close the app")
	})
	h.Answer(-1)
	h.wait("id:builds-page")
}

// TestDemoHasWhatAnAccountHas goes through what store reviewers see of the app without an account.
func TestDemoHasWhatAnAccountHas(t *testing.T) {
	h := start(t, setup{signedOut: true, options: []nsgotest.Option{nsgotest.Push()}})
	h.Press("id:demo")
	h.openBuild("1286")
	h.Press("id:approve")
	h.Answer(1)
	h.wait("id:build-page >> text:Succeeded")
	if len(h.Notifications) != 0 {
		t.Errorf("without asking for them, the demo shows %+v", h.Notifications)
	}

	h.settings()
	h.Press("id:notify-ended")
	h.Press("id:notify-approval")
	h.until("someone asks for an approval", func() bool { return len(h.Notifications) == 1 })
	if n := h.Notifications[0]; n.Title != "weather · Waiting for approval" || n.Body != "iOS · v2.3.1" {
		t.Errorf("the phone shows %+v", n)
	}
	h.PressNotification(h.Notifications[0].ID)
	h.wait("id:build-page >> id:approve")
	h.Press("id:approve")
	h.Answer(1)
	h.until("its end is told", func() bool {
		return slices.ContainsFunc(h.Notifications, func(n core.Notification) bool { return n.Title == "weather · Succeeded" })
	})

	h.settings()
	h.Press("id:devices")
	h.wait("id:devices-page >> text:MacBook Pro")
	h.wait("id:devices-page >> text:Test phone")
	h.Back()
	h.Press("id:delete")
	h.wait("id:delete-account")
	if h.Exists("id:delete-export") || h.Exists("id:settings-web") {
		t.Error("the demo offers pages of a server")
	}
	h.Press("id:delete-account")
	h.Answer(1)
	h.wait("id:welcome")
	if len(h.net.requests) != 0 {
		t.Errorf("the demo sent %s", h.net.requests[0].URL)
	}
	if len(h.Notifications) != 0 {
		t.Errorf("the demo left %+v", h.Notifications)
	}
}

func TestDemoNeedsNoNetwork(t *testing.T) {
	h := start(t, setup{signedOut: true, offline: false, storage: map[string]string{}})
	h.Press("id:demo")
	h.wait(`text:/ #1284$/`)
	h.openBuild("1282")
	h.wait("text:Notes-1.8.2-arm64.apk")
	if h.Exists("id:share") || h.Exists("text:Open in browser") {
		t.Error("the demo offers pages of a server")
	}
	h.Back()
	h.newBuild()
	h.wait("id:start-build")
	h.Press("id:start-build")
	h.wait("id:build-page >> id:status")
	h.wait("text:Succeeded")
	h.tab(settingsTab)
	h.Press("id:sign-out")
	h.wait("id:welcome")
	if len(h.net.requests) != 0 {
		t.Errorf("the demo sent %s", h.net.requests[0].URL)
	}
	if _, ok := h.savedAccount(); ok {
		t.Error("the demo kept an account")
	}
	for _, key := range h.Storage().Keys() {
		if strings.HasPrefix(key, cachePrefix) {
			t.Errorf("the demo kept %q", key)
		}
	}
}
