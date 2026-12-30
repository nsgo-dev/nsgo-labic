package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/signing"
)

func TestMemorySigningResults(t *testing.T)   { testSigningResults(t, NewMemory()) }
func TestPostgresSigningResults(t *testing.T) { testSigningResults(t, testStore(t)) }

func testSigningResults(t *testing.T, st Store) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	user, err := st.UpsertUser(ctx, 961, "signer", "", "")
	must(err)
	mine, err := st.PersonalWorkspace(ctx, user.ID)
	must(err)
	build, err := st.CreateBuild(ctx, Build{WorkspaceID: mine.ID, UserID: user.ID, RepositoryGitHubID: 7, Repository: "acme/app", Ref: "main", CommitSHA: "abc", AppDir: ".",
		Target: "android_arm64", HostOS: OSLinux, Pool: PoolPlatform, SigningPolicy: cloudapi.SigningOptional}, BuildLimits{Credits: -1, Builds: -1, MaxMinutes: 5}, now, now)
	must(err)
	if build.SigningPolicy != cloudapi.SigningOptional || build.Signing != "" || len(build.SignedWith) != 0 {
		t.Fatalf("new build = %+v", build)
	}
	must(st.SetBuildSigning(ctx, build.ID, cloudapi.SigningSigned, []string{"Android keystore: release", "Another"}))
	_, err = st.LaunchNextBuild(ctx, mine.ID, Launch{WorkspaceMax: 1, PlatformMax: 1, TokenHash: "launch", RunnerSuffix: "aa"}, now)
	must(err)
	_, err = st.ClaimBuild(ctx, "launch", "session", now)
	must(err)
	limits := ArtifactLimits{Bytes: 100, Files: 5}
	signed, err := st.ReserveBuildArtifact(ctx, BuildArtifact{BuildID: build.ID, Name: "a.apk", Size: 3, SHA256: "x", StorageKey: "a", ExpiresAt: now.Add(time.Hour), SignerName: "Example Ltd", SignerSHA256: "ab"}, limits)
	must(err)
	must(st.CommitBuildArtifact(ctx, signed.ID, now.Add(time.Hour)))
	packages, err := st.BuildArtifacts(ctx, build.ID)
	must(err)
	if len(packages) != 1 || packages[0].SignerName != "Example Ltd" || packages[0].SignerSHA256 != "ab" {
		t.Fatalf("packages = %+v", packages)
	}
	_, _, err = st.FinishBuild(ctx, build.ID, BuildSucceeded, "", now.Add(time.Minute))
	must(err)
	// An ended build keeps its result.
	must(st.SetBuildSigning(ctx, build.ID, cloudapi.SigningMissing, nil))
	build, err = st.BuildByID(ctx, mine.ID, build.ID)
	must(err)
	if build.Signing != cloudapi.SigningSigned || !slices.Equal(build.SignedWith, []string{"Android keystore: release", "Another"}) {
		t.Fatalf("ended build = %+v", build)
	}

	trigger, err := st.CreateBuildTrigger(ctx, BuildTrigger{WorkspaceID: mine.ID, RepositoryGitHubID: 7, UserID: user.ID, CreatedBy: "signer", RefKind: RefTag, Pattern: "v*", AppDir: ".",
		Target: "android_arm64", Pool: PoolPlatform, CreatedAt: now, SigningPolicy: cloudapi.SigningRequired})
	must(err)
	if trigger.SigningPolicy != cloudapi.SigningRequired {
		t.Fatalf("trigger = %+v", trigger)
	}
	trigger.SigningPolicy = cloudapi.SigningOptional
	if _, err := st.CreateBuildTrigger(ctx, trigger); !errors.Is(err, ErrConflict) {
		t.Fatalf("a trigger that differs in its policy only = %v", err)
	}

	// A variable without a scope goes to every build, and a narrowed one keeps its value.
	must(st.SetBuildSecret(ctx, BuildSecret{WorkspaceID: mine.ID, RepositoryGitHubID: 7, Kind: signing.Variable, Name: "NSGO_X", Ciphertext: []byte("one"), UpdatedAt: now}))
	must(st.SetBuildSecret(ctx, BuildSecret{WorkspaceID: mine.ID, RepositoryGitHubID: 7, Kind: signing.AndroidKeystore, Name: signing.OnlyName, Ciphertext: []byte("key"), UpdatedAt: now}))
	secret := func(kind string) BuildSecret {
		t.Helper()
		secrets, err := st.BuildSecrets(ctx, mine.ID, 7)
		must(err)
		at := slices.IndexFunc(secrets, func(s BuildSecret) bool { return s.Kind == kind })
		if at < 0 {
			t.Fatalf("no %s in %+v", kind, secrets)
		}
		return secrets[at]
	}
	old := secret(signing.Variable)
	if old.Scope.Systems != nil || old.Scope.Packages != "" {
		t.Fatalf("scope = %+v", old.Scope)
	}
	scope := signing.Scope{Systems: []string{"linux", "web"}, Packages: signing.PackagesDirect}
	narrowed, err := st.SetBuildSecretScope(ctx, mine.ID, old.ID, scope)
	must(err)
	for _, got := range []BuildSecret{narrowed, secret(signing.Variable)} {
		if !slices.Equal(got.Scope.Systems, scope.Systems) || got.Scope.Packages != scope.Packages || got.Name != "NSGO_X" || string(got.Ciphertext) != "one" {
			t.Fatalf("narrowed = %+v", got)
		}
	}
	for name, id := range map[string]int64{"a keystore": secret(signing.AndroidKeystore).ID, "an unknown value": old.ID + 1000} {
		if _, err := st.SetBuildSecretScope(ctx, mine.ID, id, scope); !errors.Is(err, ErrNotFound) {
			t.Errorf("the scope of %s = %v", name, err)
		}
	}
	if _, err := st.SetBuildSecretScope(ctx, mine.ID+1000, old.ID, scope); !errors.Is(err, ErrNotFound) {
		t.Errorf("another workspace changed the scope: %v", err)
	}
	// Saving the value again takes the scope of the form.
	must(st.SetBuildSecret(ctx, BuildSecret{WorkspaceID: mine.ID, RepositoryGitHubID: 7, Kind: signing.Variable, Name: "NSGO_X", Ciphertext: []byte("two"), UpdatedAt: now, Scope: signing.Scope{Systems: []string{"ios"}}}))
	if got := secret(signing.Variable); !slices.Equal(got.Scope.Systems, []string{"ios"}) || got.Scope.Packages != "" || string(got.Ciphertext) != "two" {
		t.Fatalf("saved again = %+v", got)
	}
}

