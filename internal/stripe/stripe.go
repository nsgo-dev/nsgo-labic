// Package stripe sells NSGo Cloud plans and build credits through Stripe
// Checkout. A live key works only when the operator allows it explicitly.
package stripe

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	apiVersion = "2026-12-16.endive"
	// integrationID labels Checkout sessions from this code in the Dashboard.
	integrationID = "nsgo-cloud-plans-qhvmzkta"
	tolerance     = 5 * time.Minute
)

// ErrMode reports an event of the other mode, live or test.
var ErrMode = errors.New("stripe: the event is from the other mode")

// ErrSignature reports a webhook that Stripe did not sign.
var ErrSignature = errors.New("stripe: invalid webhook signature")

type Client struct {
	key           string
	webhookSecret string
	base          string
	live          bool
	tax           bool
	portal        string
	http          *http.Client
}

// Options are the settings of an account.
type Options struct {
	Key           string
	WebhookSecret string
	// Live must be set for a live key, which charges real cards.
	Live bool
	// Tax turns on Stripe Tax and collects addresses and tax ids.
	Tax bool
	// Portal is the configuration of the customer portal. Empty uses the account's default, which other products of the account share.
	Portal string
	// Base replaces the address of the Stripe API in tests.
	Base string
}

// ValidKey reports whether the key fits the mode. A live key must be
// restricted, because it can move real money. A sandbox that nobody has claimed
// yet has keys that start with rkcs_test_.
func ValidKey(key string, live bool) bool {
	if live {
		return strings.HasPrefix(key, "rk_live_")
	}
	return strings.HasPrefix(key, "rk_test_") || strings.HasPrefix(key, "sk_test_") || strings.HasPrefix(key, "rkcs_test_")
}

// New returns a client.
func New(o Options, hc *http.Client) (*Client, error) {
	if !ValidKey(o.Key, o.Live) {
		return nil, errors.New("stripe: the key does not fit the mode")
	}
	base := o.Base
	if base == "" {
		base = "https://api.stripe.com"
	}
	return &Client{key: o.Key, webhookSecret: o.WebhookSecret, base: strings.TrimRight(base, "/"), live: o.Live, tax: o.Tax, portal: o.Portal, http: hc}, nil
}

