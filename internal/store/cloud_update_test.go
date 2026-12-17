package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestMemoryUpdateCloudAccount(t *testing.T) {
	st := NewMemory()
	ctx := context.Background()
	alice, err := st.UpsertUser(ctx, 1, "alice", "Alice", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUser(ctx, 2, "bob", "Bob", "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	created, err := st.CreateCloudAccount(ctx, alice.ID, "gcp-builder", "demo", "us-central1-a",
		"e2-standard-4", "projects/demo/global/images/runner", "", "", []byte("old-secret"), now)
	if err != nil {
		t.Fatal(err)
	}
	later := now.Add(time.Hour)
	updated, err := st.UpdateCloudAccount(ctx, alice.ID, created.ID, "gcp-renamed", "demo-two",
		"us-central1-b", "e2-small", "projects/demo-two/global/images/runner-two",
		"global/networks/default", "default", []byte("new-secret"), later)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != "gcp-renamed" || updated.Project != "demo-two" || updated.Zone != "us-central1-b" ||
		updated.MachineType != "e2-small" || updated.Image != "projects/demo-two/global/images/runner-two" ||
		updated.Network != "global/networks/default" || updated.Subnet != "default" ||
		updated.LastValidatedAt == nil || !updated.LastValidatedAt.Equal(later) {
		t.Fatalf("updated = %+v", updated)
	}
	_, secret, err := st.CloudAccountCredentials(ctx, alice.ID, created.ID)
	if err != nil || string(secret) != "new-secret" {
		t.Fatalf("secret = %q err = %v", secret, err)
	}
	if _, err := st.UpdateCloudAccount(ctx, bob.ID, created.ID, "x", "x", "x", "x", "x", "", "", []byte("x"), later); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob updated alice's account: %v", err)
	}
	if _, err := st.RevokeCloudAccount(ctx, alice.ID, created.ID, later); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateCloudAccount(ctx, alice.ID, created.ID, "x", "x", "x", "x", "x", "", "", []byte("x"), later); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked account can be updated: %v", err)
	}
}

func TestPostgresUpdateCloudAccount(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	alice, err := st.UpsertUser(ctx, 1, "alice", "Alice", "")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UpsertUser(ctx, 2, "bob", "Bob", "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	created, err := st.CreateCloudAccount(ctx, alice.ID, "gcp-builder", "demo", "us-central1-a",
		"e2-standard-4", "projects/demo/global/images/runner", "", "", []byte("old-secret"), now)
	if err != nil {
		t.Fatal(err)
	}
	later := now.Add(time.Hour)
	updated, err := st.UpdateCloudAccount(ctx, alice.ID, created.ID, "gcp-renamed", "demo-two",
		"us-central1-b", "e2-small", "projects/demo-two/global/images/runner-two",
		"global/networks/default", "default", []byte("new-secret"), later)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != "gcp-renamed" || updated.Project != "demo-two" || updated.Zone != "us-central1-b" ||
		updated.MachineType != "e2-small" || updated.Image != "projects/demo-two/global/images/runner-two" ||
		updated.Network != "global/networks/default" || updated.Subnet != "default" ||
		updated.LastValidatedAt == nil || !updated.LastValidatedAt.Equal(later) {
		t.Fatalf("updated = %+v", updated)
	}
	_, secret, err := st.CloudAccountCredentials(ctx, alice.ID, created.ID)
	if err != nil || string(secret) != "new-secret" {
		t.Fatalf("secret = %q err = %v", secret, err)
	}
	if _, err := st.UpdateCloudAccount(ctx, bob.ID, created.ID, "x", "x", "x", "x", "x", "", "", []byte("x"), later); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob updated alice's account: %v", err)
	}
	if _, err := st.RevokeCloudAccount(ctx, alice.ID, created.ID, later); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateCloudAccount(ctx, alice.ID, created.ID, "x", "x", "x", "x", "x", "", "", []byte("x"), later); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked account can be updated: %v", err)
	}
}
