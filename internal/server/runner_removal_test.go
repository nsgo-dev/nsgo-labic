package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

func seedAgentRunner(t *testing.T, h *harness, agentID int64, runnerName, repository string) {
	t.Helper()
	if err := h.store.UpsertAgentRunner(context.Background(), agentID, runnerName, repository, "self-hosted,linux", "started"); err != nil {
		t.Fatal(err)
	}
}

func TestAgentRunnerRemoveEndpoint(t *testing.T) {
	h := capacityHarness(t)
	ctx := context.Background()
	agent := h.enrollPoolAgent(t, []string{"labic-linux-x64"}, 1)
	seedAgentRunner(t, h, agent.AgentID, "labic-7-1", "acme/one")
	seedAgentRunner(t, h, agent.AgentID, "labic-7-2", "acme/one")

	// Wrong repository and unknown runner are rejected.
	if resp, _ := h.postAgentJSON(t, "/api/v1/agents/runners/remove", agent.AgentToken, map[string]any{
		"runner_name": "labic-7-2", "repository": "acme/other",
	}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("wrong repository = %d", resp.StatusCode)
	}
	if resp, _ := h.postAgentJSON(t, "/api/v1/agents/runners/remove", agent.AgentToken, map[string]any{
		"runner_name": "labic-9-9", "repository": "acme/one",
	}); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown runner = %d", resp.StatusCode)
	}
	// Another agent cannot remove this runner.
	other := h.enrollPoolAgent(t, []string{"labic-linux-x64"}, 1)
	if resp, _ := h.postAgentJSON(t, "/api/v1/agents/runners/remove", other.AgentToken, map[string]any{
		"runner_name": "labic-7-2", "repository": "acme/one",
	}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("other agent remove = %d", resp.StatusCode)
	}

	// Successful removal with a rebalance reason.
	if resp, body := h.postAgentJSON(t, "/api/v1/agents/runners/remove", agent.AgentToken, map[string]any{
		"runner_name": "labic-7-1", "repository": "acme/one", "reason": "rebalance",
	}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("remove = %d: %s", resp.StatusCode, body)
	}
	if len(h.github.removed) != 1 || h.github.removed[0] != "10:acme/one:labic-7-1" {
		t.Fatalf("github removed = %+v", h.github.removed)
	}
	row, err := h.store.AgentRunner(ctx, agent.AgentID, "labic-7-1")
	if err != nil || row.RemovalState != "removed" || row.RemovedAt == nil {
		t.Fatalf("row = %+v err = %v", row, err)
	}
	events, _ := h.store.AuditByUser(ctx, 1, 30)
	actions := map[string]bool{}
	for _, event := range events {
		actions[event.Action] = true
	}
	for _, want := range []string{"runner_unregistered", "runner_rebalanced"} {
		if !actions[want] {
			t.Fatalf("audit is missing %q", want)
		}
	}

	// GitHub failure marks the runner failed and stays retryable.
	h.github.removeErr = errors.New("permission denied")
	if resp, _ := h.postAgentJSON(t, "/api/v1/agents/runners/remove", agent.AgentToken, map[string]any{
		"runner_name": "labic-7-2", "repository": "acme/one",
	}); resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("github failure = %d", resp.StatusCode)
	}
	row, err = h.store.AgentRunner(ctx, agent.AgentID, "labic-7-2")
	if err != nil || row.RemovalState != "failed" || !strings.Contains(row.RemovalError, "permission denied") {
		t.Fatalf("failed row = %+v err = %v", row, err)
	}
	if _, body := h.get(t, "/dashboard"); !strings.Contains(body, "cleanup failed") || !strings.Contains(body, "labic-7-2") {
		t.Fatal("dashboard does not show the failed runner removal")
	}
}

func TestRevokeAgentUnregistersRunnersAndRetries(t *testing.T) {
	h := capacityHarness(t)
	ctx := context.Background()
	agent := h.enrollPoolAgent(t, []string{"labic-linux-x64"}, 1)
	seedAgentRunner(t, h, agent.AgentID, "labic-7-1", "acme/one")
	form := url.Values{"csrf": {h.cookie(t, csrfCookie)}}

	h.github.removeErr = errors.New("permission denied")
	resp, _ := h.postFormBody(t, "/agents/"+strconv.FormatInt(agent.AgentID, 10)+"/revoke", form)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("revoke = %d", resp.StatusCode)
	}
	row, err := h.store.AgentRunner(ctx, agent.AgentID, "labic-7-1")
	if err != nil || row.RemovalState != "failed" || row.RemovalError == "" {
		t.Fatalf("after failed revoke = %+v err = %v", row, err)
	}
	_, body := h.get(t, "/dashboard")
	if !strings.Contains(body, "cleanup failed") || !strings.Contains(body, "Retry cleanup") {
		t.Fatal("dashboard has no runner cleanup retry")
	}
	if len(h.github.removed) != 0 {
		t.Fatalf("removed while failing = %+v", h.github.removed)
	}

	h.github.removeErr = nil
	resp, _ = h.postFormBody(t, "/agents/"+strconv.FormatInt(agent.AgentID, 10)+"/runners/labic-7-1/cleanup", form)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("retry cleanup = %d", resp.StatusCode)
	}
	row, err = h.store.AgentRunner(ctx, agent.AgentID, "labic-7-1")
	if err != nil || row.RemovalState != "removed" {
		t.Fatalf("after retry = %+v err = %v", row, err)
	}
	if len(h.github.removed) != 1 || h.github.removed[0] != "10:acme/one:labic-7-1" {
		t.Fatalf("removed = %+v", h.github.removed)
	}
	if _, body := h.get(t, "/dashboard"); strings.Contains(body, "cleanup failed") {
		t.Fatal("dashboard still shows cleanup failed after retry")
	}
	// Retrying a missing runner or without CSRF fails cleanly.
	if resp, _ := h.postFormBody(t, "/agents/"+strconv.FormatInt(agent.AgentID, 10)+"/runners/labic-7-1/cleanup",
		url.Values{"csrf": {"bad"}}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("bad csrf = %d", resp.StatusCode)
	}
}

func TestRevokeAgentUnregistersOnSuccess(t *testing.T) {
	h := capacityHarness(t)
	ctx := context.Background()
	agent := h.enrollPoolAgent(t, []string{"labic-linux-x64"}, 1)
	seedAgentRunner(t, h, agent.AgentID, "labic-7-1", "acme/one")
	form := url.Values{"csrf": {h.cookie(t, csrfCookie)}}
	resp, _ := h.postFormBody(t, "/agents/"+strconv.FormatInt(agent.AgentID, 10)+"/revoke", form)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("revoke = %d", resp.StatusCode)
	}
	if len(h.github.removed) != 1 {
		t.Fatalf("removed = %+v", h.github.removed)
	}
	row, _ := h.store.AgentRunner(ctx, agent.AgentID, "labic-7-1")
	if row.RemovalState != "removed" {
		t.Fatalf("row = %+v", row)
	}
}
