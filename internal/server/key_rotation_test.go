package server

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/secretbox"
)

// restart puts a control plane with other keys in front of the same database, as after a change of the configuration.
func (h *harness) restart(t *testing.T, key string, old ...string) *secretbox.Box {
	t.Helper()
	h.cfg.SecretKey, h.cfg.OldSecretKeys = []byte(key), nil
	for _, key := range old {
		h.cfg.OldSecretKeys = append(h.cfg.OldSecretKeys, []byte(key))
	}
	box, err := secretbox.New(h.cfg.SecretKey, h.cfg.OldSecretKeys...)
	if err != nil {
		t.Fatal(err)
	}
	if h.app, err = New(h.cfg, h.store, h.github, h.gcp, box); err != nil {
		t.Fatal(err)
	}
	h.server = httptest.NewServer(h.app.Handler())
	t.Cleanup(h.server.Close)
	return box
}

func TestKeyRotationSignsNobodyOut(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, func(_ *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	h.login(t, "alice-code")
	h.connectGCP(t)
	resp, _ := h.get(t, "/auth/start")
	begun := stateFromLocation(t, resp)

	oldKey, newKey := string(h.cfg.SecretKey), strings.Repeat("n", 32)
	both := h.restart(t, newKey, oldKey)
	if resp, _ := h.get(t, "/dashboard"); resp.StatusCode != http.StatusOK {
		t.Fatalf("dashboard after the change = %d", resp.StatusCode)
	}
	if resp, _ := h.get(t, "/auth/callback?code=alice-code&state="+url.QueryEscape(begun)); resp.StatusCode != http.StatusFound {
		t.Fatalf("a sign-in from before the change = %d", resp.StatusCode)
	}
	resp, _ = h.get(t, "/auth/start")
	fresh := stateFromLocation(t, resp)

	values, err := h.store.SealedValues(ctx)
	if err != nil || len(values) != 2 {
		t.Fatalf("%d encrypted values, %v", len(values), err)
	}
	if count, unreadable, err := RotateSealedValues(ctx, h.store, both); err != nil || count != 2 || unreadable != 0 {
		t.Fatalf("rotated %d, %d unreadable, %v", count, unreadable, err)
	}

	only := h.restart(t, newKey)
	if !h.app.validState(fresh) || h.app.validState(begun) {
		t.Fatal("a new sign-in is not signed with the new key alone")
	}
	if resp, _ := h.get(t, "/dashboard"); resp.StatusCode != http.StatusOK {
		t.Fatalf("dashboard without the old key = %d", resp.StatusCode)
	}
	if values, err = h.store.SealedValues(ctx); err != nil {
		t.Fatal(err)
	}
	for _, value := range values {
		if _, err := only.Open(value.Ciphertext); err != nil {
			t.Errorf("%s %d needs the old key: %v", value.Kind, value.ID, err)
		}
	}

	// One value that no key opens does not stop the others, and a value that changed meanwhile is kept.
	if err := h.store.ReplaceSealedValue(ctx, values[0], []byte("damaged")); err != nil {
		t.Fatal(err)
	}
	if count, unreadable, err := RotateSealedValues(ctx, h.store, only); err != nil || count != 1 || unreadable != 1 {
		t.Fatalf("rotated %d, %d unreadable, %v", count, unreadable, err)
	}
	if err := h.store.ReplaceSealedValue(ctx, values[0], []byte("late")); err != nil {
		t.Fatal(err)
	}
	after, err := h.store.SealedValues(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range after {
		if value.Kind == values[0].Kind && !bytes.Equal(value.Ciphertext, []byte("damaged")) {
			t.Error("a late rotation overwrote a newer value")
		}
	}
}

func TestWebhookAcceptsTheOldSecretDuringAChange(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, _ *fakeGitHub) {
		cfg.GitHub.OldWebhookSecrets = []string{"former-webhook-secret"}
	})
	body := []byte(`{"zen": "Keep it simple."}`)
	for secret, want := range map[string]int{h.cfg.GitHub.WebhookSecret: http.StatusAccepted, "former-webhook-secret": http.StatusAccepted, "another-webhook-secret": http.StatusUnauthorized, "": http.StatusUnauthorized} {
		req, err := http.NewRequest(http.MethodPost, h.server.URL+"/api/v1/github/webhook", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-GitHub-Event", "ping")
		req.Header.Set("X-GitHub-Delivery", "delivery-"+secret)
		req.Header.Set("X-Hub-Signature-256", signWebhook(secret, body))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("signed with %q = %d, want %d", secret, resp.StatusCode, want)
		}
	}
}
