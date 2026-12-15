package server

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
)

func (h *harness) connectGCP(t *testing.T) int64 {
	t.Helper()
	form := url.Values{
		"csrf":         {h.cookie(t, csrfCookie)},
		"name":         {"gcp-builder"},
		"project":      {"demo-project"},
		"zone":         {"us-central1-a"},
		"machine_type": {"e2-standard-4"},
		"image":        {"projects/demo-project/global/images/labic-runner"},
		"credentials":  {`{"type":"service_account","client_email":"labic@demo.iam.gserviceaccount.com","private_key":"-----BEGIN PRIVATE KEY-----\nMIIB\n-----END PRIVATE KEY-----\n"}`},
	}
	resp, _ := h.postFormBody(t, "/cloud/gcp", form)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("connect gcp = %d", resp.StatusCode)
	}
	accounts, err := h.store.CloudAccountsByUser(context.Background(), 1)
	if err != nil || len(accounts) != 1 {
		t.Fatalf("accounts = %v %v", accounts, err)
	}
	return accounts[0].ID
}

func gcpHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")
	h.connect(t, "10")
	return h
}

func TestGCPValidationFailureSavesNothing(t *testing.T) {
	h := gcpHarness(t)
	h.gcp.validateErr = errors.New("bad credentials")

	resp, _ := h.postFormBody(t, "/cloud/gcp", url.Values{
		"csrf":         {h.cookie(t, csrfCookie)},
		"name":         {"broken"},
		"project":      {"demo"},
		"zone":         {"us-central1-a"},
		"machine_type": {"e2-standard-4"},
		"image":        {"projects/demo/global/images/runner"},
		"credentials":  {`{"client_email":"a@b"}`},
	})
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("validation failure = %d", resp.StatusCode)
	}
	if accounts, _ := h.store.CloudAccountsByUser(context.Background(), 1); len(accounts) != 0 {
		t.Fatalf("invalid account was saved: %v", accounts)
	}
}

func TestGCPCredentialsAreEncrypted(t *testing.T) {
	h := gcpHarness(t)
	accountID := h.connectGCP(t)

	account, ciphertext, err := h.store.CloudAccountCredentials(context.Background(), 1, accountID)
	if err != nil {
		t.Fatal(err)
	}
	if account.Project != "demo-project" || account.Zone != "us-central1-a" {
		t.Fatalf("account = %+v", account)
	}
	if bytes.Contains(ciphertext, []byte("private_key")) || bytes.Contains(ciphertext, []byte("BEGIN")) {
		t.Fatal("credentials are stored in plaintext")
	}
	if h.gcp.validated != 1 {
		t.Fatalf("validations = %d", h.gcp.validated)
	}
}
