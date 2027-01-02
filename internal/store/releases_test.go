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
	task, err := st.ClaimReview(ctx)
	if err != nil || task.BuildID != b.ID || task.Trigger.ID != tr.ID || task.Version != "1.2.3" {
		t.Fatal("wrong review", task.BuildID, err)
	}
	if other, e := st.ClaimReview(ctx); e != nil || other.BuildID != 0 {
		t.Fatal("duplicate read lease", e)
	}
	task.Identity = "8"
	if err = st.SaveReview(ctx, task, "in_review"); err != nil {
		t.Fatal(err)
	}
	if err = st.SaveReview(ctx, task, "released"); !errors.Is(err, ErrConflict) {
		t.Fatal("stale result changed review", err)
	}
	fresh, err = st.BuildByID(ctx, w.ID, b.ID)
	if err != nil || fresh.Publication != "submitted" || fresh.Review != "in_review" || fresh.ReviewCheckedAt == nil {
		t.Fatal("lost store state or publisher receipt", err)
	}
	if _, err = st.pool.Exec(ctx, "update store_submissions set check_after=now() where build_id=$1", b.ID); err != nil {
		t.Fatal(err)
	}
	task, err = st.ClaimReview(ctx)
	if err != nil || task.Identity != "8" {
		t.Fatal("lost build identity", err)
	}
	create("delivery2", "v1.2.3")
	if b, _, err := st.ClaimPublication(ctx, "ios"); err != nil || b.ID != 0 {
		t.Fatal("duplicate submission", err)
	}
	create("delivery3", "v1.2.4")
	if _, err = st.DeleteBuildTrigger(ctx, w.ID, tr.ID); err != nil {
		t.Fatal(err)
	}
	if err = st.SaveReview(ctx, task, "released"); !errors.Is(err, ErrConflict) {
		t.Fatal("revoked result accepted", err)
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

func TestCandidateRetry(t *testing.T) {
	tr := BuildTrigger{AppDir: "examples/app", Pattern: "examples/app/v*", Target: "ios"}
	const prefix = "examples/app/v1.2.3-build."
	for _, suffix := range []string{"6", "6.1", "6.999999999"} {
		if v, n := tr.Candidate(prefix + suffix); v != "1.2.3" || n != "6" || tr.ReleaseVersion(prefix+suffix) != "" {
			t.Errorf("%q: version %q, build %q", suffix, v, n)
		}
	}
	for _, suffix := range []string{"6.", "6.0", "6.01", "6.x", "6.1.2", ".1", "06.1", "6.1000000000"} {
		if v, _ := tr.Candidate(prefix + suffix); v != "" {
			t.Errorf("accepted %q", suffix)
		}
	}
}

func TestPostgresCandidateUpload(t *testing.T) {
	st := testStore(t)
	ctx, now := t.Context(), time.Now()
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	u, e := st.UpsertUser(ctx, 852, "uploader", "", "")
	must(e)
	w, e := st.PersonalWorkspace(ctx, u.ID)
	must(e)
	tr, e := st.CreateBuildTrigger(ctx, BuildTrigger{WorkspaceID: w.ID, UserID: u.ID, RepositoryGitHubID: 5, RefKind: RefTag, Pattern: "examples/app/v*", Target: "ios", Channel: "store", AppDir: "examples/app", Pool: PoolSelf, SigningPolicy: cloudapi.SigningRequired, StoreApp: "dev.example.app", PublishKey: "sealed"})
	must(e)
	for _, tag := range []string{"examples/app/v1.2.3", "v1.2.3-build.5", "examples/app/v1.2.3-build.0", "examples/app/v1.2.3-build.05", "examples/app/v1.2.3-build.5.x"} {
		if v, _ := tr.Candidate(tag); v != "" {
			t.Fatal(tag)
		}
	}
	create := func(suffix string) Build {
		b, e := st.CreateBuild(ctx, Build{WorkspaceID: w.ID, UserID: u.ID, RepositoryGitHubID: 5, Repository: "org/app", AppDir: tr.AppDir, Target: tr.Target, Channel: tr.Channel, Pool: tr.Pool, HostOS: OSMacOS, Ref: "examples/app/v1.2.3-build.5" + suffix, CommitSHA: "abc", RefKind: RefTag, SigningPolicy: tr.SigningPolicy}, BuildLimits{Credits: -1, Builds: -1, MaxMinutes: 5}, MonthStart(now), now)
		must(e)
		if _, e = st.QueueUpload(ctx, b, tr); !errors.Is(e, ErrConflict) {
			t.Fatal("unsigned build accepted", e)
		}
		must(st.SetBuildSigning(ctx, b.ID, cloudapi.SigningSigned, nil))
		_, _, e = st.FinishBuild(ctx, b.ID, BuildSucceeded, "", now)
		must(e)
		return b
	}
	b := create(".1")
	bad := tr
	bad.UserID++
	if _, e = st.QueueUpload(ctx, b, bad); !errors.Is(e, ErrConflict) {
		t.Fatal("wrong user", e)
	}
	for range 2 {
		state, e := st.QueueUpload(ctx, b, tr)
		must(e)
		if state != "upload_pending" {
			t.Fatal(state)
		}
	}
	if _, e = st.QueueUpload(ctx, create(""), tr); !errors.Is(e, ErrConflict) {
		t.Fatal("duplicate binary", e)
	}
	if got, _, e := st.ClaimScopedPublication(ctx, tr); e != nil || got.ID != 0 {
		t.Fatal("legacy claim", e)
	}
	bad = tr
	bad.StoreApp += "x"
	if got, _, e := st.ClaimUpload(ctx, bad); e != nil || got.ID != 0 {
		t.Fatal("scope", e)
	}
	got, key, e := st.ClaimUpload(ctx, tr)
	must(e)
	if got.ID != b.ID || key.ID != tr.ID || got.Publication != "uploading" {
		t.Fatal(got.ID, key.ID, got.Publication)
	}
	if again, _, e := st.ClaimUpload(ctx, tr); e != nil || again.ID != 0 {
		t.Fatal("repeated claim", e)
	}
	if e = st.FinishScopedPublication(ctx, tr, b.ID, "submitted"); !errors.Is(e, ErrConflict) {
		t.Fatal("invalid state", e)
	}
	for range 2 {
		must(st.FinishScopedPublication(ctx, tr, b.ID, "uploaded"))
	}
	review, e := st.ClaimReview(ctx)
	must(e)
	if review.BuildID != b.ID || review.Identity != "5" || review.Version != "1.2.3" {
		t.Fatal("candidate not pinned", review.BuildID)
	}
	if _, e = st.ReserveCorrection(ctx, b.ID, u.ID); !errors.Is(e, ErrConflict) {
		t.Fatal("unreviewed candidate", e)
	}
	must(st.SaveReview(ctx, review, "rejected"))
	if _, e = st.ReserveCorrection(ctx, b.ID, u.ID+1); !errors.Is(e, ErrConflict) {
		t.Fatal("wrong owner", e)
	}
	correction, e := st.ReserveCorrection(ctx, b.ID, u.ID)
	must(e)
	if _, e = st.ReserveCorrection(ctx, b.ID, u.ID); !errors.Is(e, ErrConflict) {
		t.Fatal("concurrent resubmission", e)
	}
	must(st.SaveReview(ctx, correction, "waiting_for_review"))
	stable, e := st.CreateBuild(ctx, Build{WorkspaceID: w.ID, UserID: u.ID, RepositoryGitHubID: 5, Repository: "org/app", AppDir: tr.AppDir, Target: tr.Target, Channel: tr.Channel, Pool: tr.Pool, HostOS: OSMacOS, Ref: "examples/app/v1.2.3", CommitSHA: "abc", RefKind: RefTag, SigningPolicy: tr.SigningPolicy, OnPush: true, TriggerID: tr.ID, DeliveryID: "formal", Publication: "pending"}, BuildLimits{Credits: -1, Builds: -1, MaxMinutes: 5}, MonthStart(now), now)
	must(e)
	must(st.SetBuildSigning(ctx, stable.ID, cloudapi.SigningSigned, nil))
	_, _, e = st.FinishBuild(ctx, stable.ID, BuildSucceeded, "", now)
	must(e)
	if got, _, e := st.ClaimScopedPublication(ctx, tr); e != nil || got.ID != 0 {
		t.Fatal("release tag would resubmit the reviewed candidate", e)
	}
	stable, e = st.BuildByID(ctx, w.ID, stable.ID)
	must(e)
	if stable.Publication != "duplicate" {
		t.Fatal("missing duplicate receipt", stable.Publication)
	}
	if _, e = st.ReserveCorrection(ctx, b.ID, u.ID); !errors.Is(e, ErrConflict) {
		t.Fatal("already waiting for review", e)
	}
	state, e := st.QueueUpload(ctx, b, tr)
	must(e)
	if state != "uploaded" {
		t.Fatal(state)
	}
}
