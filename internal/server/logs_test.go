package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func seedRunningJob(t *testing.T, h *harness) (agentID int64, token, runnerName string, job store.Job) {
	t.Helper()
	ctx := context.Background()
	agent := h.enrollPoolAgent(t, []string{"labic-linux-x64"}, 1)
	runnerName = "labic-7-1"
	repos, err := h.store.RepositoriesByUser(ctx, 1)
	if err != nil || len(repos) == 0 {
		t.Fatalf("repos = %v err = %v", repos, err)
	}
	if err := h.store.UpsertAgentRunner(ctx, agent.AgentID, runnerName, repos[0].FullName, "self-hosted,linux", "started"); err != nil {
		t.Fatal(err)
	}
	job, err = h.store.UpsertJob(ctx, store.Job{
		GitHubJobID: 41001, RunID: 41000, UserID: 1, RepositoryID: repos[0].ID,
		InstallationGitHubID: 10, Labels: "self-hosted,linux", State: store.JobPending,
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetJobAgent(ctx, job.ID, agent.AgentID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.StartJob(ctx, 41001, runnerName, time.Now()); err != nil {
		t.Fatal(err)
	}
	return agent.AgentID, agent.AgentToken, runnerName, job
}

func TestRunnerLogsEndpointValidationAndRedaction(t *testing.T) {
	h := capacityHarness(t)
	ctx := context.Background()
	agentID, token, runnerName, job := seedRunningJob(t, h)

	// Authentication and ownership failures.
	if resp, _ := h.postAgentJSON(t, "/api/v1/agents/runners/logs", "", map[string]any{
		"runner_name": runnerName, "log_file": "Runner_01.log", "start_offset": 0, "lines": []string{"x"},
	}); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token = %d", resp.StatusCode)
	}
	if resp, _ := h.postAgentJSON(t, "/api/v1/agents/runners/logs", token, map[string]any{
		"runner_name": "labic-9-1", "log_file": "Runner_01.log", "start_offset": 0, "lines": []string{"x"},
	}); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown runner = %d", resp.StatusCode)
	}
	for _, bad := range []map[string]any{
		{"runner_name": runnerName, "log_file": "../escape.log", "start_offset": 0, "lines": []string{"x"}},
		{"runner_name": runnerName, "log_file": "Runner_01.log", "start_offset": -1, "lines": []string{"x"}},
		{"runner_name": runnerName, "log_file": "Runner_01.log", "start_offset": 0, "lines": []string{}},
		{"runner_name": runnerName, "log_file": "Runner_01.log", "start_offset": 0, "lines": make([]string, 65)},
	} {
		if resp, _ := h.postAgentJSON(t, "/api/v1/agents/runners/logs", token, bad); resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("bad request %v = %d", bad, resp.StatusCode)
		}
	}

	secretLine := "normal line"
	redactedLine := "token=supersecretvalue ghp_" + strings.Repeat("a", 30) + " Bearer abcdefghijklmnop"
	longLine := strings.Repeat("x", 800)
	batch := map[string]any{
		"runner_name": runnerName, "log_file": "Runner_01.log", "start_offset": 0,
		"lines": []string{secretLine, redactedLine, longLine, "<script>alert(1)</script>"},
	}
	if resp, body := h.postAgentJSON(t, "/api/v1/agents/runners/logs", token, batch); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("logs = %d: %s", resp.StatusCode, body)
	}
	// The same batch is idempotent.
	if resp, _ := h.postAgentJSON(t, "/api/v1/agents/runners/logs", token, batch); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("duplicate logs = %d", resp.StatusCode)
	}
	tail, err := h.store.JobLogTail(ctx, job.ID, 10)
	if err != nil || len(tail) != 4 {
		t.Fatalf("tail = %+v err = %v", tail, err)
	}
	if tail[0].Text != secretLine {
		t.Fatalf("normal line changed: %q", tail[0].Text)
	}
	if strings.Contains(tail[1].Text, "supersecretvalue") || strings.Contains(tail[1].Text, "ghp_") || strings.Contains(tail[1].Text, "abcdefghijklmnop") {
		t.Fatalf("secret not redacted: %q", tail[1].Text)
	}
	if !strings.Contains(tail[1].Text, "[redacted]") {
		t.Fatalf("redacted marker missing: %q", tail[1].Text)
	}
	if len(tail[2].Text) > maxLogLineBytes+len("…") {
		t.Fatalf("long line was not truncated: %d", len(tail[2].Text))
	}
	_ = agentID

	// Page render escapes log content and the page JS is wired.
	_, page := h.get(t, fmt.Sprintf("/jobs/%d", job.ID))
	if !strings.Contains(page, `id="job-log"`) || !strings.Contains(page, "/static/job-log.js") {
		t.Fatal("job page has no log panel or script")
	}
	if strings.Contains(page, "<script>alert(1)</script>") || !strings.Contains(page, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Fatal("log content is not HTML-escaped")
	}
	if !strings.Contains(page, fmt.Sprintf(`data-after="%d"`, tail[len(tail)-1].ID)) {
		t.Fatal("job page does not carry the last log id")
	}

	// Incremental polling returns only lines after the given id.
	if resp, _ := h.postAgentJSON(t, "/api/v1/agents/runners/logs", token, map[string]any{
		"runner_name": runnerName, "log_file": "Runner_01.log", "start_offset": 99, "lines": []string{"newline"},
	}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("new log = %d", resp.StatusCode)
	}
	resp, body := h.get(t, fmt.Sprintf("/jobs/%d/logs?after=%d", job.ID, tail[len(tail)-1].ID))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("logs api = %d", resp.StatusCode)
	}
	var payload struct {
		Lines []jobLogJSON `json:"lines"`
		State string       `json:"state"`
		Done  bool         `json:"done"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Lines) != 1 || payload.Lines[0].Text != "newline" || payload.State != "running" || payload.Done {
		t.Fatalf("logs api payload = %+v", payload)
	}
	if resp, _ := h.get(t, "/jobs/9999/logs"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown job logs = %d", resp.StatusCode)
	}
}
