package stripe

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestCloseEndsWhatCanCharge(t *testing.T) {
	calls, fail := []string{}, ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := r.Method + " " + r.URL.Path
		calls = append(calls, call)
		if call == fail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if r.Method == http.MethodGet && r.URL.Query().Get("customer") != "cus_1" {
			t.Errorf("%s asks for %v", call, r.URL.Query())
		}
		switch call {
		case "GET /v1/checkout/sessions":
			io.WriteString(w, `{"data":[{"id":"cs_1","status":"open"}]}`)
		case "GET /v1/subscriptions":
			io.WriteString(w, `{"data":[{"id":"sub_1","status":"active"},{"id":"sub_2","status":"unpaid"},{"id":"sub_3","status":"canceled"}]}`)
		default:
			io.WriteString(w, `{}`)
		}
	}))
	defer server.Close()
	client, err := New(Options{Key: "rk_test_x", Base: server.URL}, http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	cancelled, err := client.Close(context.Background(), "cus_1")
	// An open Checkout could make another subscription, so it ends first.
	want := []string{"GET /v1/checkout/sessions", "POST /v1/checkout/sessions/cs_1/expire", "GET /v1/subscriptions", "DELETE /v1/subscriptions/sub_1", "DELETE /v1/subscriptions/sub_2"}
	if err != nil || cancelled != 2 || !slices.Equal(calls, want) {
		t.Fatalf("cancelled %d, %v, calls %v", cancelled, err, calls)
	}
	fail = "DELETE /v1/subscriptions/sub_2"
	if cancelled, err := client.Close(context.Background(), "cus_1"); err == nil || cancelled != 1 {
		t.Fatalf("a failed cancellation = %d, %v", cancelled, err)
	}
}
