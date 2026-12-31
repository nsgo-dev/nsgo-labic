package server

import (
	"context"
	"strings"
	"testing"
)

func TestQueuedJobForUnsyncedRepositoryShowsNotice(t *testing.T) {
	h := capacityHarness(t)
	ctx := context.Background()
	payload := webhookJob("queued", 71001, []string{"self-hosted", "linux"}, "", "")
	payload["repository"] = map[string]any{"full_name": "acme/new"}
	payload["workflow_job"].(map[string]any)["name"] = "deploy"
	if resp, _ := h.postWebhook(t, "workflow_job", "ignored-1", payload); resp.StatusCode != 202 {
		t.Fatalf("webhook = %d", resp.StatusCode)
	}
	// GitHub may redeliver the same job under a new delivery id.
	if resp, _ := h.postWebhook(t, "workflow_job", "ignored-2", payload); resp.StatusCode != 202 {
		t.Fatalf("second webhook = %d", resp.StatusCode)
	}
	if jobs, _ := h.store.JobsByUser(ctx, 1, 10); len(jobs) != 0 {
		t.Fatalf("ignored job created a job row: %+v", jobs)
	}
	ignored, err := h.store.IgnoredJobsByUser(ctx, 1, 10)
	if err != nil || len(ignored) != 1 {
		t.Fatalf("ignored jobs = %+v err = %v", ignored, err)
	}
	if ignored[0].Repository != "acme/new" || ignored[0].JobName != "deploy" || ignored[0].Occurrences != 2 ||
		ignored[0].Reason != "repository is not connected" {
		t.Fatalf("ignored job = %+v", ignored[0])
	}
	// An unknown installation is recorded without a user owner.
	ghost := webhookJob("queued", 71002, []string{"self-hosted", "linux"}, "", "")
	ghost["repository"] = map[string]any{"full_name": "ghost/repo"}
	ghost["installation"] = map[string]any{"id": 999}
	if resp, _ := h.postWebhook(t, "workflow_job", "ignored-3", ghost); resp.StatusCode != 202 {
		t.Fatalf("ghost webhook = %d", resp.StatusCode)
	}
	_, overview := h.get(t, "/dashboard")
	if !strings.Contains(overview, "1 queued job") || !strings.Contains(overview, `href="/jobs#ignored"`) {
		t.Fatal("the overview does not say that a job is ignored")
	}
	_, body := h.get(t, "/jobs")
	for _, want := range []string{"Ignored jobs", "acme/new", "deploy", "Repository is not connected", "2 times", "Connect the repository"} {
		if !strings.Contains(body, want) {
			t.Fatalf("dashboard is missing %q", want)
		}
	}
	if strings.Contains(body, "ghost/repo") {
		t.Fatal("anonymous ignored job is visible to the user")
	}
	events, _ := h.store.AuditByUser(ctx, 1, 20)
	found := false
	for _, event := range events {
		if event.Action == "job_ignored" && event.Subject == "acme/new" {
			found = true
		}
	}
	if !found {
		t.Fatal("ignored job was not audited")
	}
}
