package server

import (
	"bytes"
	"context"
	"crypto/sha1"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/buildrunner"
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
	if _, page := h.get(t, "/signing"); strings.Contains(page, "store-password") || !strings.Contains(page, "JKS keystore, alias release") {
		t.Fatal("the page must describe the credential and hide its password")
	}

	signed := func(target, kind, ref string) ([]signing.Credential, []string) {
		t.Helper()
		build := store.Build{WorkspaceID: h.workspaceID, RepositoryGitHubID: 101, InstallationGitHubID: 10, Target: target, RefKind: kind, Ref: ref}
		spec, _, err := h.app.buildSpec(ctx, build)
		if err != nil {
			t.Fatal(err)
		}
		return spec.Signing, spec.Notes
	}
	refused := func(kind, ref, says string) {
		t.Helper()
		if got, notes := signed("android_arm64", kind, ref); len(got) != 0 || len(notes) != 1 || !strings.Contains(notes[0], says) {
			t.Errorf("%s %s got %d credentials, notes %q", kind, ref, len(got), notes)
		}
	}

	// Without a rule nothing signs, and the page offers the default branch.
	refused(store.RefBranch, "main", "no branch or tag of this repository may sign")
	if got, notes := signed("linux_x64", store.RefBranch, "main"); len(got) != 0 || len(notes) != 0 {
		t.Fatalf("a build that needs no credentials: %d, notes %q", len(got), notes)
	}
	if _, page := h.get(t, "/signing"); !strings.Contains(page, `name="branches" value=""`) || !strings.Contains(page, "Allow branch main") {
		t.Fatal("the page does not offer the default branch")
	}
	h.allowSigning(t, "main", "")
	if _, page := h.get(t, "/signing"); !strings.Contains(page, `name="branches" value="main"`) || strings.Contains(page, "Allow branch main") {
		t.Fatal("the page does not show the rule")
	}
	if got, _ := signed("android_arm64", store.RefBranch, "main"); len(got) != 1 || got[0].Password != "store-password" || got[0].Alias != "release" {
		t.Fatalf("Android build got %d credentials", len(got))
	}
	if got, _ := signed("linux_x64", store.RefBranch, "main"); len(got) != 0 {
		t.Fatal("a Linux build got the Android keystore")
	}
	refused(store.RefTag, "main", "the tag main may not sign")

	// A commit id or a pull request can be the code of a fork.
	refused("", strings.Repeat("a", 40), "not the name of a branch or tag")
	refused("", "pull/5/head", "not the name of a branch or tag")
	refused("", "main", "not the name of a branch or tag")

	for _, form := range []url.Values{{"branches": {"[bad"}}, {"tags": {"[bad"}}, {"tags": {"a b c d e f g h i j k l m n o p q r s t u"}}} {
		if resp := h.postForm(t, "/builds/signing-refs", h.form(t, form)); resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%v = %d", form, resp.StatusCode)
		}
	}
	h.allowSigning(t, "main, main", "v*")
	refused(store.RefBranch, "feature/x", "the branch feature/x may not sign")
	refused(store.RefBranch, "v1.2", "the branch v1.2 may not sign")
	if got, _ := signed("android_arm64", store.RefTag, "v1.2"); len(got) != 1 {
		t.Fatal("a release tag may sign")
	}

	// Rotation: the new key alone opens everything afterwards.
	newKey, oldKey := []byte(strings.Repeat("n", 32)), []byte(strings.Repeat("s", 32))
	both, err := secretbox.New(newKey, oldKey)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := RotateBuildSecrets(ctx, h.store, secretbox.NewVault(both, nil)); err != nil || n != 1 {
		t.Fatalf("rotated %d, %v", n, err)
	}
	box, err := secretbox.New(newKey)
	if err != nil {
		t.Fatal(err)
	}
	h.app.buildVault = secretbox.NewVault(box, nil)
	if got, _ := signed("android_arm64", store.RefBranch, "main"); len(got) != 1 {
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
	rules := func(text string) []store.SigningRule {
		out := []store.SigningRule{}
		for _, rule := range strings.Fields(text) {
			kind, pattern, _ := strings.Cut(rule, ":")
			out = append(out, store.SigningRule{RefKind: kind, Pattern: pattern})
		}
		return out
	}
	for _, tc := range []struct {
		rules, kind, ref string
		want             bool
	}{
		{"", store.RefBranch, "anything", false},
		{"branch:main", store.RefBranch, "main", true},
		{"branch:main", store.RefTag, "main", false},
		{"branch:main", "", "main", false},
		{"branch:main", store.RefBranch, "heads/main", false},
		{"tag:v*", store.RefTag, "v1.0.0", true},
		{"tag:v*", store.RefBranch, "v1.0.0", false},
		{"tag:v*", store.RefTag, "v1/evil", false},
		{"tag:v* branch:release/*", store.RefBranch, "release/2", true},
	} {
		if got := signingAllowed(rules(tc.rules), tc.kind, tc.ref); got != tc.want {
			t.Errorf("signingAllowed(%q, %q, %q) = %v", tc.rules, tc.kind, tc.ref, got)
		}
	}
}

