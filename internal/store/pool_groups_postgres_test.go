package store

import (
	"context"
	"testing"
)

func TestPostgresPoolGroups(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	user, _ := st.UpsertUser(ctx, 860, "grouper", "Group", "")
	other, _ := st.UpsertUser(ctx, 861, "other", "Other", "")
	g1, err := st.CreateAgentGroup(ctx, user.ID, "builders")
	if err != nil {
		t.Fatal(err)
	}
	g2, err := st.CreateAgentGroup(ctx, user.ID, "deployers")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := st.CreateAgentGroup(ctx, other.ID, "foreign")
	if err != nil {
		t.Fatal(err)
	}
	group, err := st.SetPoolGroup(ctx, user.ID, "acme/one", "linux,self-hosted", g1.ID)
	if err != nil || group.ID == 0 || group.GroupName != "builders" {
		t.Fatalf("set = %+v err = %v", group, err)
	}
	updated, err := st.SetPoolGroup(ctx, user.ID, "acme/one", "linux,self-hosted", g2.ID)
	if err != nil || updated.ID != group.ID || updated.GroupID != g2.ID {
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
	if _, err := st.PoolGroupFor(ctx, user.ID, "acme/two", "linux"); err != ErrNotFound {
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
		t.Fatalf("after delete error = %v", err)
	}
}
