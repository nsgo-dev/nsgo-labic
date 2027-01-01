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
		w.Write([]byte(`{"installations":[{"id":11,"account":{"login":"octo-org"},"repository_selection":"all"}]}`))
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

	granted, err := client.ExchangeCode(ctx, "good")
	if err != nil || granted != (Token{Access: "ghu_test"}) {
		t.Fatalf("exchange = %+v %v", granted, err)
	}
	token := granted.Access
	if _, err := client.ExchangeCode(ctx, "bad"); err == nil {
		t.Fatal("bad code must fail")
	}

	user, err := client.User(ctx, token)
	if err != nil || user.Login != "octo" || user.ID != 7 {
		t.Fatalf("user = %+v %v", user, err)
	}

	installations, err := client.Installations(ctx, token)
	if err != nil || len(installations) != 1 || installations[0].AccountLogin != "octo-org" || !installations[0].All {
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

func TestRefreshToken(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /access_token", func(w http.ResponseWriter, r *http.Request) {
		if r.PostFormValue("client_id") != "id" || r.PostFormValue("client_secret") != "secret" {
			t.Errorf("form = %v", r.PostForm)
		}
		switch {
		case r.PostFormValue("code") == "good":
			w.Write([]byte(`{"access_token":"ghu_1","expires_in":28800,"refresh_token":"ghr_1","refresh_token_expires_in":15897600}`))
		case r.PostFormValue("grant_type") == "refresh_token" && r.PostFormValue("refresh_token") == "ghr_1":
			w.Write([]byte(`{"access_token":"ghu_2","expires_in":28800,"refresh_token":"ghr_2"}`))
		case r.PostFormValue("refresh_token") == "ghr_down":
			w.WriteHeader(http.StatusBadGateway)
		default:
			w.Write([]byte(`{"error":"bad_refresh_token"}`))
		}
	})
	mux.HandleFunc("GET /user", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
	server := httptest.NewServer(mux)
	defer server.Close()
	client := New(0, "id", "secret", "labic", server.URL, server.URL, nil, server.Client())
	ctx := context.Background()

	token, err := client.ExchangeCode(ctx, "good")
	if err != nil || token.Access != "ghu_1" || token.Refresh != "ghr_1" {
		t.Fatalf("exchange = %+v %v", token, err)
	}
	if left := time.Until(token.ExpiresAt); left < 7*time.Hour || left > 8*time.Hour {
		t.Fatalf("the token ends in %v", left)
	}
	if token, err = client.RefreshToken(ctx, token.Refresh); err != nil || token.Access != "ghu_2" || token.Refresh != "ghr_2" {
		t.Fatalf("refresh = %+v %v", token, err)
	}
	if _, err := client.RefreshToken(ctx, "ghr_revoked"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("revoked refresh token = %v", err)
	}
	if _, err := client.RefreshToken(ctx, "ghr_down"); err == nil || errors.Is(err, ErrUnauthorized) {
		t.Fatalf("an outage of GitHub = %v", err)
	}
	if _, err := client.User(ctx, token.Access); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("revoked access token = %v", err)
	}
}

func TestInstallationsReadsAllPages(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		first, count := 1, 100
		if r.URL.Query().Get("page") == "2" {
			first, count = 101, 1
		}
		items := make([]string, count)
		for i := range items {
			items[i] = fmt.Sprintf(`{"id":%d}`, first+i)
		}
		fmt.Fprintf(w, `{"installations":[%s]}`, strings.Join(items, ","))
	}))
	defer server.Close()
	client := New(0, "id", "secret", "labic", server.URL, server.URL, nil, server.Client())
	installations, err := client.Installations(context.Background(), "token")
	if err != nil || len(installations) != 101 || installations[100].ID != 101 {
		t.Fatalf("installations = %d %v", len(installations), err)
	}
}
