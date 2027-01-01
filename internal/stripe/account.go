package stripe

import (
	"context"
	"net/http"
	"net/url"
)

// WebhookEvents are the events that the control plane needs.
var WebhookEvents = []string{
	"checkout.session.completed", "checkout.session.async_payment_succeeded",
	"customer.subscription.created", "customer.subscription.updated", "customer.subscription.deleted",
	"invoice.paid", "invoice.payment_failed",
	"charge.refunded", "charge.dispute.created", "charge.dispute.closed",
	"radar.early_fraud_warning.created",
}

// Price is a price of the account.
type Price struct {
	Active bool `json:"active"`
	// Type is recurring or one_time.
	Type string `json:"type"`
	// UnitAmount is in the smallest unit of the currency. It is nil for a price with tiers or fractions.
	UnitAmount *int64 `json:"unit_amount"`
	Currency   string `json:"currency"`
	// Recurring is nil for a one-time price.
	Recurring *struct {
		Interval      string `json:"interval"`
		IntervalCount int    `json:"interval_count"`
	} `json:"recurring"`
}

// Price reads a price by its id.
func (c *Client) Price(ctx context.Context, id string) (Price, error) {
	var price Price
	err := c.call(ctx, http.MethodGet, "/v1/prices/"+url.PathEscape(id), nil, "", &price)
	return price, err
}

// PortalActive reports whether the client's configuration of the customer portal can be used.
func (c *Client) PortalActive(ctx context.Context) (bool, error) {
	var configuration struct {
		Active bool `json:"active"`
	}
	err := c.call(ctx, http.MethodGet, "/v1/billing_portal/configurations/"+url.PathEscape(c.portal), nil, "", &configuration)
	return configuration.Active, err
}

// WebhookEndpoint is an address that receives events.
type WebhookEndpoint struct {
	URL string `json:"url"`
	// Status is enabled or disabled.
	Status string `json:"status"`
	// EnabledEvents holds names of events, or an asterisk for all.
	EnabledEvents []string `json:"enabled_events"`
}

// WebhookEndpoints lists the account's endpoints.
func (c *Client) WebhookEndpoints(ctx context.Context) ([]WebhookEndpoint, error) {
	var list struct {
		Data []WebhookEndpoint `json:"data"`
	}
	err := c.call(ctx, http.MethodGet, "/v1/webhook_endpoints", url.Values{"limit": {"100"}}, "", &list)
	return list.Data, err
}
