package server

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// captureOperatorPages writes the pages of the runner service beside the overview, its refused forms, and what someone sees who has nothing yet.
func (c *capturer) captureOperatorPages(maren *capturer, user store.User, onDemand, pending store.Job, account int64) {
	for _, page := range [][2]string{
		{"agents", "/agents"}, {"groups", "/groups"}, {"queue", "/queue"}, {"jobs", "/jobs"}, {"jobs-older", "/jobs?page=2"}, {"events", "/events"},
		{"job-on-demand", "/jobs/" + apiID(onDemand.ID)}, {"job-pending", "/jobs/" + apiID(pending.ID)}, {"runners-none", "/runners?q=pine"},
	} {
		maren.page(page[0], page[1])
	}
	refused := func(name, path string, form url.Values) {
		resp, body := maren.post(path, form)
		maren.write(name, http.StatusBadRequest, resp, body)
	}
	refused("groups-refused", "/agent-groups/targets", url.Values{"repository": {"fernwick/atlas"}, "labels": {""}, "group_id": {"1"}})
	refused("cloud-refused", "/cloud/gcp", url.Values{"name": {"asia-ci"}, "project": {"fernwick-ci"}, "zone": {"asia-east1-b"}, "machine_type": {"n2-standard-8"}, "image": {"labic-runner"}, "credentials": {`{"type":"service_account"}`}})
	refused("cloud-host-refused", "/cloud/gcp/"+apiID(account)+"/hosts", url.Values{"labels": {"linux-x64"}, "max_jobs": {"0"}})

	c.user(701, "ida-bell", "Ida Bell", map[string][]githubclient.Repo{})
	ida, _ := c.signIn("ida-bell")
	for _, page := range [][2]string{{"dashboard-empty", "/dashboard"}, {"agents-empty", "/agents"}, {"groups-empty", "/groups"}, {"queue-empty", "/queue"}, {"jobs-empty", "/jobs"}, {"runners-empty", "/runners"}, {"events-empty", "/events"}, {"cloud-empty", "/cloud"}} {
		ida.page(page[0], page[1])
	}
}

// capturePreview writes the public pages of a service that sells nothing yet, with and without the waiting list for Apple targets.
func capturePreview(t *testing.T, dir string) {
	for prefix, apple := range map[string]string{"preview-": config.AppleOff, "waitlist-": config.AppleWaitlist} {
		c := newCapturer(t, dir, prefix, func(cfg *config.Config) { cfg.Builds.Site, cfg.Builds.Apple = config.SitePreview, apple })
		c.page("home", "/")
		c.page("pricing", "/pricing")
	}
}
