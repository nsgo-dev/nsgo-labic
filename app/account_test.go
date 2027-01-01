package main

import (
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/cloudapi/sandbox"
)

const (
	releasesTab = 2
	settingsTab = 3
)

func (h *harness) openUsage() {
	h.tab(settingsTab)
	h.wait("id:open-usage")
	h.Press("id:open-usage")
	h.wait("id:usage-page")
}

func TestUsage(t *testing.T) {
	h := start(t, setup{})
	h.wait(`text:/ #4$/`)
	h.openUsage()
	h.says("id:used-credits", "268 / 600")
	h.says("id:left-credits", "302")
	h.says("id:used-builds", "41 / 150")
	h.wait("id:plan >> text:Starter")
	h.wait("id:resets >> text:Jan 1, 2027")
	h.noPrices()
}

// noPrices looks for money and offers on the screen, which a store does not allow without its own purchases.
func (h *harness) noPrices() {
	h.t.Helper()
	price := regexp.MustCompile(`(?i)[$€£¥]|\busd\b|upgrade|subscribe|buy|价格|升级|购买|订阅`)
	for _, v := range h.Query("text:/./") {
		if price.MatchString(v.Text) {
			h.t.Errorf("the page says %q", v.Text)
		}
	}
}

// TestUsageStaysCurrent looks at the usage again after a build started, and waits on the page for it to end.
func TestUsageStaysCurrent(t *testing.T) {
	h := start(t, setup{})
	use := func(credits, reserved int64) {
		h.cloud.UpdateWorkspace("w1", func(w *cloudapi.Workspace) { w.Usage.Credits, w.Usage.Reserved = credits, reserved })
	}
	h.wait(`text:/ #4$/`)
	h.openUsage()
	h.says("id:used-credits", "268 / 600")
	h.tab(0)
	use(270, 15)
	h.tab(settingsTab)
	h.wait("id:usage-page")
	h.says("id:used-credits", "270 / 600")
	h.says("id:left-credits", "315")
	use(273, 0)
	h.Advance(listEvery)
	h.says("id:used-credits", "273 / 600")
	h.says("id:left-credits", "327")
}

func TestUsageWithoutLimits(t *testing.T) {
	h := start(t, setup{})
	h.cloud.UpdateWorkspace("w1", func(w *cloudapi.Workspace) {
		w.Suspended, w.Usage = "payment", cloudapi.Usage{Builds: 1200, Credits: 34567, Balance: 250, ResetsAt: today}
	})
	h.wait(`text:/ #4$/`)
	h.openUsage()
	h.PullToRefresh("id:usage-page-scroll")
	h.wait("id:usage-suspended")
	h.says("id:used-credits", "34,567")
	h.wait("id:balance >> text:250")
	if h.Exists("id:left-credits") || h.Exists("id:reserved") {
		t.Error("a workspace without a limit shows what is left of it")
	}
	h.noPrices()
}

func TestLanguage(t *testing.T) {
	h := start(t, setup{})
	h.wait(`text:/ #4$/`)
	h.tab(settingsTab)
	h.choose("id:language", "简体中文")
	h.wait("id:settings-page >> text:外观")
	h.tab(0)
	h.listed("4", "运行中")
	h.tab(settingsTab)
	h.choose("id:language", "English")
	h.wait("id:settings-page >> text:Appearance")

	later := start(t, setup{storage: map[string]string{"language": persisted("zh-Hans")}})
	later.listed("4", "运行中")
}

func TestAppearance(t *testing.T) {
	h := start(t, setup{})
	h.wait(`text:/ #4$/`)
	h.tab(settingsTab)
	h.choose("id:appearance", "Dark")
	h.until("the app is dark", func() bool { return h.Appearance == core.AppearanceDark })

	later := start(t, setup{storage: map[string]string{"appearance": persisted("dark")}})
	later.until("the app starts dark", func() bool { return later.Appearance == core.AppearanceDark })
}

