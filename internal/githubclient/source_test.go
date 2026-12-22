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
	mux.HandleFunc("GET /repos/acme/one/git/ref/tags/release/1", func(w http.ResponseWriter, r *http.Request) {})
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
	for ref, want := range map[string]bool{"release/1": true, sha: false, "pull/5/head": false} {
		if got, err := client.IsBranchOrTag(context.Background(), 10, 101, "acme/one", ref); err != nil || got != want {
			t.Fatalf("%s is a branch or tag = %v, %v", ref, got, err)
		}
	}
	if revoked != 5 {
		t.Fatalf("revoked = %d", revoked)
	}
}

func TestAccessAndStatusUseNarrowTokens(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	asked, live := []string{}, 0
	status := CommitStatus{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /app/installations/10/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Permissions map[string]string `json:"permissions"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		for name, level := range body.Permissions {
			asked = append(asked, name+":"+level)
		}
		live++
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"token":"scoped"}`))
	})
	mux.HandleFunc("DELETE /installation/token", func(w http.ResponseWriter, r *http.Request) {
		live--
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /repos/acme/one/collaborators/{login}/permission", func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("login") {
		case "alice":
			w.Write([]byte(`{"permission":"read","user":{"id":1}}`))
		case "bob":
			w.Write([]byte(`{"permission":"none","user":{"id":2}}`))
		case "broken":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	})
	mux.HandleFunc("POST /repos/acme/one/statuses/abc", func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&status)
		w.WriteHeader(http.StatusCreated)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	client := New(1, "id", "secret", "app", server.URL, server.URL, key, nil)
	ctx := context.Background()
	for _, tc := range []struct {
		user User
		want bool
		fail bool
	}{
		{User{ID: 1, Login: "alice"}, true, false},
		{User{ID: 9, Login: "alice"}, false, false}, // another person took the login
		{User{ID: 2, Login: "bob"}, false, false},
		{User{ID: 3, Login: "gone"}, false, false},
		{User{ID: 4, Login: "broken"}, false, true},
	} {
		if got, err := client.CanRead(ctx, 10, 101, "acme/one", tc.user); got != tc.want || (err != nil) != tc.fail {
			t.Errorf("%+v = %v, %v", tc.user, got, err)
		}
	}
	want := CommitStatus{State: "success", TargetURL: "https://x.test/1", Description: "ready", Context: "c"}
	if err := client.SetCommitStatus(ctx, 10, 101, "acme/one", "abc", want); err != nil || status != want {
		t.Fatalf("status = %+v, %v", status, err)
	}
	if err := client.SetCommitStatus(ctx, 10, 101, "acme/one", "missing", want); err == nil {
		t.Fatal("a refused status passed")
	}
	if asked[0] != "metadata:read" || asked[len(asked)-1] != "statuses:write" || live != 0 {
		t.Fatalf("tokens = %v, live = %d", asked, live)
	}
}
