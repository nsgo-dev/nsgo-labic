package store

import (
	"context"
	"testing"
	"time"
)

func TestPostgresPruneWebhookDeliveries(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	now := time.Now()
	if ok, err := st.InsertWebhookDelivery(ctx, "old", "workflow_job", now.Add(-31*24*time.Hour)); err != nil || !ok {
		t.Fatalf("old = %v %v", ok, err)
	}
	if ok, err := st.InsertWebhookDelivery(ctx, "new", "workflow_job", now); err != nil || !ok {
		t.Fatalf("new = %v %v", ok, err)
	}
	if ok, _ := st.InsertWebhookDelivery(ctx, "new", "workflow_job", now); ok {
		t.Fatal("duplicate accepted")
	}
	removed, err := st.PruneWebhookDeliveries(ctx, now.Add(-30*24*time.Hour))
	if err != nil || removed != 1 {
		t.Fatalf("prune = %d err = %v", removed, err)
	}
	if ok, _ := st.InsertWebhookDelivery(ctx, "new", "workflow_job", now); ok {
		t.Fatal("recent lost dedup")
	}
	if ok, _ := st.InsertWebhookDelivery(ctx, "old", "workflow_job", now); !ok {
		t.Fatal("old not pruned")
	}
}
