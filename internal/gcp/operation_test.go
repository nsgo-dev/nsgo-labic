package gcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fakeCompute answers token requests, and everything else with answer.
func fakeCompute(t *testing.T, answer http.HandlerFunc) (*HTTPClient, []byte) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"access_token":"gcp-token"}`))
	})
	mux.HandleFunc("/projects/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer gcp-token" {
			t.Errorf("%s %s without the token", r.Method, r.URL)
		}
		answer(w, r)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	client := New(server.URL, server.URL+"/token", server.Client())
	client.poll = time.Millisecond
	return client, serviceAccountJSON(t, server.URL+"/token")
}

func class(err error) error {
	for _, class := range []error{ErrCapacity, ErrQuota, ErrConfiguration} {
		if errors.Is(err, class) {
			return class
		}
	}
	return nil
}

func TestWaitOperation(t *testing.T) {
	failed := func(status int, code string) string {
		return fmt.Sprintf(`{"status":"DONE","httpErrorStatusCode":%d,"error":{"errors":[{"code":%q,"message":"why it failed"}]}}`, status, code)
	}
	for name, test := range map[string]struct {
		done   string
		failed bool
		class  error
	}{
		"success":       {done: `{"status":"DONE"}`},
		"full zone":     {failed(503, "ZONE_RESOURCE_POOL_EXHAUSTED_WITH_DETAILS"), true, ErrCapacity},
		"full subnet":   {failed(400, "IP_SPACE_EXHAUSTED"), true, ErrCapacity},
		"quota":         {failed(403, "QUOTA_EXCEEDED"), true, ErrQuota},
		"missing image": {failed(404, "RESOURCE_NOT_FOUND"), true, ErrConfiguration},
		"fault":         {failed(500, "INTERNAL_ERROR"), true, nil},
	} {
		t.Run(name, func(t *testing.T) {
			requests := 0
			client, credentials := fakeCompute(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/projects/demo/zones/us-central1-a/operations/operation-1" {
					t.Errorf("request = %s %s", r.Method, r.URL)
				}
				requests++
				switch requests {
				case 1:
					w.Write([]byte(`{"status":"RUNNING"}`))
				case 2:
					w.WriteHeader(http.StatusBadGateway)
				default:
					w.Write([]byte(test.done))
				}
			})
			err := client.WaitOperation(context.Background(), credentials, "demo", "us-central1-a", "operation-1")
			if (err != nil) != test.failed || class(err) != test.class || requests != 3 {
				t.Fatalf("after %d requests: %v", requests, err)
			}
			if test.failed && !strings.Contains(err.Error(), "why it failed") {
				t.Fatalf("the reason is missing: %v", err)
			}
		})
	}
}

func TestWaitOperationEnds(t *testing.T) {
	client, credentials := fakeCompute(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"status":"PENDING"}`))
	})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := client.WaitOperation(ctx, credentials, "demo", "z", "operation-1"); !errors.Is(err, context.DeadlineExceeded) || class(err) != nil {
		t.Fatalf("unfinished operation = %v", err)
	}
	client, credentials = fakeCompute(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusForbidden) })
	if err := client.WaitOperation(context.Background(), credentials, "demo", "z", "operation-1"); err == nil || class(err) != nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("operation without permission = %v", err)
	}
}

func TestWaitOperationSurvivesTokenFaults(t *testing.T) {
	tokens := 0
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		if tokens++; tokens == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte(`{"access_token":"gcp-token"}`))
	})
	mux.HandleFunc("GET /projects/demo/zones/z/operations/operation-1", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"status":"DONE"}`))
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	client := New(server.URL, server.URL+"/token", server.Client())
	client.poll = time.Millisecond
	if err := client.WaitOperation(context.Background(), serviceAccountJSON(t, server.URL+"/token"), "demo", "z", "operation-1"); err != nil || tokens != 2 {
		t.Fatalf("after %d tokens: %v", tokens, err)
	}
}

func TestCreateInstanceErrorClasses(t *testing.T) {
	for name, test := range map[string]struct {
		status int
		body   string
		class  error
	}{
		"full zone":    {503, `{"error":{"message":"no room","errors":[{"reason":"ZONE_RESOURCE_POOL_EXHAUSTED"}]}}`, ErrCapacity},
		"quota":        {403, `{"error":{"message":"CPUS","errors":[{"reason":"quotaExceeded"}]}}`, ErrQuota},
		"request rate": {403, `{"error":{"message":"slow down","errors":[{"reason":"rateLimitExceeded"}]}}`, ErrQuota},
		"too many":     {429, ``, ErrQuota},
		"permission":   {403, `{"error":{"message":"not allowed","errors":[{"reason":"forbidden"}]}}`, ErrConfiguration},
		"bad request":  {400, `{"error":{"message":"bad disk","errors":[{"reason":"invalid"}]}}`, ErrConfiguration},
		"policy":       {412, `{"error":{"message":"constraint","errors":[{"reason":"conditionNotMet"}]}}`, ErrConfiguration},
		"fault":        {500, `not JSON`, nil},
	} {
		client, credentials := fakeCompute(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(test.status)
			io.WriteString(w, test.body)
		})
		_, err := client.CreateInstance(context.Background(), credentials, Spec{Project: "demo", Zone: "z", MachineType: "m", Image: "i", Name: "n"})
		if err == nil || class(err) != test.class {
			t.Errorf("%s = %v", name, err)
		}
	}
	client := New("https://compute.test", "https://token.test", nil)
	if err := client.WaitOperation(context.Background(), []byte("{}"), "demo", "z", "o"); err == nil || class(err) != nil {
		t.Errorf("bad credentials = %v", err)
	}
}

func TestListInstances(t *testing.T) {
	var filters, tokens []string
	client, credentials := fakeCompute(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/projects/demo/zones/us-central1-a/instances" {
			t.Errorf("request = %s %s", r.Method, r.URL)
		}
		query := r.URL.Query()
		filters, tokens = append(filters, query.Get("filter")), append(tokens, query.Get("pageToken"))
		if query.Get("pageToken") == "" {
			w.Write([]byte(`{"nextPageToken":"more","items":[
				{"name":"one","status":"RUNNING","creationTimestamp":"2026-12-29T01:02:03.000-08:00","labels":{"managed-by":"labic-builds","labic-deployment":"cloud"}},
				{"name":"foreign","status":"RUNNING","creationTimestamp":"2026-12-29T01:02:03.000-08:00","labels":{"managed-by":"labic-builds","labic-deployment":"staging"}}]}`))
			return
		}
		w.Write([]byte(`{"items":[{"name":"two","status":"TERMINATED","creationTimestamp":"2026-12-29T01:02:03.000-08:00","labels":{"managed-by":"labic-builds","labic-deployment":"cloud"}}]}`))
	})
	list, err := client.ListInstances(context.Background(), credentials, "demo", "us-central1-a", map[string]string{"managed-by": "labic-builds", "labic-deployment": "cloud"})
	if err != nil || len(list) != 2 || list[0].Name != "one" || list[1].Name != "two" || list[1].Status != "TERMINATED" {
		t.Fatalf("instances = %+v, %v", list, err)
	}
	if want := time.Date(2026, 12, 29, 9, 2, 3, 0, time.UTC); !list[0].CreatedAt.Equal(want) {
		t.Fatalf("created at %v", list[0].CreatedAt)
	}
	if want := `(labels.labic-deployment = "cloud") (labels.managed-by = "labic-builds")`; filters[0] != want || filters[1] != want || tokens[1] != "more" {
		t.Fatalf("filters = %q, tokens = %q", filters, tokens)
	}
}
