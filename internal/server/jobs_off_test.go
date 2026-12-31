package server

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func TestServerWithoutJobs(t *testing.T) {
	h := closedHarness(t, nil)
	alice, _, _ := h.signIn(t, "alice", 1)
	for _, route := range []string{
		"GET /dashboard", "GET /runners", "GET /jobs/1", "GET /jobs/1/logs", "GET /install.sh", "GET /install.ps1", "GET /labic-agent/linux-amd64/labic-agent",
		"GET /labic-agent/linux-amd64/sha256", "POST /agent-tokens", "POST /agent-groups", "POST /agent-groups/targets", "POST /agent-groups/targets/1/delete", "POST /agents/1/revoke",
		"POST /agents/1/cleanup", "POST /agents/1/cloud/stop", "POST /agents/1/cloud/start", "POST /agents/1/group", "POST /agents/1/runners/x/cleanup", "GET /api/agents",
		"POST /api/v1/agent-enroll", "POST /api/v1/agents/metrics", "GET /api/v1/agents/stream", "POST /api/v1/agents/runners/prepare", "POST /api/v1/agents/runners/events",
		"POST /api/v1/agents/runners/jobs", "POST /api/v1/agents/runners/logs", "POST /api/v1/agents/runners/remove", "GET /cloud",
	} {
		method, path, _ := strings.Cut(route, " ")
		status := 0
		if method == http.MethodGet {
			resp, _ := alice.get(t, path)
			status = resp.StatusCode
		} else {
			status = alice.send(t, path, nil)
		}
		if status != http.StatusNotFound {
			t.Errorf("%s = %d", route, status)
		}
	}

	resp, _ := alice.get(t, "/install")
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("/install = %d", resp.StatusCode)
	}
	resp, _ = alice.get(t, "/setup?installation_id=10&state="+url.QueryEscape(stateFromLocation(t, resp)))
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/builds" {
		t.Fatalf("setup = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	for _, path := range []string{"/", "/login"} {
		if resp, _ := alice.get(t, path); resp.Header.Get("Location") != "/builds" {
			t.Errorf("%s leads to %q", path, resp.Header.Get("Location"))
		}
	}
	for _, path := range []string{"/builds", "/repositories", "/workspace", "/billing", "/docs/missing"} {
		_, body := alice.get(t, path)
		for _, gone := range []string{"/dashboard", "/runners", "unner registration", "Agents", "self-hosted jobs"} {
			if strings.Contains(body, gone) {
				t.Errorf("%s still has %q", path, gone)
			}
		}
		for _, want := range []string{`class="brand" href="/builds"`, `href="mailto:support@example.com"`, `href="https://example.com/terms"`, `href="https://example.com/privacy"`} {
			if !strings.Contains(body, want) {
				t.Errorf("%s lacks %s", path, want)
			}
		}
	}

	const event = `{"action":"queued","workflow_job":{"id":7,"labels":["self-hosted"]},"repository":{"id":101,"full_name":"acme/one"},"installation":{"id":10}}`
	if resp, _ := h.postWebhookBody(t, "workflow_job", "d-1", []byte(event)); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("workflow_job = %d", resp.StatusCode)
	}
	user, err := h.store.UserByLogin(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	if jobs, _, err := h.store.JobsPageByUser(context.Background(), user.ID, 10, 0); err != nil || len(jobs) != 0 {
		t.Fatalf("jobs = %+v, %v", jobs, err)
	}
}

// The builds page leads a new workspace to its first package.
func TestFirstSteps(t *testing.T) {
	h := closedHarness(t, nil)
	h.github.repos["alice-token"][10][0].Private = false
	installations := h.github.insts["alice-token"]
	delete(h.github.insts, "alice-token")
	h.app.launcher, h.app.background = &fakeLauncher{}, func(work func()) { work() }
	ctx := context.Background()
	alice, _, _ := h.signIn(t, "alice", 1)
	check := func(when string, want ...string) {
		t.Helper()
		_, body := alice.get(t, "/builds")
		for _, text := range want {
			if !strings.Contains(body, text) {
				t.Fatalf("%s: the page lacks %q\n%s", when, text, body)
			}
		}
	}
	check("signed in", `aria-current="step"><span class="n" aria-hidden="true">1</span><div><h2>Connect a repository</h2>`, `href="/install"`, "Install the GitHub App", `action="/repositories/refresh"`)
	h.github.insts["alice-token"] = installations
	if got := alice.send(t, "/repositories/refresh", nil); got != http.StatusSeeOther {
		t.Fatalf("refresh = %d", got)
	}
	check("connected", `id="first-steps"`, `aria-current="step"><span class="n" aria-hidden="true">2</span><div><h2>Start a build</h2>`, `href="/builds/new"`, `href="/repositories">Repositories</a>`)
	if got := alice.send(t, "/builds", url.Values{"repository": {"101"}, "ref": {"main"}, "target": {"linux_x64"}, "app_dir": {"."}}); got != http.StatusSeeOther {
		t.Fatalf("start = %d", got)
	}
	user, _ := h.store.UserByLogin(ctx, "alice")
	personal, _ := h.store.PersonalWorkspace(ctx, user.ID)
	builds, err := h.store.BuildsByWorkspace(ctx, personal.ID, store.BuildFilter{Limit: 1})
	if err != nil || len(builds) != 1 {
		t.Fatalf("builds = %+v, %v", builds, err)
	}
	id := apiID(builds[0].ID)
	check("building", `<a class="link" href="/builds/`+id+`">Build #`+id+`</a>`, `aria-current="step"><span class="n" aria-hidden="true">3</span><span>Download the packages`)
	h.app.endBuild(ctx, builds[0].ID, store.BuildFailed, "The app does not compile.")
	check("failed", `id="first-steps"`, `aria-current="step"><span class="n" aria-hidden="true">2</span><a class="link" href="/builds/`+id+`">Build #`+id+`</a> <span class="st st-failed">`)
	if _, body := alice.get(t, "/builds/"+id); !strings.Contains(body, `href="mailto:support@example.com?subject=Build%20%23`+id+`"`) {
		t.Fatalf("a failed build does not lead to support:\n%s", body)
	}
	if got := alice.send(t, "/builds/"+id+"/retry", nil); got != http.StatusSeeOther {
		t.Fatalf("retry = %d", got)
	}
	builds, err = h.store.BuildsByWorkspace(ctx, personal.ID, store.BuildFilter{Limit: 1})
	if err != nil || apiID(builds[0].ID) == id {
		t.Fatalf("second build = %+v, %v", builds, err)
	}
	h.app.endBuild(ctx, builds[0].ID, store.BuildSucceeded, "")
	if _, body := alice.get(t, "/builds"); strings.Contains(body, `id="first-steps"`) {
		t.Fatal("a workspace with a package still sees the first steps")
	}
}
