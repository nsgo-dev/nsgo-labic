package server

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func seedWorkspaceAgent(t *testing.T, h *harness, userID int64, name, source string) store.Agent {
	t.Helper()
	agent, err := h.store.CreateAgent(context.Background(), store.Agent{
		UserID: userID, Name: name, Source: source, OS: "linux", Arch: "amd64", MaxJobs: 4,
	}, hashToken(name+"-token"))
	if err != nil {
		t.Fatal(err)
	}
	return agent
}

func seedWorkspaceRunner(t *testing.T, h *harness, agentID int64, name, repo, labels, state string) {
	t.Helper()
	if err := h.store.UpsertAgentRunner(context.Background(), agentID, name, repo, labels, state); err != nil {
		t.Fatal(err)
	}
}

func statValue(t *testing.T, body, label string) string {
	t.Helper()
	pattern := regexp.MustCompile(`(?s)<p class="stat-label">` + regexp.QuoteMeta(label) + `</p>\s*<p class="stat-value">(\d+)</p>`)
	match := pattern.FindStringSubmatch(body)
	if match == nil {
		t.Fatalf("stat %q not found", label)
	}
	return match[1]
}

func TestWorkspacePagesRequireLogin(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	for _, path := range []string{"/runners", "/repositories"} {
		resp, _ := h.get(t, path)
		if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/login" {
			t.Fatalf("%s = %d %q", path, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	resp := h.postForm(t, "/repositories/101/active", url.Values{"active": {"false"}})
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/login" {
		t.Fatalf("active post = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestWorkspaceShellNavigation(t *testing.T) {
	h := repoHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	resp, body := h.get(t, "/dashboard")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dashboard = %d", resp.StatusCode)
	}
	for _, want := range []string{
		`class="side-top"`, `data-side-toggle`, `aria-expanded="true"`,
		`class="side-label">Workspace</p>`, `class="side-label">Settings</p>`,
		`href="/runners"`, `href="/repositories"`, `href="/dashboard#jobs"`,
		`href="/dashboard#audit"`, `href="/dashboard#cloud"`,
		`href="/dashboard#agents"`, `href="/dashboard#queue"`, `href="/dashboard#groups"`,
		`class="workspace-chip"`, `class="avatar"`, `data-theme-toggle`,
		`/static/shell.js`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("dashboard shell is missing %s", want)
		}
	}
	if _, body := h.get(t, "/login"); strings.Contains(body, `class="side"`) {
		t.Fatal("login page rendered the signed-in shell")
	}
	resp, script := h.get(t, "/static/shell.js")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("shell script = %d", resp.StatusCode)
	}
	for _, want := range []string{`localStorage`, `labic-sidebar`, `side-collapsed`, `data-side-toggle`} {
		if !strings.Contains(script, want) {
			t.Fatalf("shell script is missing %s", want)
		}
	}
}

func TestRunnersPageStatsAndCards(t *testing.T) {
	h := repoHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	ctx := context.Background()
	bob, err := h.store.UpsertUser(ctx, 2, "bob", "Bob", "")
	if err != nil {
		t.Fatal(err)
	}
	alice := seedWorkspaceAgent(t, h, 1, "alice-box", "user")
	bobAgent := seedWorkspaceAgent(t, h, bob.ID, "bob-box", "user")
	seedWorkspaceRunner(t, h, alice.ID, "alice-runner-1", "acme/one", "self-hosted,linux", "started")
	seedWorkspaceRunner(t, h, alice.ID, "alice-runner-2", "acme/one", "self-hosted,linux", "stopped")
	seedWorkspaceRunner(t, h, alice.ID, "alice-runner-3", "acme/two", "self-hosted,linux", "failed")
	if err := h.store.SetAgentRunnerRemoval(ctx, alice.ID, "alice-runner-3", "failed", "github remove failed", time.Now()); err != nil {
		t.Fatal(err)
	}
	seedWorkspaceRunner(t, h, bobAgent.ID, "bob-runner", "bob/secret", "self-hosted,linux", "running")

	resp, body := h.get(t, "/runners")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("runners = %d", resp.StatusCode)
	}
	if got := statValue(t, body, "Active runners"); got != "1" {
		t.Fatalf("active = %s", got)
	}
	if got := statValue(t, body, "Registered runners"); got != "3" {
		t.Fatalf("registered = %s", got)
	}
	if got := statValue(t, body, "Failed runners"); got != "1" {
		t.Fatalf("failed = %s", got)
	}
	for _, want := range []string{
		"alice-runner-1", "alice-runner-2", "alice-runner-3", "acme/one", "acme/two",
		"alice-box", "self-hosted,linux", `<details class="card runner-card">`,
		`state state-running`, `state state-stopped`, `state state-failed`,
		"Removal", "github remove failed",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("runners page is missing %q", want)
		}
	}
	for _, banned := range []string{"bob-runner", "bob/secret", "bob-box", `method="post" action="/runners"`} {
		if strings.Contains(body, banned) {
			t.Fatalf("runners page leaked or created %q", banned)
		}
	}
}

