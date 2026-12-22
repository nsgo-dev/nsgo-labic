package server

import (
	"bytes"
	"context"
	"crypto/sha1"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/secretbox"
	"github.com/nsgo-dev/nsgo-labic/internal/signing"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// jksFile is an empty JKS keystore with the digest for the password.
func jksFile(password string) []byte {
	body := append([]byte{0xFE, 0xED, 0xFE, 0xED, 0, 0, 0, 2}, make([]byte, 20)...)
	hash := sha1.New()
	for _, c := range []byte(password) {
		hash.Write([]byte{0, c})
	}
	hash.Write([]byte("Mighty Aphrodite"))
	hash.Write(body)
	return hash.Sum(body)
}

func (b *buildHarness) upload(t *testing.T, form url.Values, file []byte) (int, string) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for name, values := range b.form(t, form) {
		if err := mw.WriteField(name, values[0]); err != nil {
			t.Fatal(err)
		}
	}
	part, err := mw.CreateFormFile("file", "credential")
	if err != nil {
		t.Fatal(err)
	}
	part.Write(file)
	mw.Close()
	resp, err := b.client.Post(b.server.URL+"/builds/credentials", mw.FormDataContentType(), &body)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	page, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(page)
}

func TestSigningCredentials(t *testing.T) {
	ctx := context.Background()
	source := newSourceServer(t, map[string]string{"nsgo.yaml": "name: Demo\n"})
	h := newBuildHarness(t, source.URL, "")
	form := url.Values{"kind": {signing.AndroidKeystore}, "password": {"store-password"}, "alias": {"release"}}
	if status, _ := h.upload(t, form, jksFile("store-password")); status != http.StatusPaymentRequired {
		t.Fatalf("upload on the free plan = %d", status)
	}
	if err := h.store.SetWorkspacePlan(ctx, h.workspaceID, "starter"); err != nil {
		t.Fatal(err)
	}
	if status, page := h.upload(t, form, jksFile("another")); status != http.StatusBadRequest || !strings.Contains(page, "password does not open") {
		t.Fatalf("wrong password = %d", status)
	}
	if status, _ := h.upload(t, form, make([]byte, maxSecretBytes+1)); status != http.StatusBadRequest {
		t.Fatalf("large file = %d", status)
	}
	if status, page := h.upload(t, form, jksFile("store-password")); status != http.StatusSeeOther {
		t.Fatalf("upload = %d %s", status, page)
	}
	if _, page := h.get(t, "/builds"); strings.Contains(page, "store-password") || !strings.Contains(page, "JKS keystore, alias release") {
		t.Fatal("the page must describe the credential and hide its password")
	}

	signed := func(target, ref string) ([]signing.Credential, []string) {
		t.Helper()
		build := store.Build{WorkspaceID: h.workspaceID, RepositoryGitHubID: 101, InstallationGitHubID: 10, Target: target, Ref: ref}
		spec, err := h.app.buildSpec(ctx, build)
		if err != nil {
			t.Fatal(err)
		}
		return spec.Signing, spec.Notes
	}
	if got, _ := signed("android_arm64", "main"); len(got) != 1 || got[0].Password != "store-password" || got[0].Alias != "release" {
		t.Fatalf("Android build got %d credentials", len(got))
	}
	if got, _ := signed("linux_x64", "main"); len(got) != 0 {
		t.Fatal("a Linux build got the Android keystore")
	}

	// A commit id or a pull request can be the code of a fork.
	for _, ref := range []string{strings.Repeat("a", 40), "pull/5/head"} {
		if got, notes := signed("android_arm64", ref); len(got) != 0 || len(notes) != 1 {
			t.Fatalf("%s got %d credentials, notes %q", ref, len(got), notes)
		}
	}

	// Refs that may not sign build without credentials and say so.
	if resp := h.postForm(t, "/builds/signing-refs", h.form(t, url.Values{"refs": {"[bad"}})); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad pattern = %d", resp.StatusCode)
	}
	if resp := h.postForm(t, "/builds/signing-refs", h.form(t, url.Values{"refs": {"main, v*"}})); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save refs = %d", resp.StatusCode)
	}
	if got, notes := signed("android_arm64", "feature/x"); len(got) != 0 || len(notes) != 1 {
		t.Fatalf("feature branch got %d credentials, notes %q", len(got), notes)
	}
	if got, _ := signed("android_arm64", "v1.2"); len(got) != 1 {
		t.Fatal("a release tag may sign")
	}

	// Rotation: the new key alone opens everything afterwards.
	newKey, oldKey := []byte(strings.Repeat("n", 32)), []byte(strings.Repeat("s", 32))
	both, err := secretbox.New(newKey, oldKey)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := RotateBuildSecrets(ctx, h.store, both); err != nil || n != 1 {
		t.Fatalf("rotated %d, %v", n, err)
	}
	if h.app.buildBox, err = secretbox.New(newKey); err != nil {
		t.Fatal(err)
	}
	if got, _ := signed("android_arm64", "main"); len(got) != 1 {
		t.Fatal("the credential is lost after rotation")
	}

	events, err := h.store.WorkspaceEvents(ctx, h.workspaceID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if strings.Contains(event.Subject, "store-password") {
			t.Fatal("the audit log holds a password")
		}
	}
}

func TestSigningAllowed(t *testing.T) {
	for _, tc := range []struct {
		patterns, ref string
		want          bool
	}{
		{"", "anything", true},
		{"main", "main", true},
		{"main", "heads/main", false},
		{"v*", "v1.0.0", true},
		{"v*", "v1/evil", false},
		{"main release/*", "release/2", true},
	} {
		if got := signingAllowed(tc.patterns, tc.ref); got != tc.want {
			t.Errorf("signingAllowed(%q, %q) = %v", tc.patterns, tc.ref, got)
		}
	}
}
