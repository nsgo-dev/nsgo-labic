package server

import (
	"net/http"
	"net/url"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// captureAccounts writes the states of the workspace, billing, account and sign-in pages that the story of captureCustomer does not pass through. It comes last, because it changes the team.
func (c *capturer) captureAccounts(maren, noor *capturer, team, personal int64, repository int64) {
	c.t.Helper()
	ctx := c.t.Context()
	in := func(workspace int64, form url.Values) url.Values {
		form.Set("workspace", apiID(workspace))
		return form
	}
	refused := func(who *capturer, name, path string, status int, form url.Values) {
		c.t.Helper()
		resp, body := who.post(path, form)
		who.write(name, status, resp, body)
	}

	// Without the runner service or without builds, the sign-in page has no systems to show.
	c.app.cfg.Builds.Enabled = false
	c.page("login-runners", "/login")
	c.app.cfg.Builds.Enabled = true
	c.user(709, "stranger", "", nil)
	resp, _ := c.get(c.t, "/auth/start")
	resp, body := c.get(c.t, "/auth/callback?code=stranger-code&state="+url.QueryEscape(stateFromLocation(c.t, resp)))
	c.write("error-access", http.StatusForbidden, resp, body)

	maren.open(team)
	refused(maren, "workspace-refused", "/workspace/invitations", http.StatusBadRequest, in(team, url.Values{"login": {"not a name"}, "role": {"viewer"}}))
	refused(maren, "workspace-delete-refused", "/workspace/delete", http.StatusBadRequest, in(team, url.Values{"name": {"fernwick"}}))
	if resp, _ := maren.post("/repositories/"+apiID(repository)+"/active", url.Values{"active": {"false"}}); resp.StatusCode != http.StatusSeeOther {
		c.t.Fatalf("pause = %d", resp.StatusCode)
	}
	maren.page("repositories-paused", "/repositories?requested=1")
	refused(maren, "repositories-refused", "/workspace/repositories/999/delete", http.StatusNotFound, in(team, url.Values{}))
	maren.page("authorize-cli", cloudapi.NewAuthorization(cloudapi.ClientCLI, "studio.local", cloudapi.CLIScopes).URL("", "http://127.0.0.1:4711"))

	// A plan that ends, a payment that failed and a team that is stopped.
	c.ok(c.store.SetSubscriptionPlan(ctx, team, "team", false, new(captureNow.AddDate(0, 0, 19))))
	maren.page("billing-ends", "/billing")
	c.ok(c.store.SetSubscriptionPlan(ctx, team, "team", true, nil))
	maren.page("billing-past-due", "/billing")
	c.ok(c.store.SetSubscriptionPlan(ctx, team, "team", false, nil))
	c.ok(c.store.SuspendWorkspace(ctx, team, "A payment is disputed."))
	maren.page("billing-suspended", "/billing")
	c.ok(c.store.SuspendWorkspace(ctx, team, ""))

	// Noor is invited, looks around as a viewer, and helps as an admin.
	noor.page("account-new", "/account")
	refused(noor, "account-refused", "/account/delete", http.StatusBadRequest, url.Values{"login": {"noor"}})
	noor.page("devices-none", "/devices")
	if resp, _ := noor.post("/workspace/email", url.Values{"address": {"noor@example.com"}}); resp.StatusCode != http.StatusSeeOther {
		c.t.Fatalf("send a code = %d", resp.StatusCode)
	}
	refused(noor, "account-code", "/workspace/email/confirm", http.StatusBadRequest, url.Values{"code": {"WRONG123"}})
	user, err := c.store.UserByLogin(ctx, "noor-k")
	c.ok(err)
	invitation, err := c.store.Invite(ctx, store.Invitation{WorkspaceID: team, Workspace: "Fernwick", GitHubID: 701, Login: "noor-k", Role: store.RoleViewer, InvitedBy: "maren-h", ExpiresAt: time.Now().AddDate(0, 0, 7)})
	c.ok(err)
	noor.page("workspace-invited", "/workspace")
	_, err = c.store.AcceptInvitation(ctx, invitation.ID, user, 25, time.Now())
	c.ok(err)
	noor.open(team)
	noor.page("workspace-viewer", "/workspace")
	noor.page("repositories-viewer", "/repositories")
	if resp, _ := maren.post("/workspace/members/"+apiID(user.ID)+"/role", in(team, url.Values{"role": {"admin"}})); resp.StatusCode != http.StatusSeeOther {
		c.t.Fatalf("change the role = %d", resp.StatusCode)
	}
	noor.page("billing-admin", "/billing")

	// Build hosts belong to the largest plan.
	c.ok(c.store.SetWorkspacePlan(ctx, team, "enterprise"))
	host, err := c.store.CreateBuildHost(ctx, store.BuildHost{WorkspaceID: team, Name: "studio-mac", OS: store.OSMacOS}, hashToken("studio-mac"), time.Now())
	c.ok(err)
	_, err = c.store.TouchBuildHost(ctx, hashToken(host.Name), 2, "0.8.1", time.Now())
	c.ok(err)
	refused(maren, "workspace-host-added", "/workspace/hosts", http.StatusOK, in(team, url.Values{"name": {"rack-linux"}, "os": {"linux"}}))
	maren.page("billing-enterprise", "/billing")

	// A new team has no plan, and Stripe's test mode says so.
	if resp, _ := maren.post("/workspaces", url.Values{"name": {"Side project"}}); resp.StatusCode != http.StatusSeeOther {
		c.t.Fatalf("create a workspace = %d", resp.StatusCode)
	}
	maren.page("workspace-new-team", "/workspace")
	maren.page("billing-no-plan", "/billing")
	maren.page("builds-no-plan", "/builds")
	maren.page("builds-new-no-plan", "/builds/new")
	maren.page("triggers-no-plan", "/triggers")
	owner, err := c.store.UserByLogin(ctx, "maren-h")
	c.ok(err)
	memberships, err := c.store.WorkspacesByUser(ctx, owner.ID)
	c.ok(err)
	side := memberships[len(memberships)-1].ID
	invitation, err = c.store.Invite(ctx, store.Invitation{WorkspaceID: side, Workspace: "Side project", GitHubID: 701, Login: "noor-k", Role: store.RoleDeveloper, InvitedBy: "maren-h", ExpiresAt: time.Now().AddDate(0, 0, 7)})
	c.ok(err)
	_, err = c.store.AcceptInvitation(ctx, invitation.ID, user, 25, time.Now())
	c.ok(err)
	noor.open(side)
	noor.page("builds-no-plan-member", "/builds")
	noor.page("triggers-no-plan-member", "/triggers")

	// More repositories than a row of tabs holds.
	for i, name := range []string{"fernwick/atlas-server", "fernwick/tiles", "fernwick/website", "fernwick/design-tokens"} {
		c.ok(c.store.SaveWorkspaceRepository(ctx, store.WorkspaceRepository{WorkspaceID: team, GitHubID: int64(4110 + i), InstallationGitHubID: 7000, FullName: name, DefaultBranch: "main"}))
	}
	maren.open(team)
	if resp, _ := maren.post("/repositories/"+apiID(repository)+"/active", url.Values{"active": {"true"}}); resp.StatusCode != http.StatusSeeOther {
		c.t.Fatalf("activate = %d", resp.StatusCode)
	}
	maren.page("signing-many", "/signing?repository="+apiID(repository))
	c.app.cfg.Builds.StripeLive = false
	maren.open(personal)
	maren.page("billing-test", "/billing")
	c.app.cfg.Builds.StripeLive = true
	c.app.cfg.Builds.TermsVersion = "2027-01-01"
	maren.page("terms-again", "/terms")
	refused(maren, "terms-refused", "/terms", http.StatusForbidden, url.Values{"version": {"2026-11-01"}, "accept": {"yes"}})
}
