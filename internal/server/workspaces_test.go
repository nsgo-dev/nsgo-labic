package server

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// asUser signs another person in to the same server with their own browser.
func (b *buildHarness) asUser(t *testing.T, login string, githubID int64) *harness {
	t.Helper()
	token := login + "-token"
	b.github.codes[login+"-code"] = token
	b.github.users[token] = githubclient.User{ID: githubID, Login: login}
	b.github.repos[token] = map[int64][]githubclient.Repo{}
	other := *b.harness
	jar, _ := cookiejar.New(nil)
	other.client = &http.Client{Jar: jar, CheckRedirect: b.client.CheckRedirect}
	other.login(t, login+"-code")
	other.get(t, "/builds")
	return &other
}

func (h *harness) send(t *testing.T, path string, form url.Values) int {
	t.Helper()
	if form == nil {
		form = url.Values{}
	}
	form.Set("csrf", h.cookie(t, csrfCookie))
	return h.postForm(t, path, form).StatusCode
}

func TestTeamWorkspace(t *testing.T) {
	h := newBuildHarness(t, "", "")
	ctx := context.Background()
	bob := h.asUser(t, "bob", 2)
	mallory := h.asUser(t, "mallory", 3)

	if got := h.send(t, "/workspaces", url.Values{"name": {"Acme"}}); got != http.StatusSeeOther {
		t.Fatalf("create = %d", got)
	}
	alice, _ := h.store.UserByLogin(ctx, "alice")
	list, _ := h.store.WorkspacesByUser(ctx, alice.ID)
	team := list[len(list)-1]
	id := strconv.FormatInt(team.ID, 10)
	in := func(values url.Values) url.Values {
		if values == nil {
			values = url.Values{}
		}
		values.Set("workspace", id)
		return values
	}
	build := func() url.Values {
		return in(url.Values{"repository": {"101"}, "ref": {"main"}, "target": {"linux_x64"}})
	}

	// Without a plan a team neither builds nor grows.
	if got := h.send(t, "/builds", build()); got != http.StatusPaymentRequired {
		t.Fatalf("build without a plan = %d", got)
	}
	if got := h.send(t, "/workspace/invitations", in(url.Values{"login": {"bob"}, "role": {"developer"}})); got != http.StatusPaymentRequired {
		t.Fatalf("invite without a plan = %d", got)
	}
	if err := h.store.SetWorkspacePlan(ctx, team.ID, "starter"); err != nil {
		t.Fatal(err)
	}
	for login, want := range map[string]int{"nobody-here": http.StatusBadRequest, "bad name": http.StatusBadRequest, "alice": http.StatusConflict, "bob": http.StatusSeeOther} {
		if got := h.send(t, "/workspace/invitations", in(url.Values{"login": {login}, "role": {"viewer"}})); got != want {
			t.Errorf("invite %s = %d, want %d", login, got, want)
		}
	}
	open, _ := h.store.InvitationsFor(ctx, 2, time.Now())
	if len(open) != 1 {
		t.Fatalf("invitations = %+v", open)
	}
	accept := "/invitations/" + strconv.FormatInt(open[0].ID, 10) + "/accept"
	if got := mallory.send(t, accept, nil); got != http.StatusNotFound {
		t.Fatalf("mallory accepted bob's invitation: %d", got)
	}
	if _, page := bob.get(t, "/workspace"); !strings.Contains(page, "invites you to join <b>Acme</b>") {
		t.Fatal("the invitation is not shown")
	}
	if got := bob.send(t, accept, nil); got != http.StatusSeeOther {
		t.Fatalf("accept = %d", got)
	}

	// A build started by alice is visible to bob and to no one else.
	if got := h.send(t, "/builds", build()); got != http.StatusSeeOther {
		t.Fatalf("build = %d", got)
	}
	builds, _ := h.store.BuildsByWorkspace(ctx, team.ID, store.BuildFilter{Limit: 1})
	page := "/builds/" + strconv.FormatInt(builds[0].ID, 10)
	if resp, body := bob.get(t, page); resp.StatusCode != http.StatusOK || strings.Contains(body, "Cancel build") {
		t.Fatalf("a viewer's page = %d", resp.StatusCode)
	}
	for _, path := range []string{page, page + "/logs", page + "/packages/1"} {
		if resp, _ := mallory.get(t, path); resp.StatusCode != http.StatusNotFound {
			t.Errorf("mallory read %s: %d", path, resp.StatusCode)
		}
	}
	if personal, _ := h.store.BuildsByWorkspace(ctx, h.workspaceID, store.BuildFilter{Limit: 5}); len(personal) != 0 {
		t.Fatalf("the build is in the personal workspace: %+v", personal)
	}

	secret := func() url.Values {
		return in(url.Values{"repository": {"101"}, "kind": {"env"}, "name": {"NSGO_KEY_PASSWORD"}, "value": {"value-1"}, "systems": {"linux"}})
	}
	member, _ := h.store.UserByLogin(ctx, "bob")
	bobPath := "/workspace/members/" + strconv.FormatInt(member.ID, 10)
	alicePath := "/workspace/members/" + strconv.FormatInt(alice.ID, 10)
	type call struct {
		path string
		form func() url.Values
	}
	calls := map[string]call{
		"build":   {"/builds", build},
		"cancel":  {page + "/cancel", func() url.Values { return in(nil) }},
		"secret":  {"/builds/secrets", secret},
		"invite":  {"/workspace/invitations", func() url.Values { return in(url.Values{"login": {"mallory"}, "role": {"viewer"}}) }},
		"rename":  {"/workspace/name", func() url.Values { return in(url.Values{"name": {"Taken"}}) }},
		"demote":  {alicePath + "/role", func() url.Values { return in(url.Values{"role": {"viewer"}}) }},
		"kick":    {alicePath + "/remove", func() url.Values { return in(nil) }},
		"promote": {bobPath + "/role", func() url.Values { return in(url.Values{"role": {"owner"}}) }},
	}
	// bob cannot see acme/one on GitHub, so even an allowed build is refused
	// with "not found".
	for role, want := range map[store.Role]map[string]int{
		store.RoleViewer:    {"build": 403, "cancel": 403, "secret": 403, "invite": 403, "rename": 403, "demote": 403, "kick": 403, "promote": 403},
		store.RoleDeveloper: {"build": 404, "secret": 403, "invite": 403, "rename": 403, "demote": 403, "kick": 403, "promote": 403},
		store.RoleAdmin:     {"build": 404, "secret": 404, "invite": 303, "rename": 403, "demote": 403, "kick": 403, "promote": 403},
	} {
		if err := h.store.SetMemberRole(ctx, team.ID, member.ID, role); err != nil {
			t.Fatal(err)
		}
		for name, status := range want {
			if got := bob.send(t, calls[name].path, calls[name].form()); got != status {
				t.Errorf("%s %s = %d, want %d", role, name, got, status)
			}
			if got := mallory.send(t, calls[name].path, calls[name].form()); got != http.StatusNotFound {
				t.Errorf("mallory %s = %d", name, got)
			}
		}
	}
	// The loop above ends with any of the roles.
	if err := h.store.SetMemberRole(ctx, team.ID, member.ID, store.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	// With access on GitHub, bob builds the shared repository without owning
	// the installation.
	h.github.repos["bob-token"][10] = []githubclient.Repo{{ID: 101, FullName: "acme/one", Private: true}}
	if got := bob.send(t, "/builds", build()); got != http.StatusSeeOther {
		t.Fatalf("bob's build = %d", got)
	}

	resp, csv := bob.get(t, "/workspace/audit.csv")
	if resp.StatusCode != http.StatusOK || !strings.Contains(csv, "member_invited") || !strings.Contains(csv, ",alice,") {
		t.Fatalf("audit = %d\n%s", resp.StatusCode, csv)
	}
	if _, log := bob.get(t, "/workspace"); !strings.Contains(log, `<td class="prime">Member invited</td>`) {
		t.Error("the page has no words for an action")
	}
	if got := h.send(t, alicePath+"/remove", in(nil)); got != http.StatusConflict {
		t.Fatalf("the last owner left: %d", got)
	}
	if got := bob.send(t, bobPath+"/remove", in(nil)); got != http.StatusSeeOther {
		t.Fatalf("leave = %d", got)
	}
	if resp, _ := bob.get(t, page); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("a former member read a build: %d", resp.StatusCode)
	}
	if resp, body := bob.get(t, "/builds"); resp.StatusCode != http.StatusOK || strings.Contains(body, "Acme") {
		t.Fatalf("a former member still has the workspace selected: %d", resp.StatusCode)
	}
}