func (c *Client) call(ctx context.Context, method, path string, form url.Values, idempotencyKey string, into any) error {
	target, body := c.base+path, ""
	if method == http.MethodGet {
		target += "?" + form.Encode()
	} else {
		body = form.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Stripe-Version", apiVersion)
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var failure struct {
			Error struct {
				Type string `json:"type"`
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&failure)
		return fmt.Errorf("stripe %s: %s %s %s", path, resp.Status, failure.Error.Type, failure.Error.Code)
	}
	if into == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(into)
}

// CreateCustomer creates the customer of a workspace. Repeated calls for one
// workspace within a day return the same customer.
func (c *Client) CreateCustomer(ctx context.Context, workspaceID int64, name string) (string, error) {
	var customer struct {
		ID string `json:"id"`
	}
	id := strconv.FormatInt(workspaceID, 10)
	err := c.call(ctx, http.MethodPost, "/v1/customers", url.Values{
		"name": {name}, "metadata[labic_workspace_id]": {id},
	}, "labic-workspace-"+id, &customer)
	if err == nil && customer.ID == "" {
		err = errors.New("stripe: empty customer id")
	}
	return customer.ID, err
}

func (c *Client) redirect(ctx context.Context, path string, form url.Values) (string, error) {
	var session struct {
		URL string `json:"url"`
	}
	err := c.call(ctx, http.MethodPost, path, form, "", &session)
	if err == nil && !strings.HasPrefix(session.URL, "https://") {
		err = errors.New("stripe: session has no URL")
	}
	return session.URL, err
}

func (c *Client) checkout(ctx context.Context, mode, customerID, priceID string, quantity int, returnURL string, extra url.Values) (string, error) {
	form := url.Values{
		"mode": {mode}, "customer": {customerID},
		"line_items[0][price]": {priceID}, "line_items[0][quantity]": {strconv.Itoa(quantity)},
		"success_url": {returnURL}, "cancel_url": {returnURL},
		"integration_identifier": {integrationID},
	}
	if c.tax {
		form.Set("automatic_tax[enabled]", "true")
		form.Set("tax_id_collection[enabled]", "true")
		form.Set("billing_address_collection", "required")
		form.Set("customer_update[address]", "auto")
		form.Set("customer_update[name]", "auto")
	}
	for name, values := range extra {
		form[name] = values
	}
	return c.redirect(ctx, "/v1/checkout/sessions", form)
}

// Checkout returns the address of a hosted page that subscribes the customer.
func (c *Client) Checkout(ctx context.Context, customerID, priceID, returnURL string) (string, error) {
	return c.checkout(ctx, "subscription", customerID, priceID, 1, returnURL, nil)
}

// CheckoutPacks returns the address of a hosted page that sells packs once and
// writes an invoice. The page shows terms beside its button.
func (c *Client) CheckoutPacks(ctx context.Context, customerID, priceID string, quantity int, terms, returnURL string) (string, error) {
	return c.checkout(ctx, "payment", customerID, priceID, quantity, returnURL, url.Values{"invoice_creation[enabled]": {"true"}, "custom_text[submit][message]": {terms}})
}

// Purchase is a Checkout session for packs.
type Purchase struct {
	Customer      string
	PaymentIntent string
	// Paid is set for a one-time purchase when the money has arrived.
	Paid bool
	// Packs is zero until then.
	Packs int64
}

// Purchase reads a finished session and counts the packs with one of the
// prices.
func (c *Client) Purchase(ctx context.Context, sessionID string, priceIDs []string) (Purchase, error) {
	var session struct {
		Mode          string `json:"mode"`
		PaymentStatus string `json:"payment_status"`
		Customer      string `json:"customer"`
		PaymentIntent string `json:"payment_intent"`
		LineItems     struct {
			Data []struct {
				Quantity int64 `json:"quantity"`
				Price    struct {
					ID string `json:"id"`
				} `json:"price"`
			} `json:"data"`
		} `json:"line_items"`
	}
	if err := c.call(ctx, http.MethodGet, "/v1/checkout/sessions/"+url.PathEscape(sessionID), url.Values{"expand[]": {"line_items"}}, "", &session); err != nil {
		return Purchase{}, err
	}
	purchase := Purchase{Customer: session.Customer, PaymentIntent: session.PaymentIntent}
	purchase.Paid = session.Mode == "payment" && session.PaymentStatus == "paid"
	if purchase.Paid {
		for _, item := range session.LineItems.Data {
			if slices.Contains(priceIDs, item.Price.ID) {
				purchase.Packs += item.Quantity
			}
		}
	}
	return purchase, nil
}

// Payment is what became of a payment.
type Payment struct {
	Customer string
	Amount   int64
	Refunded int64
	// Disputed is set while a dispute is open or after it was lost.
	Disputed bool
}

// Payment reads the refunds and disputes of a payment.
func (c *Client) Payment(ctx context.Context, paymentIntent string) (Payment, error) {
	var intent struct {
		Customer     string `json:"customer"`
		LatestCharge struct {
			Amount         int64 `json:"amount"`
			AmountRefunded int64 `json:"amount_refunded"`
			// Disputed stays set after a dispute is won.
			Disputed bool `json:"disputed"`
		} `json:"latest_charge"`
	}
	if err := c.call(ctx, http.MethodGet, "/v1/payment_intents/"+url.PathEscape(paymentIntent), url.Values{"expand[]": {"latest_charge"}}, "", &intent); err != nil {
		return Payment{}, err
	}
	payment := Payment{Customer: intent.Customer, Amount: intent.LatestCharge.Amount, Refunded: intent.LatestCharge.AmountRefunded}
	if !intent.LatestCharge.Disputed {
		return payment, nil
	}
	var disputes struct {
		Data []struct {
			Status string `json:"status"`
		} `json:"data"`
	}
	if err := c.call(ctx, http.MethodGet, "/v1/disputes", url.Values{"payment_intent": {paymentIntent}, "limit": {"100"}}, "", &disputes); err != nil {
		return Payment{}, err
	}
	for _, dispute := range disputes.Data {
		switch dispute.Status {
		case "won", "prevented", "warning_needs_response", "warning_under_review", "warning_closed":
			// The money is not withdrawn, or it came back.
		default:
			payment.Disputed = true
		}
	}
	return payment, nil
}

// Portal returns the address where the customer changes or cancels the plan.
func (c *Client) Portal(ctx context.Context, customerID, returnURL string) (string, error) {
	form := url.Values{"customer": {customerID}, "return_url": {returnURL}}
	if c.portal != "" {
		form.Set("configuration", c.portal)
	}
	return c.redirect(ctx, "/v1/billing_portal/sessions", form)
}

// Subscription is a subscription that still gives access.
type Subscription struct {
	Prices []string
	// PastDue is set while Stripe retries a failed payment.
	PastDue bool
	// EndsAt is set when the subscription was cancelled and still runs.
	EndsAt *time.Time
}

// Subscriptions returns the customer's subscriptions that give access. A past
// due subscription does so until the account's settings cancel it.
func (c *Client) Subscriptions(ctx context.Context, customerID string) ([]Subscription, error) {
	var list struct {
		Data []struct {
			Status   string `json:"status"`
			CancelAt int64  `json:"cancel_at"`
			Items    struct {
				Data []struct {
					Price struct {
						ID string `json:"id"`
					} `json:"price"`
				} `json:"data"`
			} `json:"items"`
		} `json:"data"`
	}
	if err := c.call(ctx, http.MethodGet, "/v1/subscriptions", url.Values{"customer": {customerID}, "limit": {"100"}}, "", &list); err != nil {
		return nil, err
	}
	out := []Subscription{}
	for _, row := range list.Data {
		switch row.Status {
		case "active", "trialing", "past_due":
			subscription := Subscription{PastDue: row.Status == "past_due"}
			if row.CancelAt != 0 {
				at := time.Unix(row.CancelAt, 0).UTC()
				subscription.EndsAt = &at
			}
			for _, item := range row.Items.Data {
				subscription.Prices = append(subscription.Prices, item.Price.ID)
			}
			out = append(out, subscription)
		}
	}
	return out, nil
}

// Close ends everything that can still charge a customer: Checkout sessions that are open, and then subscriptions, at once and without a refund. It returns how many subscriptions it cancelled. Invoices stay. Repeat it after an error.
func (c *Client) Close(ctx context.Context, customerID string) (int, error) {
	var sessions, subscriptions struct {
		Data []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"data"`
	}
	if err := c.call(ctx, http.MethodGet, "/v1/checkout/sessions", url.Values{"customer": {customerID}, "status": {"open"}, "limit": {"100"}}, "", &sessions); err != nil {
		return 0, err
	}
	for _, session := range sessions.Data {
		if err := c.call(ctx, http.MethodPost, "/v1/checkout/sessions/"+url.PathEscape(session.ID)+"/expire", nil, "", nil); err != nil {
			return 0, err
		}
	}
	// Without a status, Stripe lists all that are not cancelled, also the unpaid and paused ones.
	if err := c.call(ctx, http.MethodGet, "/v1/subscriptions", url.Values{"customer": {customerID}, "limit": {"100"}}, "", &subscriptions); err != nil {
		return 0, err
	}
	cancelled := 0
	for _, subscription := range subscriptions.Data {
		if subscription.Status == "canceled" || subscription.Status == "incomplete_expired" {
			continue
		}
		if err := c.call(ctx, http.MethodDelete, "/v1/subscriptions/"+url.PathEscape(subscription.ID), nil, "", nil); err != nil {
			return cancelled, err
		}
		cancelled++
	}
	return cancelled, nil
}

// Event is the part of a webhook the control plane needs. It only says which
// customer changed; the current state is then read from the API, so repeated and
// reordered events are harmless.
type Event struct {
	ID       string
	Type     string
	ObjectID string
	Customer string
	// PaymentIntent and Charge are set for charges, disputes and warnings.
	PaymentIntent string
	Charge        string
}

// ParseEvent checks the signature and the mode, and reads the event. Events
// that the control plane does not subscribe to can have other shapes and fail.
func (c *Client) ParseEvent(payload []byte, header string, now time.Time) (Event, error) {
	timestamp, signatures := "", []string{}
	for _, part := range strings.Split(header, ",") {
		name, value, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch name {
		case "t":
			timestamp = value
		case "v1":
			signatures = append(signatures, value)
		}
	}
	seconds, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil || now.Sub(time.Unix(seconds, 0)).Abs() > tolerance {
		return Event{}, ErrSignature
	}
	mac := hmac.New(sha256.New, []byte(c.webhookSecret))
	mac.Write([]byte(timestamp + "."))
	mac.Write(payload)
	want := mac.Sum(nil)
	valid := false
	for _, signature := range signatures {
		got, err := hex.DecodeString(signature)
		valid = valid || (err == nil && hmac.Equal(got, want))
	}
	if !valid {
		return Event{}, ErrSignature
	}
	var event struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Livemode bool   `json:"livemode"`
		Data     struct {
			Object struct {
				ID            string `json:"id"`
				Customer      string `json:"customer"`
				PaymentIntent string `json:"payment_intent"`
				Charge        string `json:"charge"`
			} `json:"object"`
		} `json:"data"`
	}
	if err := json.Unmarshal(payload, &event); err != nil {
		return Event{}, err
	}
	if event.Livemode != c.live {
		return Event{}, ErrMode
	}
	object := event.Data.Object
	return Event{ID: event.ID, Type: event.Type, ObjectID: object.ID, Customer: object.Customer, PaymentIntent: object.PaymentIntent, Charge: object.Charge}, nil
}
