package publish

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPublisherTransport(t *testing.T) {
	ctx := context.Background()
	w := Worker{URL: "http://cloud.example", Token: strings.Repeat("x", 64), Target: "ios", App: "dev.example.notes", Tool: "fastlane"}
	if w.Serve(ctx, true) == nil {
		t.Fatal("accepted cleartext control plane")
	}
	if _, err := download(w.URL).Open(ctx, ""); err == nil {
		t.Fatal("accepted cleartext package URL")
	}
	host := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/publish/claim" || r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer "+w.Token {
			t.Errorf("unexpected request to %s", r.URL.Path)
			res.WriteHeader(403)
			return
		}
		var in Request
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			t.Error("invalid request")
		}
		switch in.App {
		case "redirect":
			http.Redirect(res, r, "/other", 307)
		case "foreign":
			_ = json.NewEncoder(res).Encode(Job{ID: 5, Target: "ios", App: "dev.example.other"})
		default:
			res.WriteHeader(204)
		}
	}))
	defer host.Close()
	w.URL = host.URL
	for _, app := range []string{"redirect", "foreign"} {
		if _, err := w.post(ctx, "claim", Request{App: app}); err == nil {
			t.Fatalf("accepted %s assignment", app)
		}
	}
	if err := w.run(ctx); err != nil {
		t.Fatal(err)
	}
}
