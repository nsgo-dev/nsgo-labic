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

func TestListPagination(t *testing.T) {
	h := repoHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	seedPagedLists(t, h)
	_, events, err := h.store.AuditPageByUser(context.Background(), 1, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, list := range []struct {
		path, row string
		total     int
	}{
		{"/agents", `data-agent-id="`, 21},
		{"/jobs", `<a href="/jobs/[0-9]+">`, 25},
		{"/events", `<td class="mono sub">`, events},
	} {
		// Pages that do not exist fall back to the first or the last one.
		for _, tc := range []struct {
			query      string
			rows, page int
		}{{"", 20, 1}, {"?page=2", list.total - 20, 2}, {"?page=abc", 20, 1}, {"?page=0", 20, 1}, {"?page=999", list.total - 20, 2}} {
			resp, body := h.get(t, list.path+tc.query)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("%s%s = %d", list.path, tc.query, resp.StatusCode)
			}
			if got := countMatches(body, list.row); got != tc.rows {
				t.Errorf("%s%s has %d rows, want %d", list.path, tc.query, got, tc.rows)
			}
			if want := fmt.Sprintf("Page %d of 2 · %d total", tc.page, list.total); !strings.Contains(body, want) {
				t.Errorf("%s%s is missing %q", list.path, tc.query, want)
			}
			links := []string{`aria-disabled="true">Previous`, `href="` + list.path + `?page=2" rel="next"`}
			if tc.page == 2 {
				links = []string{`href="` + list.path + `" rel="prev"`, `aria-disabled="true">Next`}
			}
			for _, want := range links {
				if !strings.Contains(body, want) {
					t.Errorf("%s%s is missing %q", list.path, tc.query, want)
				}
			}
		}
	}
	if _, body := h.get(t, "/agents?page=2"); !strings.Contains(body, `id="agent-rows" data-page="2"`) {
		t.Error("the script does not learn which page of the agents it refreshes")
	}
	// The overview has the start of each list and leads to the rest.
	_, body := h.get(t, "/dashboard")
	if agents, jobs := countMatches(body, `data-agent-id="`), countMatches(body, `<a href="/jobs/[0-9]+">`); agents != overviewAgents || jobs != overviewJobs {
		t.Errorf("the overview has %d agents and %d jobs", agents, jobs)
	}
	for _, want := range []string{"All 21 agents", `href="/jobs">All jobs`} {
		if !strings.Contains(body, want) {
			t.Errorf("the overview is missing %q", want)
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
	if got := countMatches(body, `<td class="prime">`); got != 20 {
		t.Fatalf("ledger page 1 rows = %d", got)
	}
	if !strings.Contains(body, "Page 1 of 2 · 25 total") || !strings.Contains(body, fmt.Sprintf(`href="/jobs/%d?ledger_page=2" rel="next"`, jobID)) {
		t.Fatal("ledger pager is wrong on page 1")
	}

	resp, body = h.get(t, fmt.Sprintf("/jobs/%d?ledger_page=2", jobID))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("job page 2 = %d", resp.StatusCode)
	}
	if got := countMatches(body, `<td class="prime">`); got != 5 {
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
	_, job := h.get(t, fmt.Sprintf("/jobs/%d", jobID))
	if !strings.Contains(job, `id="ledger" class="paged"`) || !strings.Contains(job, "/static/pager.js") {
		t.Fatal("job page is missing the ledger target or pager.js")
	}
	_, agents := h.get(t, "/static/agents.js")
	for _, want := range []string{`document.getElementById("agent-rows")`, `rows.dataset.page`, `"/api/agents?page="`} {
		if !strings.Contains(agents, want) {
			t.Fatalf("agents.js is missing %q", want)
		}
	}
}