func TestMemorySealedValues(t *testing.T)   { testSealedValues(t, NewMemory()) }
func TestPostgresSealedValues(t *testing.T) { testSealedValues(t, testStore(t)) }

func testSealedValues(t *testing.T, st Store) {
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	user, err := st.UpsertUser(ctx, 971, "sealed", "", "")
	must(err)
	_, err = st.UpsertUser(ctx, 972, "no-token", "", "")
	must(err)
	must(st.SaveGitHubToken(ctx, user.ID, []byte("token")))
	account, err := st.CreateCloudAccount(ctx, user.ID, "gcp", "demo", "us-central1-a", "e2-standard-4", "projects/demo/global/images/runner", "", "", []byte("credentials"), time.Now())
	must(err)

	read := func() map[string]SealedValue {
		t.Helper()
		values, err := st.SealedValues(ctx)
		must(err)
		out := map[string]SealedValue{}
		for _, value := range values {
			out[value.Kind] = value
		}
		if len(values) != 2 || len(out) != 2 {
			t.Fatalf("values = %+v", values)
		}
		return out
	}
	values := read()
	if token := values[SealedGitHubToken]; token.ID != user.ID || string(token.Ciphertext) != "token" {
		t.Fatalf("token = %+v", token)
	}
	if saved := values[SealedCloudAccount]; saved.ID != account.ID || string(saved.Ciphertext) != "credentials" {
		t.Fatalf("account = %+v", saved)
	}
	for _, value := range values {
		must(st.ReplaceSealedValue(ctx, value, []byte("new "+value.Kind)))
		// This one read the value before it changed.
		must(st.ReplaceSealedValue(ctx, value, []byte("late")))
	}
	for kind, value := range read() {
		if string(value.Ciphertext) != "new "+kind {
			t.Errorf("%s = %q", kind, value.Ciphertext)
		}
	}
	if token, err := st.GitHubToken(ctx, user.ID); err != nil || string(token) != "new "+SealedGitHubToken {
		t.Fatalf("token = %q, %v", token, err)
	}
}