func TestBuildRefKind(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	for _, test := range []struct{ ref, wantRef, wantKind string }{
		{"main", "main", store.RefBranch},
		{"v1.0", "v1.0", store.RefTag},
		{"refs/heads/both", "both", store.RefBranch},
		{"refs/tags/both", "both", store.RefTag},
		{strings.Repeat("b", 40), strings.Repeat("b", 40), ""},
	} {
		if resp := h.postForm(t, "/builds", h.form(t, url.Values{"ref": {test.ref}})); resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("%s = %d", test.ref, resp.StatusCode)
		}
		build := h.latest(t)
		if build.Ref != test.wantRef || build.RefKind != test.wantKind || len(build.CommitSHA) != 40 {
			t.Errorf("%s: build = %+v", test.ref, build)
		}
		h.app.endBuild(context.Background(), build.ID, store.BuildCancelled, "")
	}
	// A name that is both asks for the full name.
	before := h.latest(t).ID
	if resp, page := h.postFormBody(t, "/builds", h.form(t, url.Values{"ref": {"both"}})); resp.StatusCode != http.StatusConflict || !strings.Contains(page, "refs/heads/both or refs/tags/both") {
		t.Fatalf("both = %d", resp.StatusCode)
	}
	for _, ref := range []string{"refs/heads/", "refs/tags/main", "missing"} {
		if resp := h.postForm(t, "/builds", h.form(t, url.Values{"ref": {ref}})); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s = %d", ref, resp.StatusCode)
		}
	}
	if h.latest(t).ID != before {
		t.Fatal("a refused ref made a build")
	}
}

// fakeWrapper is a key management service that can fail after some calls.
type fakeWrapper struct {
	box  *secretbox.Box
	left int
}

func (f *fakeWrapper) call() error {
	if f.left == 0 {
		return errors.New("the service does not answer")
	}
	f.left--
	return nil
}

func (f *fakeWrapper) Wrap(_ context.Context, keyID string, dataKey, additional []byte) ([]byte, error) {
	if err := f.call(); err != nil {
		return nil, err
	}
	return f.box.SealFor(keyID+string(additional), dataKey)
}

func (f *fakeWrapper) Unwrap(_ context.Context, keyID string, wrapped, additional []byte) ([]byte, error) {
	if err := f.call(); err != nil {
		return nil, err
	}
	return f.box.OpenFor(keyID+string(additional), wrapped)
}

