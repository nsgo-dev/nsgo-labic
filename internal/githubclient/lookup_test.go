package githubclient

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// An operator command has no token of a person, and GitHub refuses an empty one.
func TestLookupUserWithoutToken(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /users/bob", func(w http.ResponseWriter, r *http.Request) {
		if _, sent := r.Header["Authorization"]; sent {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`{"id":2,"login":"bob"}`))
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	client := New(0, "", "", "", server.URL, server.URL+"/login/oauth", nil, server.Client())
	if user, err := client.LookupUser(t.Context(), "", "bob"); err != nil || user.ID != 2 {
		t.Fatalf("bob = %+v, %v", user, err)
	}
	if _, err := client.LookupUser(t.Context(), "", "nobody"); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("nobody = %v", err)
	}
}
