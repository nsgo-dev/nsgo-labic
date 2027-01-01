package server

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
)

// TestChooseRepositories installs the App as GitHub's page suggests it, on all repositories of an account: nothing is on until the person says so.
func TestChooseRepositories(t *testing.T) {
	h := closedHarness(t, nil)
	h.github.insts["alice-token"] = []githubclient.Installation{{ID: 10, AccountLogin: "acme", All: true}}
	h.github.repos["alice-token"] = map[int64][]githubclient.Repo{10: {{ID: 101, FullName: "acme/one"}, {ID: 102, FullName: "acme/two", Private: true}}}
	alice, _, _ := h.signIn(t, "alice", 1)

	resp, _ := alice.get(t, "/install")
	resp, _ = alice.get(t, "/setup?installation_id=10&state="+url.QueryEscape(stateFromLocation(t, resp)))
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/repositories" {
		t.Fatalf("setup = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	const note = "can read every repository of an account"
	_, body := alice.get(t, "/repositories")
	if strings.Count(body, `aria-checked="false"`) != 2 || strings.Contains(body, `aria-checked="true"`) || !strings.Contains(body, note) {
		t.Fatalf("repositories after the installation: %s", body)
	}
	if _, body := alice.get(t, "/builds"); !strings.Contains(body, "Choose repositories") || strings.Contains(body, "Install the GitHub App") {
		t.Fatalf("builds without a choice: %s", body)
	}
	if _, body := alice.get(t, "/builds/new"); strings.Contains(body, "acme/one") || !strings.Contains(body, "No active repository.") {
		t.Fatalf("new build without a choice: %s", body)
	}

	if status := alice.send(t, "/repositories/101/active", url.Values{"active": {"true"}}); status != http.StatusSeeOther {
		t.Fatalf("turn on = %d", status)
	}
	if _, body := alice.get(t, "/builds/new"); !strings.Contains(body, "acme/one") || strings.Contains(body, "acme/two") {
		t.Fatalf("new build after the choice: %s", body)
	}

	// Selecting repositories on GitHub is a choice as well.
	h.github.insts["alice-token"][0].All = false
	if status := alice.send(t, "/repositories/refresh", nil); status != http.StatusSeeOther {
		t.Fatalf("refresh = %d", status)
	}
	if _, body := alice.get(t, "/repositories"); strings.Count(body, `aria-checked="true"`) != 2 || strings.Contains(body, note) {
		t.Fatalf("repositories after the selection on GitHub: %s", body)
	}
}
