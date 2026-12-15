package githubclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRemoveRunnerFindsPageAndDeletes(t *testing.T) {
	key := testKey(t)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /app/installations/42/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"token":"installation-token"}`))
	})
	mux.HandleFunc("GET /repos/acme/one/actions/runners", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer installation-token" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.URL.Query().Get("page") == "1" {
			w.Write([]byte(`{"total_count":2,"runners":[{"id":11,"name":"labic-1-1"},{"id":12,"name":"other"}]}`))
			return
		}
		w.Write([]byte(`{"total_count":2,"runners":[]}`))
	})
	deleted := ""
	mux.HandleFunc("DELETE /repos/acme/one/actions/runners/11", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer installation-token" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		deleted = "11"
		w.WriteHeader(http.StatusNoContent)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	client := New(1, "id", "secret", "labic", server.URL, server.URL+"/login/oauth", key, server.Client())
	if err := client.RemoveRunner(context.Background(), 42, "acme", "one", "labic-1-1"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if deleted != "11" {
		t.Fatalf("deleted = %q", deleted)
	}
}

func TestRemoveRunnerMissingIsSuccess(t *testing.T) {
	key := testKey(t)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /app/installations/42/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"token":"installation-token"}`))
	})
	mux.HandleFunc("GET /repos/acme/one/actions/runners", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"total_count":1,"runners":[{"id":12,"name":"other"}]}`))
	})
	mux.HandleFunc("DELETE /", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected delete %s", r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	client := New(1, "id", "secret", "labic", server.URL, server.URL+"/login/oauth", key, server.Client())
	if err := client.RemoveRunner(context.Background(), 42, "acme", "one", "missing"); err != nil {
		t.Fatalf("missing runner: %v", err)
	}
}

func TestRemoveRunnerDeleteFailure(t *testing.T) {
	key := testKey(t)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /app/installations/42/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"token":"installation-token"}`))
	})
	mux.HandleFunc("GET /repos/acme/one/actions/runners", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"total_count":1,"runners":[{"id":11,"name":"labic-1-1"}]}`))
	})
	mux.HandleFunc("DELETE /repos/acme/one/actions/runners/11", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusUnprocessableEntity)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	client := New(1, "id", "secret", "labic", server.URL, server.URL+"/login/oauth", key, server.Client())
	err := client.RemoveRunner(context.Background(), 42, "acme", "one", "labic-1-1")
	if err == nil || !strings.Contains(err.Error(), "delete runner") {
		t.Fatalf("error = %v", err)
	}
}
