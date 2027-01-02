package server

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/publish"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func TestStoreReleaseTags(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	ctx := context.Background()
	user, err := h.store.UserByLogin(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"ios", "android_arm64"} {
		_, err := h.store.CreateBuildTrigger(ctx, store.BuildTrigger{WorkspaceID: h.workspaceID, RepositoryGitHubID: 101, UserID: user.ID, RefKind: store.RefTag, Pattern: "v*", Target: target, Channel: "store", StoreApp: "dev.example.app"})
		if err != nil {
			t.Fatal(err)
		}
	}
	for ref, count := range map[string]int{"v1.2.3": 2, "v0.0.1": 2, "v1.2": 0, "v1.2.3-beta.1": 0, "v1.02.3": 0, "vhello": 0, "v1.2.3/other": 0} {
		got, err := h.app.matchingTriggers(ctx, store.PushEvent{RepositoryGitHubID: 101, RefKind: store.RefTag, Ref: ref, ReceivedAt: time.Now()})
		if err != nil || len(got) != count {
			t.Errorf("tag %s: %d, %v", ref, len(got), err)
		}
	}
	if r, _ := h.postWebhook(t, "push", "branch", pushOf("refs/heads/v1.2.3", strings.Repeat("a", 40))); r.StatusCode != http.StatusAccepted {
		t.Fatal(r.StatusCode)
	}
	builds, err := h.store.BuildsByWorkspace(ctx, h.workspaceID, store.BuildFilter{Limit: 10})
	if err != nil || len(builds) != 0 {
		t.Fatal("a branch started a store release")
	}
}

func TestEnableStoreRelease(t *testing.T) {
	t.Run("repository", func(t *testing.T) { testEnableStoreRelease(t, ".", "") })
	t.Run("directory", func(t *testing.T) { testEnableStoreRelease(t, "examples/gallery", "examples/gallery/") })
}

