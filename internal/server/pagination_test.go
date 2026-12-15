package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func seedPagedLists(t *testing.T, h *harness) int64 {
	t.Helper()
	ctx := context.Background()
	repos, err := h.store.RepositoriesByUser(ctx, 1)
	if err != nil || len(repos) == 0 {
		t.Fatalf("repos = %v err = %v", repos, err)
	}
	agentIDs := []int64{}
	for i := 0; i < 21; i++ {
		agent, err := h.store.CreateAgent(ctx, store.Agent{
			UserID: 1, Name: fmt.Sprintf("agent-%02d", i), Source: "user",
			OS: "linux", Arch: "x64", MaxJobs: 1,
		}, fmt.Sprintf("agent-hash-%02d", i))
		if err != nil {
			t.Fatal(err)
		}
		agentIDs = append(agentIDs, agent.ID)
	}
	for i := 0; i < 25; i++ {
		if _, err := h.store.UpsertJob(ctx, store.Job{
			GitHubJobID: int64(20000 + i), RunID: int64(10000 + i), UserID: 1,
			RepositoryID: repos[0].ID, InstallationGitHubID: 10,
			Labels: "self-hosted,linux", State: store.JobPending,
		}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 25; i++ {
		if err := h.store.AddAudit(ctx, 1, "test_action", fmt.Sprintf("subject-%02d", i)); err != nil {
			t.Fatal(err)
		}
	}
	// The oldest seeded job gets 25 ledger entries for the detail page.
	jobs, err := h.store.JobsByUser(ctx, 1, 100)
	if err != nil || len(jobs) != 25 {
		t.Fatalf("jobs = %d err = %v", len(jobs), err)
	}
	target := jobs[len(jobs)-1]
	for i := 0; i < 25; i++ {
		if _, err := h.store.AddJobLedger(ctx, store.JobLedgerEntry{
			JobID: target.ID, AgentID: agentIDs[0], Event: "started",
			RunnerName: "labic-1-1", EventKey: fmt.Sprintf("ev-%02d", i),
			OccurredAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	return target.ID
}

func countMatches(body, pattern string) int {
	return len(regexp.MustCompile(pattern).FindAllString(body, -1))
}

func TestDashboardPagination(t *testing.T) {
	h := repoHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	seedPagedLists(t, h)
	_, auditTotal, err := h.store.AuditPageByUser(context.Background(), 1, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	auditText := fmt.Sprintf(" · %d total", auditTotal)

	resp, body := h.get(t, "/dashboard")
	if resp.StatusCode != 200 {
		t.Fatalf("dashboard = %d", resp.StatusCode)
	}
	if got := countMatches(body, `data-agent-id="`); got != 20 {
		t.Fatalf("agents page 1 rows = %d", got)
	}
	if got := countMatches(body, `<a href="/jobs/[0-9]+">`); got != 20 {
		t.Fatalf("jobs page 1 rows = %d", got)
	}
	if got := countMatches(body, `<td data-label="Action">`); got != 20 {
		t.Fatalf("audit page 1 rows = %d", got)
	}
	for _, want := range []string{
		"Page 1 of 2 · 21 total",
		"Page 1 of 2 · 25 total",
		`href="/dashboard?agents_page=2#agents" rel="next"`,
		`href="/dashboard?jobs_page=2#jobs" rel="next"`,
		`href="/dashboard?audit_page=2#audit" rel="next"`,
		`aria-disabled="true">Previous`,
		`id="agent-rows" data-page="1"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("dashboard is missing %q", want)
		}
	}
	if !strings.Contains(body, "Page 1 of 2"+auditText) {
		t.Fatalf("audit pager is missing for total %d", auditTotal)
	}

	// Last pages: one agent, five jobs and five audit rows.
	resp, body = h.get(t, "/dashboard?agents_page=2&jobs_page=2&audit_page=2")
	if resp.StatusCode != 200 {
		t.Fatalf("dashboard page 2 = %d", resp.StatusCode)
	}
	if got := countMatches(body, `data-agent-id="`); got != 1 {
		t.Fatalf("agents page 2 rows = %d", got)
	}
	if got := countMatches(body, `<a href="/jobs/[0-9]+">`); got != 5 {
		t.Fatalf("jobs page 2 rows = %d", got)
	}
	if got := countMatches(body, `<td data-label="Action">`); got != auditTotal-20 {
		t.Fatalf("audit page 2 rows = %d, want %d", got, auditTotal-20)
	}
	if !strings.Contains(body, `Page 2 of 2 · 21 total`) || !strings.Contains(body, `data-page="2"`) || !strings.Contains(body, "Page 2 of 2"+auditText) {
		t.Fatal("second page pager is wrong")
	}
	// Pager links keep the other lists' page parameters.
	if !strings.Contains(body, "jobs_page=2") || !strings.Contains(body, "audit_page=2") {
		t.Fatal("pager links drop other page parameters")
	}
	if !strings.Contains(body, `href="/dashboard?audit_page=2&amp;jobs_page=2#agents" rel="prev"`) {
		t.Fatal("agents previous link does not preserve other pages")
	}
	if !strings.Contains(body, `aria-disabled="true">Next`) {
		t.Fatal("next is not disabled on the last page")
	}

	// Invalid and out-of-range pages fall back or clamp without errors.
	for _, tc := range []struct {
		query string
		rows  int
		want  string
	}{
		{"?agents_page=abc", 20, `Page 1 of 2 · 21 total`},
		{"?agents_page=0", 20, `Page 1 of 2 · 21 total`},
		{"?agents_page=999", 1, `Page 2 of 2 · 21 total`},
	} {
		resp, body = h.get(t, "/dashboard"+tc.query)
		if resp.StatusCode != 200 {
			t.Fatalf("%s = %d", tc.query, resp.StatusCode)
		}
		if got := countMatches(body, `data-agent-id="`); got != tc.rows {
			t.Fatalf("%s rows = %d, want %d", tc.query, got, tc.rows)
		}
		if !strings.Contains(body, tc.want) {
			t.Fatalf("%s is missing %q", tc.query, tc.want)
		}
	}
}

func TestAgentsAPIPagination(t *testing.T) {
	h := repoHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	seedPagedLists(t, h)

	type payload struct {
		Agents  []agentJSON      `json:"agents"`
		Groups  []agentGroupJSON `json:"groups"`
		Page    int              `json:"page"`
		Pages   int              `json:"pages"`
		PerPage int              `json:"per_page"`
		Total   int              `json:"total"`
	}
	fetch := func(path string) payload {
		t.Helper()
		resp, body := h.get(t, path)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s = %d", path, resp.StatusCode)
		}
		var out payload
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatal(err)
		}
		if out.Groups == nil {
			t.Fatalf("%s response has no groups field", path)
		}
		return out
	}

	first := fetch("/api/agents")
	if len(first.Agents) != 20 || first.Page != 1 || first.Pages != 2 || first.PerPage != 20 || first.Total != 21 {
		t.Fatalf("first page = %d agents meta %+v", len(first.Agents), first)
	}
	second := fetch("/api/agents?page=2")
	if len(second.Agents) != 1 || second.Page != 2 || second.Total != 21 {
		t.Fatalf("second page = %d agents meta %+v", len(second.Agents), second)
	}
	if first.Agents[0].ID == second.Agents[0].ID {
		t.Fatal("page 2 repeated the first agent")
	}
	clamped := fetch("/api/agents?page=999")
	if clamped.Page != 2 || len(clamped.Agents) != 1 {
		t.Fatalf("out-of-range page = %+v", clamped)
	}
	invalid := fetch("/api/agents?page=abc")
	if invalid.Page != 1 || len(invalid.Agents) != 20 {
		t.Fatalf("invalid page = %+v", invalid)
	}
	if resp, _ := h.get(t, "/static/agents.js"); resp.StatusCode != 200 {
		t.Fatal("agents.js is missing")
	} else {
		_, script := h.get(t, "/static/agents.js")
		if !strings.Contains(script, `"/api/agents?page="`) || !strings.Contains(script, "dataset.page") {
			t.Fatal("agents.js does not request the current page")
		}
	}
}

func TestJobLedgerPagination(t *testing.T) {
	h := repoHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	jobID := seedPagedLists(t, h)

	resp, body := h.get(t, fmt.Sprintf("/jobs/%d", jobID))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("job page = %d", resp.StatusCode)
	}
	if got := countMatches(body, `data-label="Event"`); got != 20 {
		t.Fatalf("ledger page 1 rows = %d", got)
	}
	if !strings.Contains(body, "Page 1 of 2 · 25 total") || !strings.Contains(body, fmt.Sprintf(`href="/jobs/%d?ledger_page=2" rel="next"`, jobID)) {
		t.Fatal("ledger pager is wrong on page 1")
	}

	resp, body = h.get(t, fmt.Sprintf("/jobs/%d?ledger_page=2", jobID))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("job page 2 = %d", resp.StatusCode)
	}
	if got := countMatches(body, `data-label="Event"`); got != 5 {
		t.Fatalf("ledger page 2 rows = %d", got)
	}
	if !strings.Contains(body, "Page 2 of 2 · 25 total") || !strings.Contains(body, `aria-disabled="true">Next`) {
		t.Fatal("ledger pager is wrong on page 2")
	}
}

func TestPagerScriptAndRefreshWiring(t *testing.T) {
	h := repoHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	jobID := seedPagedLists(t, h)

	resp, script := h.get(t, "/static/pager.js")
	if resp.StatusCode != 200 {
		t.Fatalf("pager.js = %d", resp.StatusCode)
	}
	for _, want := range []string{"pushState", "popstate", "scrollBy", "replaceWith", "fetch(", "aria-busy"} {
		if !strings.Contains(script, want) {
			t.Fatalf("pager.js is missing %q", want)
		}
	}
	_, dashboard := h.get(t, "/dashboard")
	if !strings.Contains(dashboard, "/static/pager.js") {
		t.Fatal("dashboard does not load pager.js")
	}
	_, job := h.get(t, fmt.Sprintf("/jobs/%d", jobID))
	if !strings.Contains(job, `id="ledger"`) || !strings.Contains(job, "/static/pager.js") {
		t.Fatal("job page is missing the ledger target or pager.js")
	}
	_, agents := h.get(t, "/static/agents.js")
	for _, want := range []string{`document.getElementById("agent-rows")`, `rows.dataset.page`, `"/api/agents?page="`} {
		if !strings.Contains(agents, want) {
			t.Fatalf("agents.js is missing %q", want)
		}
	}
}
