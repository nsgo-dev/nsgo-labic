package store

import (
	"context"
	"errors"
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
	must(st.SetStripeCustomer(ctx, team.ID, "cus_1"))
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
	must(st.Invite(ctx, invite))
	invite.Role = RoleDeveloper
	must(st.Invite(ctx, invite))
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

	must(st.Invite(ctx, invite))
	open, _ = st.WorkspaceInvitations(ctx, team.ID, now)
	if err := st.DeleteInvitation(ctx, personal.ID, open[0].ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another workspace deleted the invitation: %v", err)
	}
	if err := st.DeclineInvitation(ctx, open[0].ID, 911); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another account declined the invitation: %v", err)
	}
	must(st.DeleteInvitation(ctx, team.ID, open[0].ID))

	repo := WorkspaceRepository{WorkspaceID: team.ID, GitHubID: 7, InstallationGitHubID: 10, FullName: "acme/app", Private: true}
	must(st.SaveWorkspaceRepository(ctx, repo))
	must(st.SetSigningRefs(ctx, team.ID, 7, "main v*"))
	if err := st.SetSigningRefs(ctx, personal.ID, 7, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("changed another workspace's refs: %v", err)
	}
	// Saving the repository again must keep who may sign.
	repo.FullName = "acme/renamed"
	must(st.SaveWorkspaceRepository(ctx, repo))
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
	repo.SigningRefs = "main v*"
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
