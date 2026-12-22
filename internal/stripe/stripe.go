// Package stripe sells NSGo Cloud plans through Stripe Checkout. It works with
// test keys only; live keys are refused until the product launches.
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

// ErrSignature reports a webhook that Stripe did not sign.
var ErrSignature = errors.New("stripe: invalid webhook signature")

type Client struct {
	key           string
	webhookSecret string
	base          string
	http          *http.Client
}

// ValidTestKey reports whether a key is a test key.
func ValidTestKey(key string) bool {
	return strings.HasPrefix(key, "rk_test_") || strings.HasPrefix(key, "sk_test_")
}

// New returns a client. An empty base uses the Stripe API.
func New(key, webhookSecret, base string, hc *http.Client) (*Client, error) {
	if !ValidTestKey(key) {
		return nil, errors.New("stripe: only test keys are accepted")
	}
	if base == "" {
		base = "https://api.stripe.com"
	}
	return &Client{key: key, webhookSecret: webhookSecret, base: strings.TrimRight(base, "/"), http: hc}, nil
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

// Checkout returns the address of a hosted page that subscribes the customer.
func (c *Client) Checkout(ctx context.Context, customerID, priceID, returnURL string) (string, error) {
	return c.redirect(ctx, "/v1/checkout/sessions", url.Values{
		"mode": {"subscription"}, "customer": {customerID},
		"line_items[0][price]": {priceID}, "line_items[0][quantity]": {"1"},
		"success_url": {returnURL}, "cancel_url": {returnURL},
		"integration_identifier": {integrationID},
	})
}

// Portal returns the address where the customer changes or cancels the plan.
func (c *Client) Portal(ctx context.Context, customerID, returnURL string) (string, error) {
	return c.redirect(ctx, "/v1/billing_portal/sessions", url.Values{"customer": {customerID}, "return_url": {returnURL}})
}

// ActivePrices returns the prices the customer has a paid subscription to.
// A past due subscription stays active while Stripe retries the payment.
func (c *Client) ActivePrices(ctx context.Context, customerID string) ([]string, error) {
	var list struct {
		Data []struct {
			Status string `json:"status"`
			Items  struct {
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
	prices := []string{}
	for _, subscription := range list.Data {
		switch subscription.Status {
		case "active", "trialing", "past_due":
			for _, item := range subscription.Items.Data {
				prices = append(prices, item.Price.ID)
			}
		}
	}
	return prices, nil
}

// Event is the part of a webhook the control plane needs. It only says which
// customer changed; the current state is then read from the API, so repeated and
// reordered events are harmless.
type Event struct {
	ID       string
	Type     string
	Live     bool
	Customer string
}

// ParseEvent checks the signature and reads the event.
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
				Customer string `json:"customer"`
			} `json:"object"`
		} `json:"data"`
	}
	if err := json.Unmarshal(payload, &event); err != nil {
		return Event{}, err
	}
	return Event{ID: event.ID, Type: event.Type, Live: event.Livemode, Customer: event.Data.Object.Customer}, nil
}
