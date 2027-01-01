package server

import (
	"testing"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/signing"
)

func TestProjectConnection(t *testing.T) {
	h := newAPIHarness(t, nil)
	h.github.repos["alice-token"][10][0].Permissions.Push = true
	ctx := t.Context()
	h.github.contents = map[string]string{"examples/chat/nsgo.yaml": "id: dev.example.chat\nversion: 1.2.3\nbuild_number: 4\n"}
	c := h.client(t, h.alice, cloudapi.ScopeRelease)
	w := apiID(h.team.ID)
	in := cloudapi.ProjectRequest{RepositoryID: "101", AppDir: "examples/chat", Target: "android_arm64"}
	preview, err := c.ConnectProject(ctx, w, in)
	h.must(t, err)
	if preview.Identifier != "dev.example.chat" || preview.Tag != "examples/chat/v1.2.3" || preview.Ready {
		t.Fatalf("preview %+v", preview)
	}
	in.Commit = preview.Commit
	in.Android = &cloudapi.UploadKey{File: jksFile("pass"), Password: "wrong"}
	if _, err = c.ConnectProject(ctx, w, in); err == nil {
		t.Fatal("bad password accepted")
	}
	keys, err := h.store.BuildSecrets(ctx, h.team.ID, 101)
	h.must(t, err)
	if len(keys) != 0 {
		t.Fatal("saved an invalid key")
	}
	in.Android.Password = "pass"
	for range 2 {
		result, err := c.ConnectProject(ctx, w, in)
		h.must(t, err)
		if !result.Ready || result.Automatic {
			t.Fatalf("result %+v", result)
		}
	}
	rules, err := h.store.SigningRules(ctx, h.team.ID)
	h.must(t, err)
	keys, err = h.store.BuildSecrets(ctx, h.team.ID, 101)
	h.must(t, err)
	if len(keys) != 1 || keys[0].Kind != signing.AndroidKeystore || len(rules) != 1 || rules[0].Pattern != preview.Tag {
		t.Fatal("unexpected signing setup")
	}
	in.Commit = "stale"
	if _, err = c.ConnectProject(ctx, w, in); err == nil {
		t.Fatal("stale commit accepted")
	}
}

func TestBuildChecksAuthorizedCommit(t *testing.T) {
	h := newAPIHarness(t, nil)
	c := h.client(t, h.alice, cloudapi.ScopeBuild)
	req := cloudapi.StartBuild{RepositoryID: "101", Target: "linux_x64", Ref: "main", ExpectedCommit: "changed"}
	if _, err := c.StartBuild(t.Context(), apiID(h.team.ID), req, cloudapi.NewIdempotencyKey()); cloudapi.CodeOf(err) != cloudapi.CodeInvalidField {
		t.Fatalf("moved ref: %v", err)
	}
}
