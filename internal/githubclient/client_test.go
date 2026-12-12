package githubclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClientAgainstStub(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("exchange method = %s", r.Method)
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		if r.Form.Get("code") != "good" {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"error":"bad_verification_code"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"access_token":"ghu_test","token_type":"bearer"}`))
	})
	mux.HandleFunc("/user", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghu_test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`{"id":7,"login":"octo","name":"Octo","avatar_url":"https://example.org/a.png"}`))
	})
	mux.HandleFunc("/user/installations", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"installations":[{"id":11,"account":{"login":"octo-org"}}]}`))
	})
	mux.HandleFunc("/user/installations/11/repositories", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"repositories":[{"id":21,"full_name":"octo-org/one","private":true}]}`))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	client := New(0, "id", "secret", "labic", server.URL, server.URL+"/login/oauth", nil, server.Client())
	ctx := context.Background()

	if got := client.AuthorizeURL("state-1"); !strings.Contains(got, "state=state-1") || !strings.Contains(got, "client_id=id") {
		t.Fatalf("authorize url = %q", got)
	}
	if got := client.InstallURL("state-2"); !strings.HasSuffix(got, server.URL+"/apps/labic/installations/new?state=state-2") {
		t.Fatalf("install url = %q", got)
	}

	token, err := client.ExchangeCode(ctx, "good")
	if err != nil || token != "ghu_test" {
		t.Fatalf("exchange = %q %v", token, err)
	}
	if _, err := client.ExchangeCode(ctx, "bad"); err == nil {
		t.Fatal("bad code must fail")
	}

	user, err := client.User(ctx, token)
	if err != nil || user.Login != "octo" || user.ID != 7 {
		t.Fatalf("user = %+v %v", user, err)
	}

	installations, err := client.Installations(ctx, token)
	if err != nil || len(installations) != 1 || installations[0].AccountLogin != "octo-org" {
		t.Fatalf("installations = %+v %v", installations, err)
	}

	repos, err := client.InstallationRepositories(ctx, token, 11)
	if err != nil || len(repos) != 1 || repos[0].FullName != "octo-org/one" || !repos[0].Private {
		t.Fatalf("repos = %+v %v", repos, err)
	}
}

func TestClientRejectsErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()

	client := New(0, "id", "secret", "labic", server.URL, server.URL, nil, server.Client())
	if _, err := client.User(context.Background(), "token"); err == nil {
		t.Fatal("403 must fail")
	}
}
