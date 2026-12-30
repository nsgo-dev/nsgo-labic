package main

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/buildrunner"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/gcp"
	"github.com/nsgo-dev/nsgo-labic/internal/secretbox"
)

func TestBuildVault(t *testing.T) {
	ctx := t.Context()
	local := []byte(strings.Repeat("b", 32))
	box, err := secretbox.New(local)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := box.SealFor("row", []byte("value"))
	if err != nil {
		t.Fatal(err)
	}
	opens := func(cfg config.Builds) {
		t.Helper()
		vault, err := newBuildVault(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := vault.Open(ctx, "row", secretbox.Sealed{Ciphertext: stored}); err != nil || string(got) != "value" {
			t.Fatalf("open a stored credential = %q, %v", got, err)
		}
	}

	// Without KMS nothing looks for Google's credentials.
	missing := filepath.Join(t.TempDir(), "kms.json")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", missing)
	opens(config.Builds{SecretsKey: local})
	out := &strings.Builder{}
	r := &report{out: out}
	if checkSigningKey(ctx, r, config.Builds{SecretsKey: local}) == nil || r.failed != 0 || !strings.Contains(out.String(), "warn  signing key: LABIC_BUILD_KMS_KEY is not set") {
		t.Fatalf("check without KMS: %s", out)
	}

	withKMS := config.Builds{SecretsKey: local, KMSKey: "projects/p/locations/global/keyRings/r/cryptoKeys/k"}
	if _, err := newBuildVault(ctx, withKMS); err == nil {
		t.Fatal("a missing credential file was accepted")
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	account, err := json.Marshal(map[string]string{
		"type": "service_account", "project_id": "p", "private_key_id": "1", "client_email": "test@p.invalid", "client_id": "1",
		"token_uri": "https://token.invalid", "private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(missing, account, 0o600); err != nil {
		t.Fatal(err)
	}
	// The account does not exist, and neither starting nor old credentials need an answer of the service.
	opens(withKMS)
}

func TestImageOfAnotherProtocol(t *testing.T) {
	credentials := filepath.Join(t.TempDir(), "gcp.json")
	if err := os.WriteFile(credentials, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	images := "projects/p/global/images/"
	for image, want := range map[string]bool{
		fmt.Sprintf("%sfamily/nsgo-runner-p%d", images, buildrunner.Protocol):   true,
		fmt.Sprintf("%sfamily/nsgo-runner-p%d", images, buildrunner.Protocol+1): false,
		fmt.Sprintf("%sfamily/nsgo-runner-p%d", images, buildrunner.Protocol-1): false,
		images + "family/our-own-runner":                                        true,
		images + "nsgo-runner-p1":                                               true,
	} {
		cfg := config.Builds{Launcher: "gcp", GCP: config.BuildsGCP{CredentialsFile: credentials, Image: image}}
		_, err := newLauncher(cfg, gcp.New("", "", nil))
		if want != (err == nil) {
			t.Errorf("%s: %v", image, err)
		}
		if !want && !strings.Contains(err.Error(), "LABIC_BUILD_GCP_IMAGE") {
			t.Errorf("%s: the refusal does not name the setting: %v", image, err)
		}
	}
}
