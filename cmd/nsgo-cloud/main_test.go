package main

import (
	"crypto/x509"
	"os"
	"testing"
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