func TestCredentialsMoveToKMS(t *testing.T) {
	ctx := context.Background()
	source := newSourceServer(t, map[string]string{"nsgo.yaml": "name: Demo\n"})
	h := newBuildHarness(t, source.URL, "starter")
	save := func(name string) int {
		t.Helper()
		return h.postForm(t, "/builds/secrets", h.form(t, url.Values{"kind": {"env"}, "name": {name}, "value": {"value of " + name}})).StatusCode
	}
	names := []string{"NSGO_A", "NSGO_B", "NSGO_C"}
	for _, name := range names {
		if status := save(name); status != http.StatusSeeOther {
			t.Fatalf("save %s = %d", name, status)
		}
	}
	h.allowSigning(t, "main", "")
	local, err := secretbox.New([]byte(strings.Repeat("s", 32)))
	if err != nil {
		t.Fatal(err)
	}
	inside, err := secretbox.New([]byte("held by the service"))
	if err != nil {
		t.Fatal(err)
	}
	const forever = 1 << 30
	kms := &fakeWrapper{box: inside, left: forever}
	vault := secretbox.NewVault(local, kms, "key-1")
	h.app.buildVault = vault

	readable := func(when string, wrapped int) {
		t.Helper()
		kms.left = forever
		spec, _, err := h.app.buildSpec(ctx, store.Build{WorkspaceID: h.workspaceID, RepositoryGitHubID: 101, InstallationGitHubID: 10, Target: "linux_x64", RefKind: store.RefBranch, Ref: "main"})
		if err != nil || len(spec.Secrets) != len(names) {
			t.Fatalf("%s: %d credentials, %v", when, len(spec.Secrets), err)
		}
		for _, secret := range spec.Secrets {
			if string(secret.Value) != "value of "+secret.Name {
				t.Fatalf("%s: %s is damaged", when, secret.Name)
			}
		}
		if count, old, err := CheckBuildSecrets(ctx, h.store, h.app.buildVault); err != nil || count != len(names) || count-old != wrapped {
			t.Fatalf("%s: %d credentials, %d with the local key, %v", when, count, old, err)
		}
	}
	readable("before the rotation", 0)

	// A credential takes two calls the first time and three when it is wrapped already. The service stops at different points.
	for calls, wrapped := range []int{0, 0, 1, 1} {
		kms.left = calls
		if n, err := RotateBuildSecrets(ctx, h.store, vault); err == nil || n != wrapped {
			t.Fatalf("a rotation with %d calls handled %d, %v", calls, n, err)
		}
		readable("after a stopped rotation", wrapped)
	}
	for range 2 {
		if n, err := RotateBuildSecrets(ctx, h.store, vault); err != nil || n != len(names) {
			t.Fatalf("rotated %d, %v", n, err)
		}
		readable("after a rotation", len(names))
	}

	// The local key is not needed any more, and another key of the service can take over.
	h.app.buildVault = secretbox.NewVault(nil, kms, "key-2", "key-1")
	readable("without the local key", len(names))
	if _, err := RotateBuildSecrets(ctx, h.store, h.app.buildVault); err != nil {
		t.Fatal(err)
	}
	h.app.buildVault = secretbox.NewVault(nil, kms, "key-2")
	readable("with another key", len(names))

	// A copied row does not open for another repository.
	secrets, err := h.store.BuildSecrets(ctx, h.workspaceID, 101)
	if err != nil {
		t.Fatal(err)
	}
	stolen := secrets[0]
	stolen.RepositoryGitHubID = 102
	if _, err := openSecret(ctx, h.app.buildVault, stolen); err == nil {
		t.Fatal("a row copied to another repository opened")
	}

	// While the service is down, an upload fails and keeps the old value, and a build that signs is not charged.
	kms.left = 0
	if status := save("NSGO_A"); status != http.StatusInternalServerError {
		t.Fatalf("save without the service = %d", status)
	}
	readable("after a failed upload", len(names))
	h.start(t)
	kms.left = 1
	if status := h.runnerPost(t, buildrunner.ClaimPath, h.machines.last(t).LaunchToken, claimBody("a")); status != http.StatusServiceUnavailable {
		t.Fatalf("claim without the service = %d", status)
	}
	if build := h.latest(t); build.Status != store.BuildLaunching || build.ClaimedAt != nil {
		t.Fatalf("build = %+v", build)
	}
	// The machine asks again, and only what it got is in the audit trail.
	used := func() (count int) {
		events, _ := h.store.WorkspaceEvents(ctx, h.workspaceID, 0, 200)
		for _, event := range events {
			if event.Action == "build_secret_used" {
				count++
			}
		}
		return count
	}
	before := used()
	kms.left = 100
	if status := h.runnerPost(t, buildrunner.ClaimPath, h.machines.last(t).LaunchToken, claimBody("a")); status != http.StatusOK {
		t.Fatalf("claim with the service again = %d", status)
	}
	if got := used() - before; before != 0 || got != len(names) {
		t.Fatalf("%d credentials used before, %d after", before, got)
	}
}