func TestRunnersSearchFiltersAndPaging(t *testing.T) {
	h := repoHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	alice := seedWorkspaceAgent(t, h, 1, "alice-box", "user")
	cloud := seedWorkspaceAgent(t, h, 1, "cloud-box", "cloud")
	for i := 1; i <= 10; i++ {
		name := "r" + string(rune('0'+i/10)) + string(rune('0'+i%10))
		seedWorkspaceRunner(t, h, alice.ID, name, "acme/one", "self-hosted,linux", "started")
	}
	seedWorkspaceRunner(t, h, alice.ID, "r11", "acme/two", "self-hosted,windows", "failed")
	seedWorkspaceRunner(t, h, cloud.ID, "r12", "acme/two", "self-hosted,linux", "stopped")

	resp, page1 := h.get(t, "/runners")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("runners = %d", resp.StatusCode)
	}
	if !strings.Contains(page1, "r01") || strings.Contains(page1, "r11") {
		t.Fatal("first page does not hold the first ten runners")
	}
	if !strings.Contains(page1, "Page 1 of 2") || !strings.Contains(page1, `href="/runners?page=2"`) {
		t.Fatal("first page has no next link")
	}
	_, page2 := h.get(t, "/runners?page=2")
	if strings.Contains(page2, "r01") || !strings.Contains(page2, "r11") || !strings.Contains(page2, "r12") {
		t.Fatal("second page does not hold the remaining runners")
	}
	if !strings.Contains(page2, `href="/runners" rel="prev"`) {
		t.Fatal("second page has no previous link")
	}
	_, clamped := h.get(t, "/runners?page=99")
	if !strings.Contains(clamped, "Page 2 of 2") {
		t.Fatal("out-of-range page was not clamped")
	}
	_, filtered := h.get(t, "/runners?q=r&page=1")
	if !strings.Contains(filtered, `href="/runners?page=2&amp;q=r"`) {
		t.Fatal("next link does not keep the search query")
	}

	_, failed := h.get(t, "/runners?state=failed")
	if !strings.Contains(failed, "r11") || strings.Contains(failed, "r01") {
		t.Fatal("state filter did not select only failed runners")
	}
	if !strings.Contains(failed, `<option value="failed" selected>`) {
		t.Fatal("state filter does not keep the selected value")
	}
	_, running := h.get(t, "/runners?state=running")
	if !strings.Contains(running, "r01") || strings.Contains(running, "r11") {
		t.Fatal("running filter does not include started runners")
	}
	_, byLabel := h.get(t, "/runners?q=WINDOWS")
	if !strings.Contains(byLabel, "r11") || strings.Contains(byLabel, "r01") {
		t.Fatal("search is not case-insensitive on labels")
	}
	_, byAgent := h.get(t, "/runners?q=CLOUD-BOX")
	if !strings.Contains(byAgent, "r12") || strings.Contains(byAgent, "r01") {
		t.Fatal("search does not match the agent name")
	}
	_, bySource := h.get(t, "/runners?source=cloud")
	if !strings.Contains(bySource, "r12") || strings.Contains(bySource, "r01") {
		t.Fatal("source filter did not select only cloud runners")
	}
	_, byRepo := h.get(t, "/runners?repository=acme/two")
	if !strings.Contains(byRepo, "r11") || !strings.Contains(byRepo, "r12") || strings.Contains(byRepo, "r01") {
		t.Fatal("repository filter did not select the repository")
	}
	_, combined := h.get(t, "/runners?repository=acme/two&state=stopped")
	if !strings.Contains(combined, "r12") || strings.Contains(combined, "r11") {
		t.Fatal("filters do not combine with AND")
	}
	_, empty := h.get(t, "/runners?state=bogus")
	if !strings.Contains(empty, "No runners match") {
		t.Fatal("unknown state has no empty state")
	}
}

