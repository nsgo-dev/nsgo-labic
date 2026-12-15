package store

import (
	"context"
	"testing"
	"time"
)

func TestMemoryPruneWebhookDeliveries(t *testing.T) {
	st := NewMemory()
	ctx := context.Background()
	now := time.Now()
	if ok, err := st.InsertWebhookDelivery(ctx, "old", "workflow_job", now.Add(-31*24*time.Hour)); err != nil || !ok {
		t.Fatalf("insert old = %v %v", ok, err)
	}
	if ok, err := st.InsertWebhookDelivery(ctx, "new", "workflow_job", now); err != nil || !ok {
		t.Fatalf("insert new = %v %v", ok, err)
	}
	if ok, _ := st.InsertWebhookDelivery(ctx, "new", "workflow_job", now); ok {
		t.Fatal("duplicate recent delivery was accepted")
	}
	removed, err := st.PruneWebhookDeliveries(ctx, now.Add(-30*24*time.Hour))
	if err != nil || removed != 1 {
		t.Fatalf("prune = %d err = %v", removed, err)
	}
	if ok, _ := st.InsertWebhookDelivery(ctx, "new", "workflow_job", now); ok {
		t.Fatal("recent delivery lost its dedup after prune")
	}
	if ok, _ := st.InsertWebhookDelivery(ctx, "old", "workflow_job", now); !ok {
		t.Fatal("expired delivery was not pruned")
	}
}
