package githubclient

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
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
	object := func(path, ref, kind, sha string) {
		mux.HandleFunc("GET /repos/acme/one/git/"+path, func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"ref": %q, "object": {"type": %q, "sha": %q}}`, ref, kind, sha)
		})
	}
	branch, tag := strings.Repeat("b", 40), strings.Repeat("c", 40)
	object("ref/heads/feature/x", "refs/heads/feature/x", "commit", branch)
	object("ref/heads/both", "refs/heads/both", "commit", branch)
	object("ref/tags/both", "refs/tags/both", "commit", tag)
	object("ref/tags/release/1", "refs/tags/release/1", "tag", "outer")
	object("tags/outer", "", "tag", "inner")
	object("tags/inner", "", "commit", tag)
	object("ref/tags/tree", "refs/tags/tree", "tree", tag)
	object("ref/heads/rel", "refs/heads/release", "commit", branch)
	mux.HandleFunc("GET /repos/acme/one/contents/apps/my app/nsgo.yaml", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer scoped" || r.URL.Query().Get("ref") != sha {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Write([]byte("name: App"))
	})
	mux.HandleFunc("GET /repos/acme/one/commits/{ref}", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer scoped" || r.PathValue("ref") != sha && r.PathValue("ref") != "pull/5/head" {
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
	tests := []struct {
		kind, name string
		want       Ref
		err        error
	}{
		{"", "feature/x", Ref{Branch, branch}, nil},
		{Branch, "feature/x", Ref{Branch, branch}, nil},
		{Tag, "feature/x", Ref{}, ErrRefNotFound},
		{"", "release/1", Ref{Tag, tag}, nil},
		{"", "both", Ref{}, ErrAmbiguousRef},
		{Branch, "both", Ref{Branch, branch}, nil},
		{Tag, "both", Ref{Tag, tag}, nil},
		{"", "pull/5/head", Ref{"", sha}, nil},
		{"", sha, Ref{"", sha}, nil},
		{"", "none", Ref{}, ErrRefNotFound},
		{"", "tree", Ref{}, ErrRefNotFound},
		{"", "rel", Ref{}, ErrRefNotFound},
	}
	for _, test := range tests {
		if got, err := client.ResolveRef(context.Background(), 10, 101, "acme/one", test.kind, test.name); got != test.want || !errors.Is(err, test.err) {
			t.Errorf("%s %s = %+v, %v", test.kind, test.name, got, err)
		}
	}
	for file, want := range map[string]bool{"apps/my app/nsgo.yaml": true, "nsgo.yaml": false} {
		if got, err := client.HasFile(context.Background(), 10, 101, "acme/one", sha, file); err != nil || got != want {
			t.Fatalf("%s is there = %v, %v", file, got, err)
		}
	}
	if _, err := client.HasFile(context.Background(), 10, 101, "acme/one", "main", "apps/my app/nsgo.yaml"); err == nil {
		t.Fatal("an outage counts as an answer")
	}
	if name, content, err := client.FirstFile(context.Background(), 10, 101, "acme/one", sha, []string{"go.mod", "apps/my app/nsgo.yaml", "nsgo.yaml"}); err != nil || name != "apps/my app/nsgo.yaml" || string(content) != "name: App" {
		t.Fatalf("first file = %q, %q, %v", name, content, err)
	}
	if revoked != len(tests)+4 {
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
		case "carol", "dave":
			w.Write([]byte(map[string]string{"carol": `{"permission":"write","user":{"id":5}}`, "dave": `{"permission":"admin","user":{"id":6}}`}[r.PathValue("login")]))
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
		want Access
		fail bool
	}{
		{User{ID: 1, Login: "alice"}, Read, false},
		{User{ID: 5, Login: "carol"}, Write, false},
		{User{ID: 6, Login: "dave"}, Admin, false},
		{User{ID: 9, Login: "dave"}, NoAccess, false}, // another person took the login
		{User{ID: 2, Login: "bob"}, NoAccess, false},
		{User{ID: 3, Login: "gone"}, NoAccess, false},
		{User{ID: 4, Login: "broken"}, NoAccess, true},
	} {
		if got, err := client.Access(ctx, 10, 101, "acme/one", tc.user); got != tc.want || (err != nil) != tc.fail {
			t.Errorf("%+v = %v, %v", tc.user, got, err)
		}
	}
	want := CommitStatus{State: "success", TargetURL: "https://x.test/1", Description: "ready", Context: "c"}
	if err := client.SetCommitStatus(ctx, 10, 101, "acme/one", "abc", want); err != nil || status != want {
		t.Fatalf("status = %+v, %v", status, err)
	}
	if err := client.SetCommitStatus(ctx, 10, 101, "acme/one", "missing", want); !errors.Is(err, ErrRefused) {
		t.Fatalf("a refused status = %v", err)
	}
	if asked[0] != "metadata:read" || asked[len(asked)-1] != "statuses:write" || live != 0 {
		t.Fatalf("tokens = %v, live = %d", asked, live)
	}
}

// Only a repository that is gone ends a build at once. Everything else may pass.
func TestSourceTokenOfALostRepository(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	for code, gone := range map[int]bool{404: true, 422: true, 401: false, 403: false, 429: false, 500: false} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
		client := New(1, "id", "secret", "app", server.URL, server.URL, key, nil)
		if token, err := client.SourceToken(context.Background(), 10, 101); err == nil || token != "" || errors.Is(err, ErrGone) != gone {
			t.Errorf("%d = %q, %v", code, token, err)
		}
		server.Close()
	}
}

// TestRefusalsDifferFromOutages decides which requests are worth another try.
func TestRefusalsDifferFromOutages(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		code    int
		header  string
		refused bool
	}{
		"bad gateway":                           {http.StatusBadGateway, "", false},
		"rate limit":                            {http.StatusTooManyRequests, "", false},
		"secondary rate limit":                  {http.StatusForbidden, "Retry-After: 60", false},
		"secondary rate limit without a header": {http.StatusForbidden, "", false},
		"hourly rate limit":                     {http.StatusForbidden, "X-RateLimit-Remaining: 0", false},
		"rate limit not used":                   {http.StatusForbidden, "X-RateLimit-Remaining: 12", true},
		"wrong signature":                       {http.StatusUnauthorized, "", false},
		"no permission":                         {http.StatusForbidden, "", true},
		"App removed":                           {http.StatusNotFound, "", true},
		"not in installation":                   {http.StatusUnprocessableEntity, "", true},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if field, value, ok := strings.Cut(tc.header, ": "); ok {
				w.Header().Set(field, value)
			}
			w.WriteHeader(tc.code)
			if name == "secondary rate limit without a header" {
				w.Write([]byte(`{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`))
			}
		}))
		client := New(1, "id", "secret", "app", server.URL, server.URL, key, nil)
		_, accessErr := client.Access(context.Background(), 10, 101, "acme/one", User{ID: 1, Login: "alice"})
		statusErr := client.SetCommitStatus(context.Background(), 10, 101, "acme/one", "abc", CommitStatus{})
		server.Close()
		for _, err := range []error{accessErr, statusErr} {
			if err == nil || errors.Is(err, ErrRefused) != tc.refused {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	client := New(1, "id", "secret", "app", server.URL, server.URL, key, nil)
	if err := client.SetCommitStatus(context.Background(), 10, 101, "acme/one", "abc", CommitStatus{}); err == nil || errors.Is(err, ErrRefused) {
		t.Errorf("no answer = %v", err)
	}
}

func TestInstallationRepositoriesHavePermissions(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"repositories":[{"id":1,"permissions":{"admin":true,"push":true,"pull":true}},{"id":2,"permissions":{"push":true}},{"id":3,"permissions":{"pull":true}},{"id":4}]}`))
	}))
	defer server.Close()
	repos, err := New(1, "id", "secret", "app", server.URL, server.URL, nil, nil).InstallationRepositories(context.Background(), "token", 10)
	if err != nil {
		t.Fatal(err)
	}
	got := []Access{}
	for _, repo := range repos {
		got = append(got, repo.Access())
	}
	if want := []Access{Admin, Write, Read, Read}; !slices.Equal(got, want) {
		t.Fatalf("access = %v", got)
	}
}
