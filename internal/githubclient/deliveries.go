package githubclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// WebhookDelivery is one attempt to send an event to the App's webhook. All attempts for an event have the same GUID.
type WebhookDelivery struct {
	ID          int64     `json:"id"`
	GUID        string    `json:"guid"`
	DeliveredAt time.Time `json:"delivered_at"`
	// Redelivery is false for the first attempt.
	Redelivery bool   `json:"redelivery"`
	StatusCode int    `json:"status_code"`
	Event      string `json:"event"`
}

// Worked reports whether the webhook accepted the event.
func (d WebhookDelivery) Worked() bool { return d.StatusCode/100 == 2 }

func (c *HTTPClient) WebhookDeliveries(ctx context.Context, since time.Time, pages int) ([]WebhookDelivery, error) {
	jwt, err := c.appJWT(time.Now())
	if err != nil {
		return nil, err
	}
	var out []WebhookDelivery
	query := url.Values{"per_page": {"100"}}
	for range pages {
		var page []WebhookDelivery
		header, err := c.callJSON(ctx, jwt, http.MethodGet, "/app/hook/deliveries?"+query.Encode(), nil, &page)
		if err != nil {
			return nil, err
		}
		for _, delivery := range page {
			if delivery.DeliveredAt.Before(since) {
				return out, nil
			}
			out = append(out, delivery)
		}
		cursor := nextCursor(header.Get("Link"))
		if cursor == "" {
			break
		}
		query.Set("cursor", cursor)
	}
	return out, nil
}

// nextCursor reads the cursor of the next page from a Link header, such as <https://api.github.com/app/hook/deliveries?cursor=v1_1>; rel="next".
func nextCursor(link string) string {
	for part := range strings.SplitSeq(link, ",") {
		target, params, _ := strings.Cut(strings.TrimSpace(part), ">")
		if !strings.Contains(params, `rel="next"`) {
			continue
		}
		if next, err := url.Parse(strings.TrimPrefix(target, "<")); err == nil {
			return next.Query().Get("cursor")
		}
	}
	return ""
}

func (c *HTTPClient) RedeliverWebhook(ctx context.Context, id int64) error {
	jwt, err := c.appJWT(time.Now())
	if err != nil {
		return err
	}
	var answer struct{}
	_, err = c.callJSON(ctx, jwt, http.MethodPost, fmt.Sprintf("/app/hook/deliveries/%d/attempts", id), nil, &answer)
	var status *statusError
	if errors.As(err, &status) && (status.code == http.StatusBadRequest || status.code == http.StatusUnprocessableEntity) {
		return fmt.Errorf("%w: %w", ErrGone, err)
	}
	return err
}
