package server

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
)

var testTag = regexp.MustCompile(`<[^>]*>`)

// readable is the text of a page: without its tags, and with one space for any other.
func readable(body string) string {
	body = strings.ReplaceAll(strings.ReplaceAll(body, "</span><wbr><span", "</span><span"), "<wbr>", "")
	body = regexp.MustCompile(`</?span[^>]*>`).ReplaceAllString(body, "")
	return strings.Join(strings.Fields(html.UnescapeString(testTag.ReplaceAllString(body, " "))), " ")
}

func TestOperatorPagesAnswerWithNothingYet(t *testing.T) {
	h := repoHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	for path, want := range map[string]string{
		"/agents": "No agents yet.", "/groups": "No groups yet.", "/queue": "No pending jobs.", "/jobs": "No jobs yet.", "/runners": "No runners yet.", "/runners?q=pine": "No runners match.",
	} {
		resp, body := h.get(t, path)
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, want) {
			t.Errorf("%s = %d, or it does not say %q", path, resp.StatusCode, want)
		}
		page, _, _ := strings.Cut(path, "?")
		if !strings.Contains(body, `href="`+page+`" aria-current="page"`) || strings.Count(body, "<h1") != 1 {
			t.Errorf("%s is not the current page of the side bar, or has more than one title", path)
		}
	}
}

func TestOperatorPagesNeedASignIn(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	for _, path := range []string{"/dashboard", "/agents", "/groups", "/queue", "/jobs", "/runners", "/cloud", "/events"} {
		if resp, _ := h.get(t, path); resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/login" {
			t.Errorf("%s = %d to %q", path, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
}

// A refused form comes back with what was typed, and says at the field what is wrong.
func TestRefusedOperatorFormsKeepTheirValues(t *testing.T) {
	h := gcpHarness(t)
	csrf := h.cookie(t, csrfCookie)
	post := func(path string, form url.Values, want ...string) string {
		t.Helper()
		form.Set("csrf", csrf)
		resp, body := h.postFormBody(t, path, form)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s = %d", path, resp.StatusCode)
		}
		for _, text := range append(want, `aria-invalid="true"`) {
			if !strings.Contains(body, text) {
				t.Errorf("%s is missing %q", path, text)
			}
		}
		return body
	}
	post("/agent-groups", url.Values{"name": {"no/slashes"}}, `value="no/slashes"`, "<h1>Groups</h1>")
	if resp, _ := h.postFormBody(t, "/agent-groups", url.Values{"csrf": {csrf}, "name": {"builders"}}); resp.Header.Get("Location") != "/groups" {
		t.Fatalf("a new group leads to %q", resp.Header.Get("Location"))
	}
	key := `{"type":"service_account","private_key":"do-not-show"}`
	body := post("/cloud/gcp", url.Values{"name": {"asia"}, "project": {"demo-asia"}, "zone": {"asia-east1-b"}, "machine_type": {"e2-small"}, "image": {"labic-runner"}, "credentials": {key}}, `value="demo-asia"`, `value="labic-runner"`, "Image must look like")
	if strings.Contains(body, "do-not-show") {
		t.Error("the refused form shows the key")
	}
}

// Links to the parts that left the overview still find them.
func TestOldAnchorsLeadToTheNewPages(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	_, script := h.get(t, "/static/anchors.js")
	for _, want := range []string{`"#groups": "/groups"`, `"#audit": "/events"`, `"#ignored": "/jobs#ignored"`, `"#triggers": "/triggers"`} {
		if !strings.Contains(script, want) {
			t.Errorf("anchors.js is missing %s", want)
		}
	}
}

// The runners that need a person or run now come before those that have ended, and newer ones before older.
func TestRunnersThatMatterComeFirst(t *testing.T) {
	h := repoHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	ctx := context.Background()
	agent := h.enrollPoolAgent(t, []string{"linux"}, 4)
	for _, runner := range [][2]string{{"a-stopped", "stopped"}, {"b-stopped", "stopped"}, {"c-running", "started"}, {"d-failed", "failed"}} {
		if err := h.store.UpsertAgentRunner(ctx, agent.AgentID, runner[0], "alice/app", "linux", runner[1]); err != nil {
			t.Fatal(err)
		}
	}
	_, body := h.get(t, "/runners")
	last := -1
	for _, name := range []string{"d-failed", "c-running", "b-stopped", "a-stopped"} {
		at := strings.Index(body, name)
		if at <= last {
			t.Fatalf("%s is missing or not in its place", name)
		}
		last = at
	}
}
