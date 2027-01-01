package store

import (
	"errors"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

func TestPostgresStoreRelease(t *testing.T) {
	st := testStore(t)
	ctx, now := t.Context(), time.Now()
	u, err := st.UpsertUser(ctx, 851, "release-owner", "", "")
	if err != nil {
		t.Fatal(err)
	}
	w, err := st.PersonalWorkspace(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	tr, err := st.CreateBuildTrigger(ctx, BuildTrigger{WorkspaceID: w.ID, UserID: u.ID, RepositoryGitHubID: 5, RefKind: RefTag, Pattern: "v*", Target: "ios", Channel: "store", AppDir: ".", Pool: PoolPlatform, SigningPolicy: cloudapi.SigningRequired, StoreApp: "dev.example.notes", PublishKey: "sealed"})
	if err != nil {
		t.Fatal(err)
	}
	create := func(delivery, tag string) Build {
		b, err := st.CreateBuild(ctx, Build{WorkspaceID: w.ID, UserID: u.ID, RepositoryGitHubID: 5, Repository: "org/notes", AppDir: tr.AppDir, Target: tr.Target, Channel: tr.Channel, Pool: tr.Pool, HostOS: OSMacOS, Ref: tag, RefKind: RefTag, OnPush: true, TriggerID: tr.ID, DeliveryID: delivery, Publication: "pending", SigningPolicy: tr.SigningPolicy}, BuildLimits{Credits: -1, Builds: -1, MaxMinutes: 5}, MonthStart(now), now)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SetBuildSigning(ctx, b.ID, cloudapi.SigningSigned, nil); err != nil {
			t.Fatal(err)
		}
		if _, _, err = st.FinishBuild(ctx, b.ID, BuildSucceeded, "", now); err != nil {
			t.Fatal(err)
		}
		return b
	}
	b := create("delivery1", "v1.2.3")
	for _, change := range []func(*BuildTrigger){
		func(x *BuildTrigger) { x.WorkspaceID++ }, func(x *BuildTrigger) { x.RepositoryGitHubID++ }, func(x *BuildTrigger) { x.StoreApp += "wrong" }, func(x *BuildTrigger) { x.AppDir = "other" }, func(x *BuildTrigger) { x.Target = "android_arm64" },
	} {
		other := tr
		change(&other)
		if found, _, e := st.ClaimScopedPublication(ctx, other); e != nil || found.ID != 0 {
			t.Fatalf("unauthorized claim %d: %v", found.ID, e)
		}
	}
	got, key, err := st.ClaimScopedPublication(ctx, tr)
	if err != nil || got.ID != b.ID || key.StoreApp != tr.StoreApp || key.PublishKey != tr.PublishKey {
		t.Fatalf("claim %d %v", got.ID, err)
	}
	other := tr
	other.StoreApp = "dev.example.other"
	if e := st.FinishScopedPublication(ctx, other, b.ID, "submitted"); !errors.Is(e, ErrConflict) {
		t.Fatalf("wrong app finish: %v", e)
	}
	if e := st.FinishScopedPublication(ctx, tr, b.ID, "pending"); e == nil {
		t.Fatal("accepted replay")
	}
	if err = st.FinishScopedPublication(ctx, tr, b.ID, "submitted"); err != nil {
		t.Fatal(err)
	}
	fresh, err := st.BuildByID(ctx, w.ID, b.ID)
	if err != nil || fresh.Publication != "submitted" {
		t.Fatal("missing submission", err)
	}
	create("delivery2", "v1.2.3")
	if b, _, err := st.ClaimPublication(ctx, "ios"); err != nil || b.ID != 0 {
		t.Fatal("duplicate submission", err)
	}
	create("delivery3", "v1.2.4")
	if _, err = st.DeleteBuildTrigger(ctx, w.ID, tr.ID); err != nil {
		t.Fatal(err)
	}
	if b, _, err := st.ClaimPublication(ctx, "ios"); err != nil || b.ID != 0 {
		t.Fatal("revoked release", err)
	}
	tr.AppDir, tr.Pattern = "examples/gallery", "examples/gallery/v*"
	tr, err = st.CreateBuildTrigger(ctx, tr)
	if err != nil {
		t.Fatal(err)
	}
	create("delivery4", "examples/gallery/v1.2.3")
	if b, _, err := st.ClaimPublication(ctx, "ios"); err != nil || b.ID != 0 {
		t.Fatal("reconnecting with a different tag scope replayed a published version", err)
	}
	next := create("delivery5", "examples/gallery/v1.2.5")
	if b, _, err := st.ClaimPublication(ctx, "ios"); err != nil || b.ID != next.ID {
		t.Fatal("missing next scoped release", err)
	}
}
