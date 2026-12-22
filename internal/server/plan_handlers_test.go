package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/stripe"
)

func TestSubscriptionSetsPlan(t *testing.T) {
	status, price := "active", "price_starter"
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/customers", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer rk_test_x" || r.Header.Get("Idempotency-Key") == "" {
			t.Errorf("headers = %v", r.Header)
		}
		io.WriteString(w, `{"id":"cus_1"}`)
	})
	mux.HandleFunc("POST /v1/checkout/sessions", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.PostForm.Get("mode") != "subscription" || r.PostForm.Get("customer") != "cus_1" || r.PostForm.Get("line_items[0][price]") != "price_starter" {
			t.Errorf("checkout = %v", r.PostForm)
		}
		io.WriteString(w, `{"url":"https://checkout.stripe.com/c/1"}`)
	})
	mux.HandleFunc("POST /v1/billing_portal/sessions", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"url":"https://billing.stripe.com/p/1"}`)
	})
	mux.HandleFunc("GET /v1/subscriptions", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("customer") != "cus_1" {
			t.Errorf("query = %v", r.URL.Query())
		}
		fmt.Fprintf(w, `{"data":[{"status":%q,"items":{"data":[{"price":{"id":%q}}]}}]}`, status, price)
	})
	api := httptest.NewServer(mux)
	defer api.Close()

	h := newBuildHarnessWithStripe(t)
	client, err := stripe.New("rk_test_x", "whsec", api.URL, http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	h.app.UseStripe(client)
	ctx := context.Background()

	resp, page := h.get(t, "/builds")
	if !strings.Contains(page, "Choose Starter") || strings.Contains(page, "Choose Enterprise") {
		t.Fatal("the page must offer the plans that are for sale")
	}
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "form-action 'self' https://checkout.stripe.com") {
		t.Fatalf("policy = %s", resp.Header.Get("Content-Security-Policy"))
	}
	if resp := h.postForm(t, "/builds/plan", h.form(t, url.Values{"plan": {"enterprise"}})); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("enterprise checkout = %d", resp.StatusCode)
	}
	if resp := h.postForm(t, "/builds/plan", h.form(t, url.Values{"plan": {"starter"}})); resp.Header.Get("Location") != "https://checkout.stripe.com/c/1" {
		t.Fatalf("checkout = %d %v", resp.StatusCode, resp.Header)
	}
	plan := func() string {
		workspace, err := h.store.WorkspaceByID(ctx, h.workspaceID)
		if err != nil {
			t.Fatal(err)
		}
		return workspace.Plan
	}
	if plan() != "" {
		t.Fatal("opening checkout changed the plan")
	}

	send := func(kind, secret string, live bool) int {
		payload := fmt.Sprintf(`{"id":"evt","type":%q,"livemode":%t,"data":{"object":{"customer":"cus_1"}}}`, kind, live)
		at := time.Now().Unix()
		mac := hmac.New(sha256.New, []byte(secret))
		fmt.Fprintf(mac, "%d.%s", at, payload)
		req, _ := http.NewRequest(http.MethodPost, h.server.URL+"/api/v1/stripe/webhook", strings.NewReader(payload))
		req.Header.Set("Stripe-Signature", fmt.Sprintf("t=%d,v1=%s", at, hex.EncodeToString(mac.Sum(nil))))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if send("checkout.session.completed", "forged", false) != http.StatusBadRequest || send("checkout.session.completed", "whsec", true) != http.StatusBadRequest || plan() != "" {
		t.Fatal("a forged or live event was accepted")
	}
	for _, step := range []struct{ kind, status, price, want string }{
		{"checkout.session.completed", "active", "price_starter", "starter"},
		{"checkout.session.completed", "active", "price_starter", "starter"},
		{"customer.subscription.updated", "active", "price_team", "team"},
		{"customer.subscription.updated", "past_due", "price_team", "team"},
		{"customer.subscription.updated", "unpaid", "price_team", "free"},
		{"customer.subscription.updated", "active", "price_unknown", "free"},
		{"customer.subscription.updated", "active", "price_team", "team"},
	} {
		status, price = step.status, step.price
		if got := send(step.kind, "whsec", false); got != http.StatusNoContent || plan() != step.want {
			t.Fatalf("%+v = %d, plan %q", step, got, plan())
		}
	}
	if resp := h.postForm(t, "/builds/plan", h.form(t, url.Values{"plan": {"starter"}})); resp.StatusCode != http.StatusConflict {
		t.Fatalf("second subscription = %d", resp.StatusCode)
	}
	if resp := h.postForm(t, "/builds/plan/manage", h.form(t, nil)); resp.Header.Get("Location") != "https://billing.stripe.com/p/1" {
		t.Fatalf("portal = %d", resp.StatusCode)
	}
	if err := h.store.SetWorkspacePlan(ctx, h.workspaceID, "enterprise"); err != nil {
		t.Fatal(err)
	}
	status = "canceled"
	if send("customer.subscription.deleted", "whsec", false) != http.StatusNoContent || plan() != "enterprise" {
		t.Fatal("a subscription event changed a contract plan")
	}
}