func TestPersonalWorkspaceTakesNoMembers(t *testing.T) {
	h := newBuildHarness(t, "", "team")
	h.asUser(t, "bob", 2)
	h.get(t, "/workspace")
	if got := h.send(t, "/workspace/invitations", url.Values{"login": {"bob"}, "role": {"viewer"}}); got != http.StatusConflict {
		t.Fatalf("invite = %d", got)
	}
}

func TestPlanOfWorkspace(t *testing.T) {
	for _, tc := range []struct {
		personal int64
		plan     string
		want     string
		paid     bool
	}{
		{1, "", "free", false}, {1, "free", "free", false}, {1, "gold", "free", false}, {1, "team", "team", true},
		{0, "", "none", false}, {0, "free", "none", false}, {0, "gold", "none", false}, {0, "starter", "starter", true},
	} {
		got := plans.ForWorkspace(store.Workspace{PersonalUserID: tc.personal, Plan: tc.plan})
		if got.ID != tc.want || got.Paid() != tc.paid {
			t.Errorf("%+v = %s, paid %v", tc, got.ID, got.Paid())
		}
	}
}

func TestCSVCellIsNotAFormula(t *testing.T) {
	for in, want := range map[string]string{"": "", "alice": "alice", "=cmd()": "'=cmd()", "+1": "'+1", "-1": "'-1", "@x": "'@x"} {
		if got := csvCell(in); got != want {
			t.Errorf("csvCell(%q) = %q", in, got)
		}
	}
}
