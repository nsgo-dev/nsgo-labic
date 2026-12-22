package githubclient

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSourceTokenIsScopedAndRevoked(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	sha := strings.Repeat("0123456789", 4)
	revoked := 0
	mux := http.NewServeMux()
	mux.HandleFunc("POST /app/installations/10/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			RepositoryIDs []int64           `json:"repository_ids"`
			Permissions   map[string]string `json:"permissions"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		if len(body.RepositoryIDs) != 1 || body.RepositoryIDs[0] != 101 || len(body.Permissions) != 1 || body.Permissions["contents"] != "read" {
			t.Errorf("token request = %+v", body)
		}
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"token":"scoped"}`))
	})
	mux.HandleFunc("GET /repos/acme/one/commits/{ref}", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer scoped" || r.PathValue("ref") != "feature/x" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			return
		}
		w.Write([]byte(sha))
	})
	mux.HandleFunc("DELETE /installation/token", func(w http.ResponseWriter, r *http.Request) {
		revoked++
		w.WriteHeader(http.StatusNoContent)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	client := New(1, "id", "secret", "app", server.URL, server.URL, key, nil)
	got, err := client.ResolveCommit(context.Background(), 10, 101, "acme/one", "feature/x")
	if err != nil || got != sha {
		t.Fatalf("commit = %q, %v", got, err)
	}
	if _, err := client.ResolveCommit(context.Background(), 10, 101, "acme/one", "none"); !errors.Is(err, ErrRefNotFound) {
		t.Fatalf("missing ref = %v", err)
	}
	if revoked != 2 {
		t.Fatalf("revoked = %d", revoked)
	}
}
