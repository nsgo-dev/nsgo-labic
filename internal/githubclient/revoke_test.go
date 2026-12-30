package githubclient

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRevokeAuthorization(t *testing.T) {
	status := http.StatusNoContent
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, secret, _ := r.BasicAuth()
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodDelete || r.URL.Path != "/applications/client/grant" || id != "client" || secret != "secret" || string(body) != `{"access_token":"token"}` {
			t.Errorf("%s %s as %s with %s", r.Method, r.URL.Path, id, body)
		}
		w.WriteHeader(status)
	}))
	defer server.Close()
	client := New(1, "client", "secret", "app", server.URL, server.URL, nil, nil)
	for code, fails := range map[int]bool{
		http.StatusNoContent: false, http.StatusNotFound: false, http.StatusUnprocessableEntity: false,
		http.StatusUnauthorized: true, http.StatusForbidden: true, http.StatusInternalServerError: true,
	} {
		status = code
		if err := client.RevokeAuthorization(context.Background(), "token"); (err != nil) != fails {
			t.Errorf("status %d = %v", code, err)
		}
	}
}
