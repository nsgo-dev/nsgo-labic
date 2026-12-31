package server

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func TestRepositoryRows(t *testing.T) {
	rows := repositoryRows(
		[]store.Repository{{GitHubID: 1, FullName: "zeta/app", Active: true}, {GitHubID: 2, FullName: "acme/One", Private: true}},
		[]store.WorkspaceRepository{{GitHubID: 2, FullName: "acme/One", Private: true, CommitStatuses: true}, {GitHubID: 3, FullName: "acme/lib"}},
	)
	want := []repositoryRow{
		{ID: "3", FullName: "acme/lib", Joined: true},
		{ID: "2", FullName: "acme/One", Private: true, Connected: true, Joined: true, CommitStatuses: true},
		{ID: "1", FullName: "zeta/app", Connected: true, Active: true},
	}
	if !slices.Equal(rows, want) {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestPlanGauges(t *testing.T) {
	resets := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	team, _ := plans.Lookup("team")
	gauges := planGauges(team, store.BuildUsage{Credits: 3000, Reserved: 2000, Builds: 10}, store.PackageUsage{Stored: team.StorageBytes}, resets)
	if len(gauges) != 4 {
		t.Fatalf("gauges = %+v", gauges)
	}
	// Open builds may hold more than the plan has left, because prepaid credits pay for the rest. The meter ends at its end.
	if credits := gauges[0]; credits.Value != "3,000" || credits.Limit != "4,000" || credits.Used != "75.0%" || credits.HeldStart != "75.0%" || credits.Held != "25.0%" || credits.Reserved != 2000 || credits.Full || credits.Hint != "Starts again on 1 January, UTC" {
		t.Errorf("credits = %+v", credits)
	}
	if stored := gauges[2]; !stored.Full || !strings.Contains(stored.Hint, "refused until older ones expire") {
		t.Errorf("stored = %+v", stored)
	}
	enterprise, _ := plans.Lookup("enterprise")
	if credits := planGauges(enterprise, store.BuildUsage{Credits: 9}, store.PackageUsage{}, resets)[0]; credits.Limit != "" || credits.Full {
		t.Errorf("credits by contract = %+v", credits)
	}
	if got := planGauges(plans.None, store.BuildUsage{}, store.PackageUsage{}, resets); len(got) != 2 || got[0].Label != "Packages stored" {
		t.Errorf("without a plan = %+v", got)
	}
}

func TestPlanColumns(t *testing.T) {
	s := &Server{cfg: config.Config{}}
	s.cfg.Builds.StripePrices = map[string]string{"starter": "price_1", "team": "price_2"}
	free, _ := plans.Lookup("free")
	starter, _ := plans.Lookup("starter")
	names := func(workspace store.Workspace, role store.Role, current plans.Plan) string {
		out := []string{}
		for _, column := range s.planColumns(store.Membership{Workspace: workspace, Role: role}, current) {
			name := column.Name
			if column.Current {
				name += " now"
			}
			if column.Buyable {
				name += " buy"
			}
			if column.First {
				name += " first"
			}
			if len(column.Rows) != len(planRows(free, "", 1)) {
				t.Errorf("%s has %d rows", column.Name, len(column.Rows))
			}
			out = append(out, name)
		}
		return strings.Join(out, ", ")
	}
	mine, team := store.Workspace{PersonalUserID: 1}, store.Workspace{}
	for _, tc := range []struct{ what, got, want string }{
		{"a personal workspace", names(mine, store.RoleOwner, free), "Free now, Starter buy first, Team buy, Enterprise"},
		{"a team without a plan", names(team, store.RoleOwner, plans.None), "Starter buy first, Team buy, Enterprise"},
		{"a paid team", names(team, store.RoleOwner, starter), "Starter now, Team, Enterprise"},
		{"an admin", names(team, store.RoleAdmin, plans.None), "Starter, Team, Enterprise"},
	} {
		if tc.got != tc.want {
			t.Errorf("%s sees %q, not %q", tc.what, tc.got, tc.want)
		}
	}
}

// A refused form answers with its own page and says why there, also when the page has moved away from the path of the form.
func TestRefusalsOfAccountPages(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	h.app.UseMail(&fakeMailer{})
	h.start(t)
	for _, tc := range []struct {
		name, path string
		form       url.Values
		status     int
		page       string
	}{
		{"address", "/workspace/email", url.Values{"address": {"nobody"}}, http.StatusBadRequest, "<h1>Account</h1>"},
		{"code", "/workspace/email/confirm", url.Values{"code": {"WRONG123"}}, http.StatusBadRequest, "<h1>Account</h1>"},
		{"host", "/workspace/hosts", url.Values{"name": {"-mac"}, "os": {"linux"}}, http.StatusPaymentRequired, "<h2>Build hosts</h2>"},
		{"account", "/account/delete", url.Values{"login": {"bob"}}, http.StatusBadRequest, "<h1>Account</h1>"},
		{"removal", "/workspace/repositories/999/delete", nil, http.StatusNotFound, "<h1>Repositories</h1>"},
		{"results", "/workspace/repositories/999/commit-statuses", url.Values{"allowed": {"true"}}, http.StatusNotFound, "<h1>Repositories</h1>"},
	} {
		resp, page := h.postFormBody(t, tc.path, h.form(t, tc.form))
		if resp.StatusCode != tc.status || !strings.Contains(page, tc.page) || strings.Count(page, `role="alert"`) != 1 {
			t.Errorf("%s = %d with %d messages, on the right page: %t", tc.name, resp.StatusCode, strings.Count(page, `role="alert"`), strings.Contains(page, tc.page))
		}
	}
	if resp := h.postForm(t, "/workspace/repositories/101/delete", h.form(t, nil)); resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/repositories" {
		t.Errorf("removal = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}
