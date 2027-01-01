package server

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
	"github.com/nsgo-dev/nsgo-labic/internal/stripe"
)

// fakeStripe answers with a state that tests change.
type fakeStripe struct {
	subscriptions string
	paid          string
	quantity      int
	price         string
	refunded      int
	dispute       string
	// customer is who paid. Empty is the workspace's customer.
	customer  string
	checkouts []url.Values
	// sessions are the open Checkout sessions.
	sessions  []string
	expired   []string
	cancelled []string
}

func subscription(status, price string, cancelAt int64) string {
	return fmt.Sprintf(`{"id":"sub_1","status":%q,"cancel_at":%d,"items":{"data":[{"price":{"id":%q}}]}}`, status, cancelAt, price)
}

func (f *fakeStripe) start(t *testing.T) *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/customers", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer rk_test_x" || r.Header.Get("Idempotency-Key") == "" {
			t.Errorf("headers = %v", r.Header)
		}
		io.WriteString(w, `{"id":"cus_1"}`)
	})
	mux.HandleFunc("POST /v1/checkout/sessions", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		f.checkouts = append(f.checkouts, r.PostForm)
		io.WriteString(w, `{"url":"https://checkout.stripe.com/c/1"}`)
	})
	mux.HandleFunc("GET /v1/checkout/sessions", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("customer") != "cus_1" || r.URL.Query().Get("status") != "open" {
			t.Errorf("query = %v", r.URL.Query())
		}
		rows := []string{}
		for _, id := range f.sessions {
			rows = append(rows, fmt.Sprintf(`{"id":%q,"status":"open"}`, id))
		}
		fmt.Fprintf(w, `{"data":[%s]}`, strings.Join(rows, ","))
	})
	mux.HandleFunc("POST /v1/checkout/sessions/{id}/expire", func(w http.ResponseWriter, r *http.Request) {
		f.expired, f.sessions = append(f.expired, r.PathValue("id")), nil
		io.WriteString(w, `{}`)
	})
	mux.HandleFunc("DELETE /v1/subscriptions/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.cancelled, f.subscriptions = append(f.cancelled, r.PathValue("id")), ""
		io.WriteString(w, `{}`)
	})
	mux.HandleFunc("GET /v1/checkout/sessions/{id}", func(w http.ResponseWriter, r *http.Request) {
		mode := "payment"
		if r.PathValue("id") == "cs_plan" {
			mode = "subscription"
		}
		fmt.Fprintf(w, `{"mode":%q,"payment_status":%q,"customer":%q,"payment_intent":"pi_1","line_items":{"data":[{"quantity":%d,"price":{"id":%q}}]}}`,
			mode, f.paid, cmp.Or(f.customer, "cus_1"), f.quantity, f.price)
	})
	mux.HandleFunc("GET /v1/payment_intents/{id}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"customer":%q,"latest_charge":{"amount":3000,"amount_refunded":%d,"disputed":%t}}`, cmp.Or(f.customer, "cus_1"), f.refunded, f.dispute != "")
	})
	mux.HandleFunc("GET /v1/disputes", func(w http.ResponseWriter, r *http.Request) {
		if f.dispute == "" {
			t.Error("asked for the disputes of a payment that has none")
		}
		fmt.Fprintf(w, `{"data":[{"status":%q}]}`, f.dispute)
	})
	mux.HandleFunc("POST /v1/billing_portal/sessions", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"url":"https://billing.stripe.com/p/1"}`)
	})
	mux.HandleFunc("GET /v1/subscriptions", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("customer") != "cus_1" {
			t.Errorf("query = %v", r.URL.Query())
		}
		fmt.Fprintf(w, `{"data":[%s]}`, f.subscriptions)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func newStripeHarness(t *testing.T, tax bool) (*buildHarness, *fakeStripe) {
	t.Helper()
	fake := &fakeStripe{}
	h := newBuildHarnessWithStripe(t)
	client, err := stripe.New(stripe.Options{Key: "rk_test_x", WebhookSecret: "whsec", Tax: tax, Base: fake.start(t).URL}, http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	h.app.UseStripe(client)
	h.get(t, "/billing")
	return h, fake
}

func (b *buildHarness) stripeEvent(t *testing.T, kind, object, secret string, live bool) int {
	t.Helper()
	payload := fmt.Sprintf(`{"id":"evt","type":%q,"livemode":%t,"data":{"object":%s}}`, kind, live, object)
	at := b.app.now().Unix()
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "%d.%s", at, payload)
	req, _ := http.NewRequest(http.MethodPost, b.server.URL+"/api/v1/stripe/webhook", strings.NewReader(payload))
	req.Header.Set("Stripe-Signature", fmt.Sprintf("t=%d,v1=%s", at, hex.EncodeToString(mac.Sum(nil))))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestSubscriptionSetsPlan(t *testing.T) {
	h, fake := newStripeHarness(t, false)
	ctx := context.Background()
	resp, page := h.get(t, "/billing")
	if !strings.Contains(page, "Choose Starter") || strings.Contains(page, "Choose Enterprise") || !strings.Contains(page, "test mode") {
		t.Fatal("the page must offer the plans that are for sale")
	}
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "form-action 'self' https://checkout.stripe.com") {
		t.Fatalf("policy = %s", resp.Header.Get("Content-Security-Policy"))
	}
	for _, plan := range []string{"enterprise", "free", "credits", ""} {
		if resp := h.postForm(t, "/billing/plan", h.form(t, url.Values{"plan": {plan}})); resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%q checkout = %d", plan, resp.StatusCode)
		}
	}
	if resp := h.postForm(t, "/billing/plan", h.form(t, url.Values{"plan": {"starter"}})); resp.Header.Get("Location") != "https://checkout.stripe.com/c/1" {
		t.Fatalf("checkout = %d %v", resp.StatusCode, resp.Header)
	}
	form := fake.checkouts[0]
	if form.Get("mode") != "subscription" || form.Get("customer") != "cus_1" || form.Get("line_items[0][price]") != "price_starter" || form.Has("automatic_tax[enabled]") {
		t.Fatalf("checkout = %v", form)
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
	const customer = `{"id":"sub_1","customer":"cus_1"}`
	fake.subscriptions = subscription("active", "price_starter", 0)
	if h.stripeEvent(t, "customer.subscription.created", customer, "forged", false) != http.StatusBadRequest ||
		h.stripeEvent(t, "customer.subscription.created", customer, "whsec", true) != http.StatusBadRequest || plan() != "" {
		t.Fatal("a forged or live event was accepted")
	}
	// A subscription that the control plane has not heard of yet is not sold twice.
	if resp := h.postForm(t, "/billing/plan", h.form(t, url.Values{"plan": {"starter"}})); resp.StatusCode != http.StatusConflict {
		t.Fatalf("second checkout = %d", resp.StatusCode)
	}
	for _, step := range []struct{ kind, status, price, want string }{
		{"customer.subscription.created", "active", "price_starter", "starter"},
		{"customer.subscription.created", "active", "price_starter", "starter"},
		{"customer.subscription.updated", "active", "price_team", "team"},
		{"invoice.payment_failed", "past_due", "price_team", "team"},
		{"customer.subscription.updated", "unpaid", "price_team", "free"},
		{"customer.subscription.updated", "active", "price_unknown", "free"},
		{"invoice.paid", "active", "price_team", "team"},
		// A paying customer keeps the plan when the price is not known.
		{"invoice.paid", "active", "price_unknown", "team"},
		{"invoice.paid", "active", "price_starter_2025", "starter"},
	} {
		fake.subscriptions = subscription(step.status, step.price, 0)
		if got := h.stripeEvent(t, step.kind, customer, "whsec", false); got != http.StatusNoContent || plan() != step.want {
			t.Fatalf("%+v = %d, plan %q", step, got, plan())
		}
		if _, page := h.get(t, "/billing"); strings.Contains(page, "last payment failed") != (step.status == "past_due") {
			t.Fatalf("%+v: wrong notice", step)
		}
	}
	fake.subscriptions = subscription("active", "price_team", time.Date(2027, 1, 20, 0, 0, 0, 0, time.UTC).Unix())
	h.stripeEvent(t, "customer.subscription.updated", customer, "whsec", false)
	if _, page := h.get(t, "/billing"); !strings.Contains(page, ">20 January 2027</time>") {
		t.Fatal("the end of a cancelled plan is not shown")
	}
	if resp := h.postForm(t, "/billing/plan", h.form(t, url.Values{"plan": {"starter"}})); resp.StatusCode != http.StatusConflict {
		t.Fatalf("second subscription = %d", resp.StatusCode)
	}
	if resp := h.postForm(t, "/billing/manage", h.form(t, nil)); resp.Header.Get("Location") != "https://billing.stripe.com/p/1" {
		t.Fatalf("portal = %d", resp.StatusCode)
	}
	if err := h.store.SetWorkspacePlan(ctx, h.workspaceID, "enterprise"); err != nil {
		t.Fatal(err)
	}
	fake.subscriptions = ""
	if h.stripeEvent(t, "customer.subscription.deleted", customer, "whsec", false) != http.StatusNoContent || plan() != "enterprise" {
		t.Fatal("a subscription event changed a contract plan")
	}
}

func TestPrepaidCredits(t *testing.T) {
	h, fake := newStripeHarness(t, true)
	ctx := context.Background()
	buy := func(packs string) *http.Response {
		return h.postForm(t, "/billing/credits", h.form(t, url.Values{"packs": {packs}}))
	}
	if resp := buy("1"); resp.StatusCode != http.StatusConflict {
		t.Fatalf("credits on the free plan = %d", resp.StatusCode)
	}
	if err := h.store.SetWorkspacePlan(ctx, h.workspaceID, "starter"); err != nil {
		t.Fatal(err)
	}
	for _, packs := range []string{"0", "-1", "51", "x"} {
		if resp := buy(packs); resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s packs = %d", packs, resp.StatusCode)
		}
	}
	if _, page := h.get(t, "/billing"); !strings.Contains(page, creditTerms(store.Workspace{PersonalUserID: 1})) || !strings.Contains(page, "Packs of 1,000 for $15") {
		t.Fatal("the page does not say what happens to credits without a plan")
	}
	if resp := buy("2"); resp.Header.Get("Location") != "https://checkout.stripe.com/c/1" {
		t.Fatalf("checkout = %d", resp.StatusCode)
	}
	form := fake.checkouts[0]
	if form.Get("mode") != "payment" || form.Get("line_items[0][price]") != "price_credits" || form.Get("line_items[0][quantity]") != "2" ||
		!strings.Contains(form.Get("custom_text[submit][message]"), "public repositories, without signing") ||
		form.Get("invoice_creation[enabled]") != "true" || form.Get("automatic_tax[enabled]") != "true" || form.Get("customer_update[address]") != "auto" {
		t.Fatalf("checkout = %v", form)
	}

	balance := func() int64 {
		usage, err := h.store.BuildUsage(ctx, h.workspaceID, buildPeriodStart(time.Now()))
		if err != nil {
			t.Fatal(err)
		}
		return usage.Balance
	}
	fake.subscriptions = subscription("active", "price_starter", 0)
	fake.quantity, fake.price = 2, "price_credits"
	const session, charge, dispute = `{"id":"cs_1","customer":"cus_1"}`, `{"id":"ch_1","customer":"cus_1","payment_intent":"pi_1"}`, `{"id":"du_1","charge":"ch_1","payment_intent":"pi_1"}`
	for _, step := range []struct {
		name, kind, object string
		paid, dispute      string
		refunded           int
		want               int64
	}{
		{"not paid yet", "checkout.session.completed", session, "unpaid", "", 0, 0},
		{"a plan", "checkout.session.completed", `{"id":"cs_plan","customer":"cus_1"}`, "paid", "", 0, 0},
		{"paid later", "checkout.session.async_payment_succeeded", session, "paid", "", 0, 2000},
		{"repeated", "checkout.session.completed", session, "paid", "", 0, 2000},
		{"part refunded", "charge.refunded", charge, "paid", "", 1000, 1333},
		{"more refunded", "charge.refunded", charge, "paid", "", 1500, 1000},
		{"disputed", "charge.dispute.created", dispute, "paid", "needs_response", 1500, 0},
		{"dispute won", "charge.dispute.closed", dispute, "paid", "won", 1500, 1000},
		{"repeated after all", "checkout.session.completed", session, "paid", "won", 1500, 1000},
		{"warning", "radar.early_fraud_warning.created", dispute, "paid", "won", 1500, 1000},
	} {
		fake.paid, fake.dispute, fake.refunded = step.paid, step.dispute, step.refunded
		if got := h.stripeEvent(t, step.kind, step.object, "whsec", false); got != http.StatusNoContent || balance() != step.want {
			t.Fatalf("%s = %d, balance %d, want %d", step.name, got, balance(), step.want)
		}
	}
	workspace, _ := h.store.WorkspaceByID(ctx, h.workspaceID)
	if !strings.Contains(workspace.Suspended, "disputed") {
		t.Fatal("a dispute did not stop the builds")
	}
	// The purchase of an operator's customer does not end the plan.
	fake.subscriptions = ""
	if err := h.store.SetWorkspacePlan(ctx, h.workspaceID, "team"); err != nil {
		t.Fatal(err)
	}
	h.stripeEvent(t, "invoice.paid", session, "whsec", false)
	if workspace, _ := h.store.WorkspaceByID(ctx, h.workspaceID); workspace.Plan != "team" {
		t.Fatalf("plan = %q after buying credits", workspace.Plan)
	}
	fake.price = "price_other"
	h.stripeEvent(t, "checkout.session.completed", `{"id":"cs_2","customer":"cus_1"}`, "whsec", false)
	if balance() != 1000 {
		t.Fatal("another product added credits")
	}
	if _, page := h.get(t, "/billing"); !strings.Contains(page, "Refunded or disputed purchase") || !strings.Contains(page, "+2,000") {
		t.Fatal("the page does not list the entries")
	}
	if resp, _ := h.asUser(t, "bob", 2).get(t, "/billing"); resp.StatusCode != http.StatusOK {
		t.Fatalf("bob's own billing page = %d", resp.StatusCode)
	}
}

func TestDisputeWonGivesAllCreditsBack(t *testing.T) {
	h, fake := newStripeHarness(t, false)
	ctx := context.Background()
	if err := h.store.SetStripeCustomer(ctx, h.workspaceID, "cus_1", false); err != nil {
		t.Fatal(err)
	}
	fake.paid, fake.quantity, fake.price = "paid", 1, "price_credits"
	h.stripeEvent(t, "checkout.session.completed", `{"id":"cs_1","customer":"cus_1"}`, "whsec", false)
	for status, want := range map[string]int64{"warning_needs_response": 1000, "lost": 0, "won": 1000} {
		fake.dispute = status
		h.stripeEvent(t, "charge.dispute.created", `{"id":"du_1","payment_intent":"pi_1"}`, "whsec", false)
		usage, _ := h.store.BuildUsage(ctx, h.workspaceID, buildPeriodStart(time.Now()))
		if usage.Balance != want {
			t.Fatalf("%s: balance = %d, want %d", status, usage.Balance, want)
		}
	}
}

// A Stripe account can sell other products too, whose sales are no problem of NSGo Cloud and must not raise its alerts.
func TestOtherProductsOfTheStripeAccount(t *testing.T) {
	h, fake := newStripeHarness(t, false)
	if err := h.store.SetStripeCustomer(context.Background(), h.workspaceID, "cus_1", false); err != nil {
		t.Fatal(err)
	}
	logged := &bytes.Buffer{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logged, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	fake.paid, fake.quantity, fake.price = "paid", 1, "price_other"
	events := func() {
		h.stripeEvent(t, "checkout.session.completed", `{"id":"cs_1","customer":"cus_2"}`, "whsec", false)
		h.stripeEvent(t, "radar.early_fraud_warning.created", `{"id":"issfr_1","charge":"ch_1","payment_intent":"pi_1"}`, "whsec", false)
	}
	fake.customer = "cus_2"
	events()
	if logged.Len() > 0 {
		t.Fatalf("another product logged %s", logged)
	}
	fake.customer = ""
	events()
	if !strings.Contains(logged.String(), "no known price") || !strings.Contains(logged.String(), "fraudulent") {
		t.Fatalf("our own customer logged %q", logged)
	}
}
