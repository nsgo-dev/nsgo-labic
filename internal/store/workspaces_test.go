package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

func TestMemoryWorkspaces(t *testing.T)   { testWorkspaces(t, NewMemory()) }
func TestPostgresWorkspaces(t *testing.T) { testWorkspaces(t, testStore(t)) }

func testWorkspaces(t *testing.T, st Store) {
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	alice, err := st.UpsertUser(ctx, 911, "ws-alice", "", "")
	must(err)
	bob, err := st.UpsertUser(ctx, 912, "ws-bob", "", "")
	must(err)

	personal, err := st.PersonalWorkspace(ctx, alice.ID)
	must(err)
	if again, err := st.PersonalWorkspace(ctx, alice.ID); err != nil || again.ID != personal.ID || !again.Personal() || again.Name != "ws-alice" {
		t.Fatalf("personal = %+v, %v", again, err)
	}
	team, err := st.CreateWorkspace(ctx, alice.ID, "Acme", now)
	must(err)
	if team.Personal() || team.Plan != "" {
		t.Fatalf("team = %+v", team)
	}
	must(st.SetWorkspacePlan(ctx, team.ID, "team"))
	must(st.SetStripeCustomer(ctx, team.ID, "cus_1", false))
	must(st.RenameWorkspace(ctx, team.ID, "Acme Inc"))
	found, err := st.WorkspaceByStripeCustomer(ctx, "cus_1")
	if err != nil || found.ID != team.ID || found.Plan != "team" || found.Name != "Acme Inc" {
		t.Fatalf("by customer = %+v, %v", found, err)
	}
	if _, err := st.WorkspaceByStripeCustomer(ctx, "cus_2"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown customer = %v", err)
	}
	if err := st.SetWorkspacePlan(ctx, 999999, "team"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("plan of a missing workspace = %v", err)
	}
	list, err := st.WorkspacesByUser(ctx, alice.ID)
	must(err)
	if len(list) != 2 || list[0].ID != personal.ID || list[1].ID != team.ID || list[1].Role != RoleOwner {
		t.Fatalf("workspaces = %+v", list)
	}
	if _, err := st.WorkspaceMember(ctx, team.ID, bob.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob is a member: %v", err)
	}

	invite := Invitation{WorkspaceID: team.ID, GitHubID: 912, Login: "ws-bob", Role: RoleViewer, InvitedBy: "ws-alice", ExpiresAt: now.Add(time.Hour)}
	sent, err := st.Invite(ctx, invite)
	must(err)
	invite.Role = RoleDeveloper
	if again, err := st.Invite(ctx, invite); err != nil || again.ID == 0 || again.ID != sent.ID || again.Role != RoleDeveloper {
		t.Fatalf("second invitation = %+v after %+v, %v", again, sent, err)
	}
	open, err := st.InvitationsFor(ctx, 912, now)
	must(err)
	if len(open) != 1 || open[0].Role != RoleDeveloper || open[0].Workspace != "Acme Inc" {
		t.Fatalf("invitations = %+v", open)
	}
	if expired, _ := st.InvitationsFor(ctx, 912, now.Add(time.Hour)); len(expired) != 0 {
		t.Fatalf("expired = %+v", expired)
	}
	id := open[0].ID
	if _, err := st.AcceptInvitation(ctx, id, alice, -1, now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another account used the invitation: %v", err)
	}
	if _, err := st.AcceptInvitation(ctx, id, bob, -1, now.Add(time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an expired invitation worked: %v", err)
	}
	var quota *QuotaError
	if _, err := st.AcceptInvitation(ctx, id, bob, 1, now); !errors.As(err, &quota) {
		t.Fatalf("member limit ignored: %v", err)
	}
	joined, err := st.AcceptInvitation(ctx, id, bob, 2, now)
	must(err)
	if joined.ID != team.ID || joined.Role != RoleDeveloper {
		t.Fatalf("joined = %+v", joined)
	}
	if _, err := st.AcceptInvitation(ctx, id, bob, 2, now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the invitation worked twice: %v", err)
	}

	if err := st.RemoveMember(ctx, team.ID, alice.ID); !errors.Is(err, ErrLastOwner) {
		t.Fatalf("removed the last owner: %v", err)
	}
	if err := st.SetMemberRole(ctx, team.ID, alice.ID, RoleViewer); !errors.Is(err, ErrLastOwner) {
		t.Fatalf("demoted the last owner: %v", err)
	}
	must(st.SetMemberRole(ctx, team.ID, alice.ID, RoleOwner))
	must(st.SetMemberRole(ctx, team.ID, bob.ID, RoleOwner))
	must(st.RemoveMember(ctx, team.ID, alice.ID))
	members, err := st.WorkspaceMembers(ctx, team.ID)
	must(err)
	if len(members) != 1 || members[0] != (Member{UserID: bob.ID, Login: "ws-bob", Role: RoleOwner}) {
		t.Fatalf("members = %+v", members)
	}
	if err := st.RemoveMember(ctx, team.ID, alice.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("removed twice: %v", err)
	}

	_, err = st.Invite(ctx, invite)
	must(err)
	open, _ = st.WorkspaceInvitations(ctx, team.ID, now)
	if err := st.DeleteInvitation(ctx, personal.ID, open[0].ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another workspace deleted the invitation: %v", err)
	}
	if err := st.DeclineInvitation(ctx, open[0].ID, 911); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another account declined the invitation: %v", err)
	}
	must(st.DeleteInvitation(ctx, team.ID, open[0].ID))

	repo := WorkspaceRepository{WorkspaceID: team.ID, GitHubID: 7, InstallationGitHubID: 10, FullName: "acme/app", Private: true, DefaultBranch: "trunk"}
	must(st.SaveWorkspaceRepository(ctx, repo))
	if rules, err := st.SigningRules(ctx, team.ID); err != nil || len(rules) != 0 {
		t.Fatalf("rules of a new repository = %+v, %v", rules, err)
	}
	must(st.SetSigningRules(ctx, team.ID, 7, []SigningRule{{RefKind: RefBranch, Pattern: "old"}}))
	rules := []SigningRule{{RepositoryGitHubID: 7, RefKind: RefBranch, Pattern: "main"}, {RepositoryGitHubID: 7, RefKind: RefTag, Pattern: "main"}}
	must(st.SetSigningRules(ctx, team.ID, 7, rules))
	if err := st.SetSigningRules(ctx, personal.ID, 7, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("changed another workspace's rules: %v", err)
	}
	if foreign, _ := st.SigningRules(ctx, personal.ID); len(foreign) != 0 {
		t.Fatalf("foreign rules = %+v", foreign)
	}
	// Saving the repository again must keep who may sign.
	repo.FullName, repo.DefaultBranch = "acme/renamed", ""
	must(st.SaveWorkspaceRepository(ctx, repo))
	if kept, err := st.SigningRules(ctx, team.ID); err != nil || !slices.Equal(kept, rules) {
		t.Fatalf("rules = %+v, %v", kept, err)
	}
	if saved, err := st.WorkspaceRepositories(ctx, team.ID); err != nil || len(saved) != 1 || saved[0].DefaultBranch != "trunk" {
		t.Fatalf("saved repositories = %+v, %v", saved, err)
	}
	must(st.SetBuildSecret(ctx, BuildSecret{WorkspaceID: team.ID, RepositoryGitHubID: 7, Kind: "env", Name: "NSGO_X", Ciphertext: []byte("x"), UpdatedAt: now}))
	trigger := BuildTrigger{WorkspaceID: team.ID, RepositoryGitHubID: 7, UserID: bob.ID, CreatedBy: "ws-bob", RefKind: RefTag, Pattern: "v*", AppDir: ".", Target: "ios", Channel: "store", Pool: PoolPlatform, CreatedAt: now}
	first, err := st.CreateBuildTrigger(ctx, trigger)
	must(err)
	if _, err := st.CreateBuildTrigger(ctx, trigger); !errors.Is(err, ErrConflict) {
		t.Fatalf("the same trigger twice: %v", err)
	}
	trigger.Target = "web"
	second, err := st.CreateBuildTrigger(ctx, trigger)
	must(err)
	if _, err := st.DeleteBuildTrigger(ctx, personal.ID, first.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted another workspace's trigger: %v", err)
	}
	if deleted, err := st.DeleteBuildTrigger(ctx, team.ID, first.ID); err != nil || deleted.Target != "ios" {
		t.Fatalf("deleted = %+v, %v", deleted, err)
	}
	if list, err := st.RepositoryTriggers(ctx, 7); err != nil || len(list) != 1 || list[0].ID != second.ID || list[0].Pattern != "v*" {
		t.Fatalf("triggers = %+v, %v", list, err)
	}
	repos, err := st.WorkspaceRepositories(ctx, team.ID)
	must(err)
	repo.DefaultBranch = "trunk"
	if len(repos) != 1 || repos[0] != repo {
		t.Fatalf("repositories = %+v", repos)
	}
	if err := st.DeleteWorkspaceRepository(ctx, personal.ID, 7); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted another workspace's repository: %v", err)
	}
	must(st.DeleteWorkspaceRepository(ctx, team.ID, 7))
	if secrets, _ := st.BuildSecrets(ctx, team.ID, 7); len(secrets) != 0 {
		t.Fatalf("secrets outlived the repository: %+v", secrets)
	}
	if rules, _ := st.SigningRules(ctx, team.ID); len(rules) != 0 {
		t.Fatalf("rules outlived the repository: %+v", rules)
	}
	if triggers, _ := st.BuildTriggers(ctx, team.ID); len(triggers) != 0 {
		t.Fatalf("triggers outlived the repository: %+v", triggers)
	}

	for _, action := range []string{"one", "two", "three"} {
		must(st.AddWorkspaceEvent(ctx, WorkspaceEvent{WorkspaceID: team.ID, Actor: "ws-bob", Action: action, CreatedAt: now}))
	}
	events, err := st.WorkspaceEvents(ctx, team.ID, 0, 2)
	must(err)
	if len(events) != 2 || events[0].Action != "three" || events[1].Action != "two" {
		t.Fatalf("events = %+v", events)
	}
	if older, _ := st.WorkspaceEvents(ctx, team.ID, events[1].ID, 2); len(older) != 1 || older[0].Action != "one" {
		t.Fatalf("older = %+v", older)
	}
	if foreign, _ := st.WorkspaceEvents(ctx, personal.ID, 0, 2); len(foreign) != 0 {
		t.Fatalf("foreign events = %+v", foreign)
	}
}