func TestSignOutErasesEverything(t *testing.T) {
	h := start(t, setup{})
	h.wait(`text:/ #4$/`)
	h.tab(settingsTab)
	h.Press("id:sign-out")
	h.Answer(0)
	h.wait("id:settings-page")
	h.Press("id:sign-out")
	h.Answer(1)
	h.wait("id:welcome")
	h.until("the token is gone", func() bool { _, ok := h.savedAccount(); return !ok })
	for _, key := range h.Storage().Keys() {
		if strings.HasPrefix(key, cachePrefix) {
			t.Errorf("%q is still stored", key)
		}
	}
	h.until("the server ended the session", func() bool { return h.net.count(http.MethodDelete, "/tokens/current") == 1 })
}

func TestSignOutWithoutAConnection(t *testing.T) {
	h := start(t, setup{})
	h.wait(`text:/ #4$/`)
	h.online(false)
	h.tab(settingsTab)
	h.Press("id:sign-out")
	h.Answer(1)
	h.wait("id:welcome")
	h.until("the token is gone", func() bool { _, ok := h.savedAccount(); return !ok })
}

func TestDeleteAccount(t *testing.T) {
	h := start(t, setup{})
	h.wait(`text:/ #4$/`)
	h.tab(settingsTab)
	h.Press("id:delete")
	h.wait("id:delete-page")
	h.Press("id:delete-account")
	h.Answer(0)
	if h.net.count(http.MethodDelete, "/me") != 0 {
		t.Fatal("the account was deleted without a yes")
	}

	// Refusals stay on the page and say what to do.
	for _, c := range []struct {
		code          cloudapi.Code
		details, says string
	}{
		{cloudapi.CodeLastOwner, `,"details":[{"id":"7","name":"acme"},{"id":"8","name":"tools"}]`, "only owner of acme, tools"},
		{cloudapi.CodeSubscriptionActive, "", "still has a subscription"},
		{cloudapi.CodeAccountInUse, "", "still has agents"},
	} {
		h.net.set(func(r *http.Request) (*http.Response, error) {
			if r.Method != http.MethodDelete {
				return nil, nil
			}
			return response(r, http.StatusConflict, `{"error":{"code":"`+string(c.code)+`","message":"no"`+c.details+`}}`), nil
		})
		h.Press("id:delete-account")
		h.Answer(1)
		h.wait("id:delete-problem >> text:" + c.says)
	}

	h.net.set(nil)
	h.Press("id:delete-account")
	h.Answer(1)
	h.accountGone()
}

// accountGone waits until the app left a deleted account and kept nothing of it.
func (h *harness) accountGone() {
	h.t.Helper()
	h.wait("id:welcome")
	h.until("the token is gone", func() bool { _, ok := h.savedAccount(); return !ok })
	if h.Exists("id:sign-in-problem") {
		h.t.Error("the app says that the sign-in ended")
	}
	for _, key := range h.Storage().Keys() {
		if strings.HasPrefix(key, cachePrefix) {
			h.t.Errorf("%q is still stored", key)
		}
	}
}

// TestDeleteAccountWithoutAnAnswer loses the answers to a deletion that the server carried out. The session that ended with it tells that the account is gone.
func TestDeleteAccountWithoutAnAnswer(t *testing.T) {
	h := start(t, setup{})
	h.wait(`text:/ #4$/`)
	h.tab(settingsTab)
	h.Press("id:delete")
	h.wait("id:delete-page")
	h.net.lose("/me", true)
	h.Press("id:delete-account")
	h.Answer(1)
	h.wait("id:delete-problem")
	h.net.set(nil)
	h.Press("id:delete-account")
	h.Answer(1)
	h.accountGone()
}

