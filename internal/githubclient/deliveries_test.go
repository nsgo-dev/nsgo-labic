package githubclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func deliveryClient(t *testing.T, handler http.HandlerFunc) *HTTPClient {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The App itself asks, with a signed token of three parts and not with one of an installation.
		if token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "); strings.Count(token, ".") != 2 {
			t.Errorf("authorization = %q", r.Header.Get("Authorization"))
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	return New(1, "id", "secret", "labic", server.URL, server.URL+"/login/oauth", testKey(t), server.Client())
}

func TestWebhookDeliveries(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	requests := 0
	// Every page has one delivery, which is an hour older than the one before.
	client := deliveryClient(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		page := 1
		if cursor := r.URL.Query().Get("cursor"); cursor != "" {
			fmt.Sscanf(cursor, "v1_%d", &page)
		}
		if r.Method != http.MethodGet || r.URL.Path != "/app/hook/deliveries" || r.URL.Query().Get("per_page") != "100" {
			t.Errorf("request = %s %s", r.Method, r.URL)
		}
		if page < 6 {
			w.Header().Set("Link", fmt.Sprintf(`<https://elsewhere.test/app/hook/deliveries?cursor=v1_0&per_page=100>; rel="prev", <https://elsewhere.test/app/hook/deliveries?cursor=v1_%d&per_page=100>; rel="next"`, page+1))
		}
		fmt.Fprintf(w, `[{"id":%d,"guid":"g%d","delivered_at":%q,"redelivery":%v,"status":"failed to connect","status_code":502,"event":"workflow_job","action":null}]`, page, page, now.Add(-time.Duration(page)*time.Hour).Format(time.RFC3339), page == 1)
	})
	for name, test := range map[string]struct {
		since                    time.Duration
		pages, want, wantRequest int
	}{"until a time": {150 * time.Minute, 10, 2, 3}, "until a page": {24 * time.Hour, 4, 4, 4}, "until the end": {24 * time.Hour, 10, 6, 6}} {
		requests = 0
		deliveries, err := client.WebhookDeliveries(context.Background(), now.Add(-test.since), test.pages)
		if err != nil || len(deliveries) != test.want || requests != test.wantRequest {
			t.Fatalf("%s: %d deliveries in %d requests, %v", name, len(deliveries), requests, err)
		}
		if first := deliveries[0]; first.ID != 1 || first.GUID != "g1" || !first.Redelivery || first.StatusCode != 502 || first.Event != "workflow_job" || !first.DeliveredAt.Equal(now.Add(-time.Hour)) || first.Worked() || deliveries[1].Redelivery {
			t.Fatalf("%s: %+v", name, deliveries)
		}
	}
	client = deliveryClient(t, answer(http.StatusForbidden, `{}`))
	if _, err := client.WebhookDeliveries(context.Background(), now, 1); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("refused = %v", err)
	}
}

func TestRedeliverWebhook(t *testing.T) {
	status, request := http.StatusAccepted, ""
	client := deliveryClient(t, func(w http.ResponseWriter, r *http.Request) {
		request = r.Method + " " + r.URL.Path
		answer(status, `{}`)(w, r)
	})
	if err := client.RedeliverWebhook(context.Background(), 42); err != nil || request != "POST /app/hook/deliveries/42/attempts" {
		t.Fatalf("%s = %v", request, err)
	}
	for code, gone := range map[int]bool{400: true, 404: true, 422: true, 401: false, 403: false, 429: false, 500: false} {
		status = code
		if err := client.RedeliverWebhook(context.Background(), 42); err == nil || errors.Is(err, ErrGone) != gone {
			t.Errorf("%d = %v", code, err)
		}
	}
}