func testEnableStoreRelease(t *testing.T, dir, prefix string) {
	h := buildHarnessWith(t, "", "starter", func(b *config.Builds) { b.Publishing = true })
	h.platformHost(t)
	h.github.repos["alice-token"][10][0].Permissions.Push = true
	ctx := t.Context()
	apple, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	google, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	key := func(k any) string {
		pk, err := x509.MarshalPKCS8PrivateKey(k)
		if err != nil {
			t.Fatal(err)
		}
		return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pk}))
	}
	send := func(consent bool, tokenURI string) int {
		t.Helper()
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		fields := h.form(t, url.Values{"ios_id": {"dev.example.notes"}, "android_arm64_id": {"dev.example.notes"}, "locale": {"en-US"}, "notes": {"New features in {version}"}})
		fields.Set("app_dir", dir)
		if prefix != "" {
			fields.Set("tag_scope", "directory")
		}
		if consent {
			fields.Set("confirm", "release")
		}
		for k, v := range fields {
			if err := form.WriteField(k, v[0]); err != nil {
				t.Fatal(err)
			}
		}
		for target, cred := range map[string]map[string]string{
			"ios":           {"key_id": "ABC1234567", "issuer_id": "00000000-1111-2222-3333-444444444444", "key": key(apple)},
			"android_arm64": {"type": "service_account", "client_email": "publisher@example.iam.gserviceaccount.com", "token_uri": tokenURI, "private_key": key(google)},
		} {
			part, err := form.CreateFormFile(target+"_key", "store.json")
			if err != nil {
				t.Fatal(err)
			}
			if err = json.NewEncoder(part).Encode(cred); err != nil {
				t.Fatal(err)
			}
		}
		if err := form.Close(); err != nil {
			t.Fatal(err)
		}
		resp, err := h.client.Post(h.server.URL+"/releases", form.FormDataContentType(), &body)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || bytes.Contains(data, []byte("PRIVATE KEY")) {
			t.Fatal("invalid response or exposed key")
		}
		return resp.StatusCode
	}
	const endpoint = "https://oauth2.googleapis.com/token"
	if got := send(false, endpoint); got != 400 {
		t.Fatalf("no consent: %d", got)
	}
	if got := send(true, "https://example.org/token"); got != 400 {
		t.Fatalf("foreign token endpoint: %d", got)
	}
	if rows, _ := h.store.BuildTriggers(ctx, h.workspaceID); len(rows) != 0 {
		t.Fatal("partial authorization")
	}
	if got := send(true, endpoint); got != 303 {
		t.Fatalf("dual binding: %d", got)
	}
	rows, err := h.store.BuildTriggers(ctx, h.workspaceID)
	if err != nil || len(rows) != 2 {
		t.Fatal("missing authorizations", err)
	}
	for _, tr := range rows {
		if tr.Pattern != prefix+"v*" || tr.AppDir != dir || tr.SigningPolicy != "required" || tr.Channel != "store" || tr.RefKind != "tag" || tr.StoreApp != "dev.example.notes" || strings.Contains(tr.PublishKey, "PRIVATE KEY") {
			t.Fatal("unscoped authorization")
		}
		if _, err = publish.Open(ctx, h.app.buildVault, tr); err != nil {
			t.Fatal(err)
		}
		changed := tr
		changed.Pattern = "other/v*"
		if _, err = publish.Open(ctx, h.app.buildVault, changed); err == nil {
			t.Fatal("changed the release scope of a sealed authorization")
		}
		tr.StoreApp = "dev.other.app"
		if _, err = publish.Open(ctx, h.app.buildVault, tr); err == nil {
			t.Fatal("reused authorization")
		}
	}
	if n, err := RotateBuildSecrets(ctx, h.store, h.app.buildVault); err != nil || n != 2 {
		t.Fatalf("rotate: %d %v", n, err)
	}
	if n, local, err := CheckBuildSecrets(ctx, h.store, h.app.buildVault); err != nil || n != 2 || local != 2 {
		t.Fatalf("verify: %d/%d %v", n, local, err)
	}
	if got := send(true, endpoint); got != 409 {
		t.Fatalf("duplicate registration: %d", got)
	}
	if _, body := h.get(t, "/releases"); !strings.Contains(body, "dev.example.notes") || strings.Contains(body, rows[0].PublishKey) {
		t.Fatal("missing app or exposed ciphertext")
	}
	h.saveKeystore(t)
	h.allowSigning(t, "", prefix+"v*")
	sha := strings.Repeat("a", 40)
	if prefix != "" {
		h.postWebhook(t, "push", "root", pushOf("refs/tags/v1.2.3", sha))
	}
	for _, tag := range []string{"examples/other/v1.2.3", prefix + "v1.2.3-beta", prefix + "v1.2.3", prefix + "v1.2.3"} {
		h.postWebhook(t, "push", "release-"+tag, pushOf("refs/tags/"+tag, sha))
	}
	builds, err := h.store.BuildsByWorkspace(ctx, h.workspaceID, store.BuildFilter{Releases: true, Limit: 10})
	if err != nil || len(builds) != 1 {
		t.Fatalf("release builds = %d, err = %v", len(builds), err)
	}
	b := builds[0]
	if b.Target != "android_arm64" || b.Ref != prefix+"v1.2.3" || b.Publication != "pending" || b.CommitSHA != sha || b.SigningPolicy != "required" {
		t.Fatal("incorrect store build")
	}
	if _, page := h.get(t, "/releases"); !strings.Contains(page, "The packages cannot be signed") {
		t.Fatal("missing signing refusal for iOS")
	}
}

func TestCandidateLabels(t *testing.T) {
	for state, want := range map[string]string{"upload_pending": "Waiting to upload", "uploading": "Uploading to Apple", "uploaded": "Uploaded to Apple", "submitted": "Submitted for review", "in_review": "In review", "waiting_for_review": "Waiting for review", "rejected": "Review rejected", "released": "Published"} {
		if got := publicationLabel(state); got != want {
			t.Errorf("%s = %q, want %q", state, got, want)
		}
	}
}