func TestRepositoriesPageAndActivation(t *testing.T) {
	h := repoHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		singleUser(t, gh)
		gh.repos["alice-token"][10] = append(gh.repos["alice-token"][10],
			githubclient.Repo{ID: 102, FullName: "acme/two"})
	})
	ctx := context.Background()
	resp, body := h.get(t, "/repositories")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("repositories = %d", resp.StatusCode)
	}
	for _, want := range []string{
		"Step 1", "Connect GitHub", `href="/install"`, "Install App on GitHub",
		"Step 2", "Activate a repository", "All connected repositories are active.",
		"Activated repositories", `href="https://github.com/acme/one"`, `target="_blank"`,
		`rel="noopener noreferrer"`, `action="/repositories/101/active"`, `role="switch"`,
		`aria-checked="true"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("repositories page is missing %q", want)
		}
	}

	form := url.Values{"csrf": {h.cookie(t, csrfCookie)}, "active": {"false"}}
	posted, _ := h.postFormBody(t, "/repositories/101/active", form)
	if posted.StatusCode != http.StatusSeeOther || posted.Header.Get("Location") != "/repositories" {
		t.Fatalf("pause = %d %q", posted.StatusCode, posted.Header.Get("Location"))
	}
	repo, err := h.store.RepositoryByGitHubID(ctx, 1, 101)
	if err != nil || repo.Active {
		t.Fatalf("repository after pause = %+v err = %v", repo, err)
	}
	_, paused := h.get(t, "/repositories")
	for _, want := range []string{`aria-checked="false"`, `<option value="101">acme/one</option>`, ">Activate</button>"} {
		if !strings.Contains(paused, want) {
			t.Fatalf("paused page is missing %q", want)
		}
	}

	activate := url.Values{"csrf": {h.cookie(t, csrfCookie)}, "repository": {"101"}}
	resumed, _ := h.postFormBody(t, "/repositories/activate", activate)
	if resumed.StatusCode != http.StatusSeeOther || resumed.Header.Get("Location") != "/repositories" {
		t.Fatalf("activate = %d %q", resumed.StatusCode, resumed.Header.Get("Location"))
	}
	repo, err = h.store.RepositoryByGitHubID(ctx, 1, 101)
	if err != nil || !repo.Active {
		t.Fatalf("repository after activate = %+v err = %v", repo, err)
	}
	events, _ := h.store.AuditByUser(ctx, 1, 20)
	actions := map[string]bool{}
	for _, event := range events {
		actions[event.Action] = true
	}
	if !actions["repository_paused"] || !actions["repository_activated"] {
		t.Fatalf("audit actions = %+v", events)
	}

	// CSRF, malformed input, and cross-user updates are rejected.
	resp, _ = h.postFormBody(t, "/repositories/101/active", url.Values{"active": {"false"}})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("missing csrf = %d", resp.StatusCode)
	}
	badID := url.Values{"csrf": {h.cookie(t, csrfCookie)}, "active": {"false"}}
	resp, _ = h.postFormBody(t, "/repositories/abc/active", badID)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad id = %d", resp.StatusCode)
	}
	badState := url.Values{"csrf": {h.cookie(t, csrfCookie)}, "active": {"maybe"}}
	resp, _ = h.postFormBody(t, "/repositories/101/active", badState)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad state = %d", resp.StatusCode)
	}
	unknown := url.Values{"csrf": {h.cookie(t, csrfCookie)}, "active": {"false"}}
	resp, _ = h.postFormBody(t, "/repositories/999/active", unknown)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown id = %d", resp.StatusCode)
	}
	empty := url.Values{"csrf": {h.cookie(t, csrfCookie)}, "repository": {""}}
	resp, _ = h.postFormBody(t, "/repositories/activate", empty)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty activate = %d", resp.StatusCode)
	}

	bob, err := h.store.UpsertUser(ctx, 2, "bob", "Bob", "")
	if err != nil {
		t.Fatal(err)
	}
	bobInstall, err := h.store.UpsertInstallation(ctx, bob.ID, 20, "bob")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.ReplaceRepositories(ctx, bobInstall.ID, []store.Repository{{GitHubID: 201, FullName: "bob/secret"}}); err != nil {
		t.Fatal(err)
	}
	foreign := url.Values{"csrf": {h.cookie(t, csrfCookie)}, "active": {"false"}}
	resp, _ = h.postFormBody(t, "/repositories/201/active", foreign)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("foreign repo = %d", resp.StatusCode)
	}
	if repo, _ := h.store.RepositoryByGitHubID(ctx, bob.ID, 201); !repo.Active {
		t.Fatal("foreign repository changed state")
	}
}

func TestInactiveRepositoryIgnoresQueuedJob(t *testing.T) {
	h := capacityHarness(t)
	ctx := context.Background()
	if _, err := h.store.SetRepositoryActive(ctx, 1, 101, false); err != nil {
		t.Fatal(err)
	}
	if resp, _ := h.postWebhook(t, "workflow_job", "inactive-1", webhookJob("queued", 72001, []string{"self-hosted", "linux"}, "", "")); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("queued = %d", resp.StatusCode)
	}
	if jobs, _ := h.store.JobsByUser(ctx, 1, 10); len(jobs) != 0 {
		t.Fatalf("inactive repository created jobs: %+v", jobs)
	}
	ignored, err := h.store.IgnoredJobsByUser(ctx, 1, 10)
	if err != nil || len(ignored) != 1 || ignored[0].Reason != "repository is not active" || ignored[0].Repository != "acme/one" {
		t.Fatalf("ignored = %+v err = %v", ignored, err)
	}
	events, _ := h.store.AuditByUser(ctx, 1, 20)
	found := false
	for _, event := range events {
		if event.Action == "job_ignored" && event.Subject == "acme/one" {
			found = true
		}
	}
	if !found {
		t.Fatal("inactive repository job was not audited")
	}
	if _, err := h.store.SetRepositoryActive(ctx, 1, 101, true); err != nil {
		t.Fatal(err)
	}
	if resp, _ := h.postWebhook(t, "workflow_job", "active-1", webhookJob("queued", 72002, []string{"self-hosted", "linux"}, "", "")); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("queued after activate = %d", resp.StatusCode)
	}
	if jobs, _ := h.store.JobsByUser(ctx, 1, 10); len(jobs) != 1 || jobs[0].GitHubJobID != 72002 {
		t.Fatalf("active repository jobs = %+v", jobs)
	}
}

func TestInactiveRepositoryBlocksRunnerPrepare(t *testing.T) {
	h := capacityHarness(t)
	ctx := context.Background()
	enrollment := h.enrollPoolAgent(t, []string{"labic-linux-x64"}, 1)
	labels := []string{"labic-linux-x64"}
	if _, err := h.store.SetRepositoryActive(ctx, 1, 101, false); err != nil {
		t.Fatal(err)
	}
	resp, body := h.postAgentJSON(t, "/api/v1/agents/runners/prepare", enrollment.AgentToken, map[string]any{
		"repository": "acme/one", "labels": labels,
	})
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "repository is not active") {
		t.Fatalf("inactive prepare = %d: %s", resp.StatusCode, body)
	}
	if _, err := h.store.SetRepositoryActive(ctx, 1, 101, true); err != nil {
		t.Fatal(err)
	}
	resp, body = h.postAgentJSON(t, "/api/v1/agents/runners/prepare", enrollment.AgentToken, map[string]any{
		"repository": "acme/one", "labels": labels,
	})
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "registration_token") {
		t.Fatalf("active prepare = %d: %s", resp.StatusCode, body)
	}
}

func TestInactiveRepositoryBlocksPlatformPrepare(t *testing.T) {
	h := capacityHarness(t)
	ctx := context.Background()
	h.seedCredits(t, 10)
	operator, err := h.store.UpsertUser(ctx, 901, "operator", "Operator", "")
	if err != nil {
		t.Fatal(err)
	}
	agent := enrollPlatformAgent(t, h, operator.ID, []string{"labic-linux-x64"}, 1)
	conn, _, err := h.dialAgent(t, agent.AgentToken)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.CloseNow()
	labels := []string{"self-hosted", "linux", "labic-linux-x64"}
	if resp, _ := h.postWebhook(t, "workflow_job", "p-inactive", webhookJob("queued", 73001, labels, "", "")); resp.StatusCode != 202 {
		t.Fatalf("queued = %d", resp.StatusCode)
	}
	req := readCapacityRequest(t, conn)
	sendAgentMessage(t, conn, "capacity.accepted", capacityAckPayload{
		Repository: req.Repository, Labels: req.Labels, Count: 1,
	})
	waitAllocation(t, h, agent.AgentID, poolKey("acme/one", labels), 1)

	if _, err := h.store.SetRepositoryActive(ctx, 1, 101, false); err != nil {
		t.Fatal(err)
	}
	resp, body := h.postAgentJSON(t, "/api/v1/agents/runners/prepare", agent.AgentToken, map[string]any{
		"repository": "acme/one", "labels": labels,
	})
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "repository is not active") {
		t.Fatalf("inactive platform prepare = %d: %s", resp.StatusCode, body)
	}
	if _, err := h.store.SetRepositoryActive(ctx, 1, 101, true); err != nil {
		t.Fatal(err)
	}
	resp, body = h.postAgentJSON(t, "/api/v1/agents/runners/prepare", agent.AgentToken, map[string]any{
		"repository": "acme/one", "labels": labels,
	})
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "registration_token") {
		t.Fatalf("active platform prepare = %d: %s", resp.StatusCode, body)
	}
}
