package store

import (
	"context"
	"testing"
)

func TestMemoryPoolGroups(t *testing.T) {
	st := NewMemory()
	ctx := context.Background()
	user, _ := st.UpsertUser(ctx, 1, "alice", "Alice", "")
	other, _ := st.UpsertUser(ctx, 2, "bob", "Bob", "")
	g1, _ := st.CreateAgentGroup(ctx, user.ID, "builders")
	g2, _ := st.CreateAgentGroup(ctx, user.ID, "deployers")
	foreign, _ := st.CreateAgentGroup(ctx, other.ID, "foreign")
	group, err := st.SetPoolGroup(ctx, user.ID, "acme/one", "linux,self-hosted", g1.ID)
	if err != nil || group.GroupID != g1.ID || group.GroupName != "builders" {
		t.Fatalf("set = %+v err = %v", group, err)
	}
	updated, err := st.SetPoolGroup(ctx, user.ID, "acme/one", "linux,self-hosted", g2.ID)
	if err != nil || updated.ID != group.ID || updated.GroupID != g2.ID || updated.GroupName != "deployers" {
		t.Fatalf("update = %+v err = %v", updated, err)
	}
	list, err := st.PoolGroupsByUser(ctx, user.ID)
	if err != nil || len(list) != 1 || list[0].GroupName != "deployers" {
		t.Fatalf("list = %+v err = %v", list, err)
	}
	gid, err := st.PoolGroupFor(ctx, user.ID, "acme/one", "linux,self-hosted")
	if err != nil || gid != g2.ID {
		t.Fatalf("for = %d err = %v", gid, err)
	}
	if _, err := st.PoolGroupFor(ctx, user.ID, "acme/two", "linux,self-hosted"); err != ErrNotFound {
		t.Fatalf("missing lookup error = %v", err)
	}
	if _, err := st.SetPoolGroup(ctx, user.ID, "acme/two", "linux", foreign.ID); err != ErrNotFound {
		t.Fatalf("foreign group error = %v", err)
	}
	if err := st.DeletePoolGroup(ctx, other.ID, group.ID); err != ErrNotFound {
		t.Fatalf("foreign delete error = %v", err)
	}
	if err := st.DeletePoolGroup(ctx, user.ID, group.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PoolGroupFor(ctx, user.ID, "acme/one", "linux,self-hosted"); err != ErrNotFound {
		t.Fatalf("lookup after delete error = %v", err)
	}
}
