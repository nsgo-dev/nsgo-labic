package server

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
)

var layoutAgentTokenPattern = regexp.MustCompile(`id="agent-token">([^<]+)<`)

// enrollTestAgent runs the dashboard enrollment flow, so the agent table has
// one row to render.
func enrollTestAgent(t *testing.T, h *harness) {
	t.Helper()
	resp, body := h.postFormBody(t, "/agent-tokens", url.Values{"csrf": {h.cookie(t, csrfCookie)}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("agent token page = %d", resp.StatusCode)
	}
	match := layoutAgentTokenPattern.FindStringSubmatch(body)
	if match == nil {
		t.Fatal("agent token page has no token")
	}
	payload := fmt.Sprintf(`{"token":%q,"name":"layout-box","os":"linux","arch":"amd64",`+
		`"cpu_model":"Test CPU","cpu_cores":8,"memory_total_bytes":17179869184,`+
		`"memory_type":"ddr4","disk_type":"ssd","disk_total_bytes":549755813888}`, match[1])
	req, err := http.NewRequest(http.MethodPost, h.server.URL+"/api/v1/agent-enroll", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	enrolled, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("enroll: %v", err)
	}
	enrolled.Body.Close()
	if enrolled.StatusCode != http.StatusOK {
		t.Fatalf("enroll = %d", enrolled.StatusCode)
	}
}

func TestDashboardUsesSidebarAndSections(t *testing.T) {
	h, _, _ := machineHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	enrollTestAgent(t, h)
	resp, body := h.get(t, "/dashboard")
	if resp.StatusCode != 200 {
		t.Fatalf("dashboard = %d", resp.StatusCode)
	}
	for _, want := range []string{
		`class="side"`,
		`aria-label="Sections"`,
		`href="/dashboard#overview"`,
		`href="/dashboard#agents"`,
		`href="/dashboard#queue"`,
		`href="/dashboard#groups"`,
		`href="/dashboard#jobs"`,
		`href="/dashboard#audit"`,
		`id="overview"`,
		`id="agents"`,
		`id="queue"`,
		`id="groups"`,
		`id="jobs"`,
		`id="audit"`,
		`class="agents"`,
		`data-label="Usage"`,
		`data-label="Pool"`,
		`data-field="cpu"`,
		`data-field="memory"`,
		`data-field="disk"`,
		`data-field="seen"`,
		`data-field="state"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("dashboard is missing %s", want)
		}
	}
}

func TestDashboardHasNoManualRunnerCreation(t *testing.T) {
	h, _, _ := machineHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	resp, body := h.get(t, "/dashboard")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dashboard = %d", resp.StatusCode)
	}
	for _, banned := range []string{`action="/runners"`, "Create runner", "one-off token"} {
		if strings.Contains(body, banned) {
			t.Fatalf("dashboard still offers manual runner creation: %q", banned)
		}
	}
	for _, want := range []string{`id="jobs"`, "No jobs yet", "--labels", "--max-jobs"} {
		if !strings.Contains(body, want) {
			t.Fatalf("dashboard is missing %q", want)
		}
	}
}

func TestDashboardHidesMachinesCard(t *testing.T) {
	h, _, _ := machineHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	_, body := h.get(t, "/dashboard")
	for _, banned := range []string{"Authorize machine", "No machines yet", `id="machines"`, "/dashboard#machines"} {
		if strings.Contains(body, banned) {
			t.Fatalf("dashboard still shows the legacy machine UI: %q", banned)
		}
	}
}

func TestLoginPageHasNoSidebar(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	resp, body := h.get(t, "/login")
	if resp.StatusCode != 200 {
		t.Fatalf("login = %d", resp.StatusCode)
	}
	if strings.Contains(body, `class="side"`) {
		t.Fatal("the sign-in page rendered the signed-in shell")
	}
}

func TestAgentPageKeepsSidebar(t *testing.T) {
	h, _, _ := machineHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	resp, body := h.postFormBody(t, "/agent-tokens", url.Values{"csrf": {h.cookie(t, csrfCookie)}})
	if resp.StatusCode != 200 {
		t.Fatalf("agent token page = %d", resp.StatusCode)
	}
	for _, want := range []string{`class="side"`, `href="/dashboard#agents"`, `id="agent-token"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("agent page is missing %s", want)
		}
	}
}

func TestStylesheetKeepsSidebarResponsive(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	resp, favicon := h.get(t, "/static/favicon.svg")
	if resp.StatusCode != 200 || !strings.Contains(favicon, "<svg") {
		t.Fatalf("favicon = %d", resp.StatusCode)
	}
	resp, body := h.get(t, "/static/app.css")
	if resp.StatusCode != 200 {
		t.Fatalf("stylesheet = %d", resp.StatusCode)
	}
	for _, want := range []string{
		"body.shell",
		".side-nav",
		"@media (max-width: 960px)",
		"table.agents thead",
		"table-layout: fixed",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("stylesheet is missing %q", want)
		}
	}
}