func TestDevices(t *testing.T) {
	h := start(t, setup{})
	other := h.cloud.Token(cloudapi.AppScopes...)
	client := cloudapi.New(defaultServer, cloudapi.Options{Token: other, Transport: h.cloud.Transport()})
	h.wait(`text:/ #4$/`)
	h.tab(settingsTab)
	h.Press("id:devices")
	h.wait("text:This device")
	all, err := client.Tokens(t.Context())
	if err != nil || len(all.Items) != 2 {
		t.Fatalf("%d sign-ins: %v", len(all.Items), err)
	}
	for _, token := range all.Items {
		if token.Current {
			h.Press("id:end-" + token.ID)
			h.Answer(1)
			h.gone("id:device-" + token.ID)
		}
	}
	if _, err := client.Me(t.Context()); cloudapi.CodeOf(err) != cloudapi.CodeUnauthenticated {
		t.Errorf("the other sign-in still works: %v", err)
	}
	h.wait("text:This device")
}

// TestSessionEnds ends the session on the server while a build shows. The next sign-in shows that build again.
func TestSessionEnds(t *testing.T) {
	h := start(t, setup{})
	h.openBuild("4")
	h.cloud.EndTokens()
	h.Advance(detailEvery)
	h.wait("id:sign-in-problem >> text:Your sign-in ended")
	h.until("the token is gone", func() bool { _, ok := h.savedAccount(); return !ok })
	h.AuthAnswer = func(s nsgotest.AuthSession) (string, error) { return h.cloud.Authorize(s.URL) }
	h.Press("id:sign-in")
	h.wait("id:build-page")
	h.says("id:status", "Running")
}

// TestAnotherAccount signs in as someone else after a session ended. Nothing of the first account may show.
func TestAnotherAccount(t *testing.T) {
	h := start(t, setup{})
	h.openBuild("4")
	h.cloud.EndTokens()
	h.Advance(detailEvery)
	h.wait("id:sign-in-problem")
	bob := sandbox.New("bob")
	bob.User.ID = "2"
	bob.AddWorkspace(cloudapi.Workspace{WorkspaceRef: cloudapi.WorkspaceRef{ID: "w8", Name: "bob", Role: cloudapi.RoleOwner}}, []cloudapi.Repository{{ID: "r8", FullName: "bob/x"}}, nil)
	h.net.mu.Lock()
	h.net.next = bob.Transport()
	h.net.mu.Unlock()
	h.AuthAnswer = func(s nsgotest.AuthSession) (string, error) { return bob.Authorize(s.URL) }
	h.Press("id:sign-in")
	h.wait("id:no-builds")
	for _, key := range h.Storage().Keys() {
		if text, _ := h.Storage().GetItem(key); strings.HasPrefix(key, cachePrefix) && strings.Contains(text, "acme") {
			t.Errorf("%q still holds the first account", key)
		}
	}
}

// TestOutdated shows the builds of the last run when the server stops to serve this version.
func TestOutdated(t *testing.T) {
	h := start(t, setup{})
	h.listed("4", "Running")
	h.until("the builds are saved", func() bool { _, ok := h.Storage().GetItem(cachePrefix + "builds/w1"); return ok })
	h.cloud.Meta.MinimumClients = map[string]string{"ios": "99.0.0"}
	h.PullToRefresh("id:builds-page-scroll")
	h.wait("id:outdated")
	h.wait("id:saved-builds >> text:notes · Linux x64")
	if h.Exists("id:tab-bar") {
		t.Error("the rest of the app can still be used")
	}
	h.Press("id:sign-out")
	h.wait("id:welcome")
}

func TestUsageNearTheEnd(t *testing.T) {
	h := start(t, setup{})
	h.cloud.UpdateWorkspace("w1", func(w *cloudapi.Workspace) { w.Usage.Credits = 540 })
	h.wait(`text:/ #4$/`)
	h.openUsage()
	h.PullToRefresh("id:usage-page-scroll")
	h.wait("id:nearly-credits")
	h.wait("id:share-builds")
	if h.Exists("id:nearly-builds") {
		t.Error("a workspace with most of its builds left is warned")
	}
}
