package server

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/config"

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

func TestAutomaticProjectConnection(t *testing.T) {
	h := newAPIHarness(t, func(b *config.Builds) { b.Publishing = true })
	h.github.repos["alice-token"][10][0].Permissions.Push = true
	h.github.contents = map[string]string{"nsgo.yaml": "id: dev.example.chat\nversion: 2.1.0\n"}
	ctx := t.Context()
	c := h.client(t, h.alice, cloudapi.ScopeRelease)
	w := apiID(h.team.ID)
	in := cloudapi.ProjectRequest{RepositoryID: "101", Target: "android_arm64"}
	project, err := c.ConnectProject(ctx, w, in)
	h.must(t, err)
	in.Commit = project.Commit
	in.Android = &cloudapi.UploadKey{File: jksFile("pass"), Password: "pass"}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	h.must(t, err)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	h.must(t, err)
	raw, err := json.Marshal(map[string]string{"type": "service_account", "client_email": "publisher@example.iam.gserviceaccount.com", "token_uri": "https://oauth2.googleapis.com/token", "private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))})
	h.must(t, err)
	in.Publish = &cloudapi.StoreGrant{Key: raw}
	for range 2 {
		result, err := c.ConnectProject(ctx, w, in)
		h.must(t, err)
		if !result.Automatic || !result.Ready || !result.SigningAvailable {
			t.Fatal("not connected")
		}
	}
	triggers, err := h.store.BuildTriggers(ctx, h.team.ID)
	h.must(t, err)
	if len(triggers) != 1 || triggers[0].StoreApp != "dev.example.chat" || triggers[0].Pattern != "v*" || triggers[0].SigningPolicy != cloudapi.SigningRequired {
		t.Fatal("incorrect publishing trigger")
	}
}

func TestScopedPublisherProject(t *testing.T) {
	h := newAPIHarness(t, nil)
	h.github.repos["alice-token"][10][0].Permissions.Push = true
	h.github.contents = map[string]string{"examples/chat/nsgo.yaml": "id: dev.example.chat\nversion: 2.0.0\n"}
	h.app.cfg.Builds.Publishers = []config.Publisher{{Workspace: h.team.ID, Repository: 101, Directory: "examples/chat", App: "dev.example.chat", Target: "android_arm64"}}
	c := h.client(t, h.alice, cloudapi.ScopeRelease)
	in := cloudapi.ProjectRequest{RepositoryID: "101", AppDir: "examples/chat", Target: "android_arm64"}
	for _, id := range []string{"dev.example.chat", "dev.example.other"} {
		h.github.contents["examples/chat/nsgo.yaml"] = "id: " + id + "\nversion: 2.0.0\n"
		project, err := c.ConnectProject(t.Context(), apiID(h.team.ID), in)
		h.must(t, err)
		if project.PublishingAvailable != (id == "dev.example.chat") {
			t.Fatalf("incorrect availability for %s", id)
		}
	}
}

func TestUploadRequiresBoundCandidate(t *testing.T) {
	h := newAPIHarness(t, nil)
	ctx := t.Context()
	b := h.newBuild(t)
	in := cloudapi.ProjectRequest{Target: "ios", UploadBuild: apiID(b.ID), Commit: b.CommitSHA}
	_, err := h.client(t, h.alice, cloudapi.ScopeBuild).ConnectProject(ctx, apiID(h.team.ID), in)
	wantCode(t, "missing release grant", err, cloudapi.CodeForbiddenScope)
	c := h.client(t, h.alice, cloudapi.ScopeRelease)
	_, err = c.ConnectProject(ctx, apiID(h.team.ID), in)
	wantCode(t, "not signed", err, cloudapi.CodeInvalidField)
	in.Publish = &cloudapi.StoreGrant{Notes: "replace"}
	_, err = c.ConnectProject(ctx, apiID(h.team.ID), in)
	wantCode(t, "mixed request", err, cloudapi.CodeInvalidField)
}

func TestReviewCorrectionConsent(t *testing.T) {
	h := newAPIHarness(t, nil)
	ctx := t.Context()
	b := h.newBuild(t)
	in := cloudapi.ProjectRequest{Target: "ios", Commit: b.CommitSHA, Correction: &cloudapi.ReviewCorrection{Build: apiID(b.ID), Notes: "Updated review notes."}}
	_, err := h.client(t, h.alice, cloudapi.ScopeBuild).ConnectProject(ctx, apiID(h.team.ID), in)
	wantCode(t, "missing release grant", err, cloudapi.CodeForbiddenScope)
	c := h.client(t, h.alice, cloudapi.ScopeRelease)
	_, err = c.ConnectProject(ctx, apiID(h.team.ID), in)
	wantCode(t, "confirmation required", err, cloudapi.CodeInvalidField)
	in.Correction.Confirm = true
	_, err = c.ConnectProject(ctx, apiID(h.team.ID), in)
	wantCode(t, "not a rejected submission", err, cloudapi.CodeInvalidField)
	in.UploadBuild = apiID(b.ID)
	_, err = c.ConnectProject(ctx, apiID(h.team.ID), in)
	wantCode(t, "cannot combine with an upload", err, cloudapi.CodeInvalidField)
}
