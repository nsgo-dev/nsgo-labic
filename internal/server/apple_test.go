package server

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/buildhost"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
)

// Only the setting offers Macs of the platform. A registered Mac host does not.
func TestPagesSellMacsOnlyWhenTheyAreOn(t *testing.T) {
	const waiting = "mailto:support@example.com?subject=Waiting%20list%20for%20Apple%20targets"
	sells := map[string]string{
		"/": "Apple targets need a paid plan", "/pricing": "Mac minutes that buys", "/builds": "cost more credits per minute",
	}
	for _, mode := range []string{config.AppleOff, config.AppleWaitlist, config.AppleOn} {
		h := closedHarness(t, func(cfg *config.Config) { cfg.Builds.Apple = mode })
		b := &buildHarness{harness: h, clock: h.app.now()}
		_, token := b.platformHost(t)
		b.mustSync(t, token, buildhost.SyncRequest{Slots: 1})
		alice, _, _ := h.signIn(t, "alice", 1)
		user, err := h.store.UserByLogin(t.Context(), "alice")
		if err != nil {
			t.Fatal(err)
		}
		personal, err := h.store.PersonalWorkspace(t.Context(), user.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.store.SetWorkspacePlan(t.Context(), personal.ID, "starter"); err != nil {
			t.Fatal(err)
		}
		for _, page := range []string{"/", "/pricing", "/billing", "/builds"} {
			reader := alice
			if page == "/" || page == "/pricing" {
				reader = h
			}
			resp, body := reader.get(t, page)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("%s %s = %d", mode, page, resp.StatusCode)
			}
			if words := sells[page]; words != "" && strings.Contains(body, words) != (mode == config.AppleOn) {
				t.Errorf("%s %s: wrong about %q", mode, page, words)
			}
			if strings.Contains(body, waiting) != (mode == config.AppleWaitlist) {
				t.Errorf("%s %s: wrong about the waiting list", mode, page)
			}
			if mode == config.AppleOff && reader == h && (strings.Contains(body, "macOS") || strings.Contains(body, "Apple") || strings.Contains(body, "Mac ")) {
				t.Errorf("%s %s names Apple targets", mode, page)
			}
		}
		if _, body := alice.get(t, "/builds"); strings.Contains(body, iosTarget) != (mode == config.AppleOn) {
			t.Errorf("%s: the form has the wrong targets", mode)
		}
		form := url.Values{"csrf": {alice.cookie(t, csrfCookie)}, "repository": {"101"}, "ref": {"main"}, "target": {"ios"}, "app_dir": {"."}}
		resp, body := alice.postFormBody(t, "/builds", form)
		want, says := http.StatusBadRequest, "No build machines for that target are available."
		switch mode {
		case config.AppleWaitlist:
			says = "Apple targets have a waiting list. To join it, write to support@example.com."
		case config.AppleOn:
			want, says = http.StatusSeeOther, ""
		}
		if resp.StatusCode != want || !strings.Contains(body, says) {
			t.Errorf("%s: an iOS build = %d, want %d with %q", mode, resp.StatusCode, want, says)
		}
	}
}

// A customer's own Macs are not the platform's to close.
func TestOwnMacsBuildDuringTheWaitlist(t *testing.T) {
	h := buildHarnessWith(t, "", "enterprise", func(b *config.Builds) { b.Apple = config.AppleWaitlist })
	if resp := h.postForm(t, "/workspace/hosts", url.Values{"csrf": {h.cookie(t, csrfCookie)}, "name": {"office-mac"}, "os": {"macos"}}); resp.StatusCode != http.StatusOK {
		t.Fatalf("add a host = %d", resp.StatusCode)
	}
	if resp := h.postForm(t, "/builds", h.form(t, url.Values{"target": {"ios"}})); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("a build on the platform = %d", resp.StatusCode)
	}
	if build := h.startTarget(t, url.Values{"target": {"ios"}, "pool": {"self"}}); build.Target != "ios" {
		t.Fatalf("build = %+v", build)
	}
}
