package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
)

func TestLegacyEndpointsAreGone(t *testing.T) {
	h := repoHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	for _, path := range []string{
		"/api/v1/enroll",
		"/api/v1/machines/heartbeat",
		"/api/v1/machines/jobs",
		"/api/v1/runners/1/heartbeat",
		"/machines",
		"/runners",
		"/runners/1/revoke",
		"/machines/1/revoke",
		"/machines/1/cleanup",
	} {
		req, err := http.NewRequest(http.MethodPost, h.server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound && resp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("%s = %d", path, resp.StatusCode)
		}
	}
}

func TestDashboardHasNoLegacyRunnerForms(t *testing.T) {
	h := repoHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	_, body := h.get(t, "/dashboard")
	for _, banned := range []string{`action="/machines"`, `action="/runners"`, "Authorize machine", "Create runner", "one-off token"} {
		if strings.Contains(body, banned) {
			t.Fatalf("dashboard still shows %q", banned)
		}
	}
}