// Test purchases must not turn into paid plans when live mode starts.
func TestPostgresStripeModes(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	user, err := st.UpsertUser(ctx, 904, "mode-dave", "", "")
	must(err)
	workspace := func(customer, plan string, fromStripe bool) int64 {
		t.Helper()
		w, err := st.CreateWorkspace(ctx, user.ID, customer, time.Now())
		must(err)
		must(st.SetStripeCustomer(ctx, w.ID, customer, false))
		if fromStripe {
			must(st.SetSubscriptionPlan(ctx, w.ID, plan, true, nil))
		} else {
			must(st.SetWorkspacePlan(ctx, w.ID, plan))
		}
		for key, credits := range map[string]int64{"checkout:": 1000, "build:": -300, "operator:": 50} {
			_, err := st.SetBuildCredits(ctx, CreditEntry{WorkspaceID: w.ID, Key: key + customer, Credits: credits, CreatedAt: time.Now()})
			must(err)
		}
		return w.ID
	}
	bought, given := workspace("cus_a", "team", true), workspace("cus_b", "enterprise", false)
	if n, err := st.UseStripeMode(ctx, false); err != nil || n != 0 {
		t.Fatalf("test mode = %d, %v", n, err)
	}
	if n, err := st.UseStripeMode(ctx, true); err != nil || n != 2 {
		t.Fatalf("going live = %d, %v", n, err)
	}
	for id, plan := range map[int64]string{bought: "", given: "enterprise"} {
		w, err := st.WorkspaceByID(ctx, id)
		must(err)
		usage, err := st.BuildUsage(ctx, id, MonthStart(time.Now()))
		must(err)
		if w.Plan != plan || w.StripeCustomer != "" || w.PlanPastDue || usage.Balance != 50 {
			t.Fatalf("workspace = %+v, balance %d", w, usage.Balance)
		}
	}
	must(st.SetStripeCustomer(ctx, bought, "cus_live", true))
	must(st.SetSubscriptionPlan(ctx, bought, "team", false, nil))
	if n, err := st.UseStripeMode(ctx, true); err != nil || n != 0 {
		t.Fatalf("second start = %d, %v", n, err)
	}
	if w, _ := st.WorkspaceByID(ctx, bought); w.Plan != "team" || w.StripeCustomer != "cus_live" {
		t.Fatalf("a live customer changed: %+v", w)
	}
	if _, err := st.UseStripeMode(ctx, false); !errors.Is(err, ErrLiveCustomers) {
		t.Fatalf("back to test mode = %v", err)
	}
}

