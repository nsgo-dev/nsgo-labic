package server

import (
	"context"
	"testing"
	"time"
)

func TestWebhookHandlerPrunesExpiredDeliveries(t *testing.T) {
	h := capacityHarness(t)
	base := time.Now()
	h.app.now = func() time.Time { return base }
	payload := webhookJob("queued", 96001, []string{"self-hosted", "linux"}, "", "")
	if resp, _ := h.postWebhook(t, "workflow_job", "old-delivery", payload); resp.StatusCode != 202 {
		t.Fatalf("first webhook = %d", resp.StatusCode)
	}
	// Advance beyond the default 30 day retention window and deliver again.
	h.app.now = func() time.Time { return base.Add(31 * 24 * time.Hour) }
	if resp, _ := h.postWebhook(t, "workflow_job", "new-delivery", payload); resp.StatusCode != 202 {
		t.Fatalf("second webhook = %d", resp.StatusCode)
	}
	// The expired id was pruned and can be inserted again; the new id is kept.
	if ok, err := h.store.InsertWebhookDelivery(context.Background(), "new-delivery", "workflow_job", base); err != nil || ok {
		t.Fatalf("recent delivery is not deduplicated: ok=%v err=%v", ok, err)
	}
	if ok, err := h.store.InsertWebhookDelivery(context.Background(), "old-delivery", "workflow_job", base); err != nil || !ok {
		t.Fatalf("expired delivery was not pruned: ok=%v err=%v", ok, err)
	}
}
