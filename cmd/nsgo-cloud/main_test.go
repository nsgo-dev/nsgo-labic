package main

import (
	"crypto/x509"
	"os"
	"slices"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

func TestProjectPath(t *testing.T) {
	for _, tt := range []struct{ arg, repo, dir string }{{"acme/phone", "acme/phone", "."}, {"acme/apps/examples/chat", "acme/apps", "examples/chat"}} {
		repo, dir, err := projectPath(tt.arg)
		if err != nil || repo != tt.repo || dir != tt.dir {
			t.Fatalf("%s: %s %s %v", tt.arg, repo, dir, err)
		}
	}
}

func TestAuthorizedProfiles(t *testing.T) {
	id := os.Getenv("NSGO_TEST_APP_ID")
	if id == "" {
		t.Skip("requires an authorized App Store Connect account")
	}
	files, err := availableProfiles(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	bundles := map[string]string{"ios": id, "ios_widgets": id + ".widgets"}
	a, cert, err := matchProfiles(bundles, files)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Profiles) != 2 || len(a.Certificate) != 0 {
		t.Fatal("unexpected profile selection")
	}
	if _, err := x509.ParseCertificate(cert); err != nil {
		t.Fatal(err)
	}
	if _, _, err := matchProfiles(map[string]string{"ios": id, "ios_widgets": id + ".wrong"}, files); err == nil {
		t.Fatal("unrelated profile accepted")
	}
}

// TestDistributionIdentity is opt-in because macOS can ask for permission to use the signing identity. The exported data stays in memory.
func TestDistributionIdentity(t *testing.T) {
	id := os.Getenv("NSGO_TEST_DISTRIBUTION_APP_ID")
	if id == "" {
		t.Skip("requires explicit access to an Apple distribution identity")
	}
	t.Setenv("NSGO_APPLE_CERTIFICATE", "")
	input := cloudapi.Project{Profiles: map[string]string{"ios": id, "ios_widgets": id + ".widgets"}}
	result, err := appleSigning(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Certificate) == 0 || result.Password == "" || len(result.Profiles) != 2 {
		t.Fatal("no matched distribution identity")
	}
}

func TestSetupConsent(t *testing.T) {
	terms := &cloudapi.Error{Code: cloudapi.CodeTermsRequired}
	for _, tt := range []struct {
		action string
		err    error
		want   string
	}{
		{"status", terms, ""}, {"status", errRepositoryAccess, ""},
		{"connect", terms, "/terms"}, {"package", terms, "/terms"},
		{"connect", errRepositoryAccess, "/install"},
		{"connect", &cloudapi.Error{Code: cloudapi.CodeForbiddenRole}, ""},
		{"connect", nil, ""},
	} {
		if got := setupConsent(tt.action, tt.err); got != tt.want {
			t.Fatalf("%s: got %q, want %q", tt.action, got, tt.want)
		}
	}
}

func TestStoreTargets(t *testing.T) {
	t.Setenv("NSGO_APP_STORE_KEY", "")
	t.Setenv("NSGO_PLAY_SERVICE_ACCOUNT", "")
	check := func(action, choice string, want ...string) {
		t.Helper()
		got, err := storeTargets(action, choice)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("%s %s: %v %v", action, choice, got, err)
		}
	}
	check("status", "", "ios", "android_arm64")
	check("connect", "", "ios")
	check("connect", "play", "android_arm64")
	t.Setenv("NSGO_PLAY_SERVICE_ACCOUNT", "account.json")
	check("connect", "", "android_arm64")
	check("status", "", "ios", "android_arm64")
	check("connect", "both", "ios", "android_arm64")
	if _, err := storeTargets("connect", "apple,play"); err == nil {
		t.Fatal("invalid store selector")
	}
}