func TestRoleOrder(t *testing.T) {
	for i, role := range Roles {
		for j, min := range Roles {
			if got := role.AtLeast(min); got != (i <= j) {
				t.Errorf("%s at least %s = %v", role, min, got)
			}
		}
	}
	if Role("").AtLeast(RoleViewer) || Role("root").AtLeast(RoleViewer) || Role("root").AtLeast("root") {
		t.Error("an unknown role allows something")
	}
}

func TestPostgresSigningPolicyMigration(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	user, err := st.UpsertUser(ctx, 905, "policy-erin", "", "")
	must(err)
	workspace, err := st.PersonalWorkspace(ctx, user.ID)
	must(err)
	for id := range int64(2) {
		must(st.SaveWorkspaceRepository(ctx, WorkspaceRepository{WorkspaceID: workspace.ID, GitHubID: 7 + id, InstallationGitHubID: 10, FullName: "acme/app"}))
	}
	must(st.SetBuildSecret(ctx, BuildSecret{WorkspaceID: workspace.ID, RepositoryGitHubID: 7, Kind: "env", Name: "NSGO_X", Ciphertext: []byte("sealed before"), UpdatedAt: time.Now()}))
	if _, err := st.pool.Exec(ctx, `
		drop table build_signing_rules;
		alter table workspace_repositories drop column default_branch;
		alter table builds drop column ref_kind;
		alter table build_secrets drop column key_id, drop column wrapped_key;
		update workspace_repositories set signing_refs = 'main v*' where repository_github_id = 7;
		delete from schema_migrations where version = '032_signing_policy.sql'`); err != nil {
		t.Fatal(err)
	}
	must(st.Migrate(ctx))
	want := []SigningRule{{7, RefBranch, "main"}, {7, RefBranch, "v*"}, {7, RefTag, "main"}, {7, RefTag, "v*"}}
	if rules, err := st.SigningRules(ctx, workspace.ID); err != nil || !slices.Equal(rules, want) {
		t.Fatalf("rules after the migration = %+v, %v", rules, err)
	}
	if secrets, err := st.BuildSecrets(ctx, workspace.ID, 7); err != nil || len(secrets) != 1 || string(secrets[0].Ciphertext) != "sealed before" || secrets[0].KeyID != "" {
		t.Fatalf("secrets after the migration = %+v, %v", secrets, err)
	}
}
