package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

func TestMemoryDeleteWorkspace(t *testing.T)   { testDeleteWorkspace(t, NewMemory()) }
func TestPostgresDeleteWorkspace(t *testing.T) { testDeleteWorkspace(t, testStore(t)) }

func TestMemoryDeleteAccount(t *testing.T)   { testDeleteAccount(t, NewMemory()) }
func TestPostgresDeleteAccount(t *testing.T) { testDeleteAccount(t, testStore(t)) }

func TestMemoryDeletionOfPendingWork(t *testing.T)   { testDeletionOfPendingWork(t, NewMemory()) }
func TestPostgresDeletionOfPendingWork(t *testing.T) { testDeletionOfPendingWork(t, testStore(t)) }

func TestMemoryConvertWorkspace(t *testing.T)   { testConvertWorkspace(t, NewMemory()) }
func TestPostgresConvertWorkspace(t *testing.T) { testConvertWorkspace(t, testStore(t)) }

func TestMemoryTermsAcceptances(t *testing.T)   { testTermsAcceptances(t, NewMemory()) }
func TestPostgresTermsAcceptances(t *testing.T) { testTermsAcceptances(t, testStore(t)) }

var exitNow = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

// exitCase fills workspaces with one row of everything.
type exitCase struct {
	*testing.T
	Store
	ctx context.Context
}

func (c exitCase) must(err error) {
	c.Helper()
	if err != nil {
		c.Fatal(err)
	}
}

func (c exitCase) user(githubID int64, login string) User {
	c.Helper()
	user, err := c.UpsertUser(c.ctx, githubID, login, "Name of "+login, "https://example.com/"+login)
	c.must(err)
	return user
}

func (c exitCase) team(owner User, name string) Workspace {
	c.Helper()
	w, err := c.CreateWorkspace(c.ctx, owner.ID, name, exitNow)
	c.must(err)
	return w
}

func (c exitCase) join(w Workspace, user User, role Role) error {
	invitation, err := c.Invite(c.ctx, Invitation{WorkspaceID: w.ID, GitHubID: user.GitHubID, Login: user.Login, Role: role, InvitedBy: "x", ExpiresAt: exitNow.Add(time.Hour)})
	c.must(err)
	_, err = c.AcceptInvitation(c.ctx, invitation.ID, user, -1, exitNow)
	return err
}

func (c exitCase) build(w Workspace, user User, free *FreeAllowance) (Build, error) {
	return c.CreateBuild(c.ctx, Build{
		WorkspaceID: w.ID, UserID: user.ID, CreatedBy: user.Login, RepositoryGitHubID: 101, Repository: "acme/one", Ref: "main", Target: "linux_x64",
		HostOS: OSLinux, Pool: PoolPlatform, CreditsPerMinute: 1, RetentionDays: 7,
	}, BuildLimits{Credits: 100, Builds: 15, MaxMinutes: 5, Free: free}, MonthStart(exitNow), exitNow)
}

// ended returns a finished build with a package, another one that the runner never finished sending, and a line of its log.
func (c exitCase) ended(w Workspace, user User) Build {
	c.Helper()
	b, err := c.build(w, user, nil)
	c.must(err)
	token := fmt.Sprintf("launch-%d", b.ID)
	b, err = c.LaunchNextBuild(c.ctx, w.ID, Launch{WorkspaceMax: 9, PlatformMax: 9, TokenHash: token, RunnerSuffix: "x"}, exitNow)
	c.must(err)
	_, err = c.OfferBuild(c.ctx, token, "session-"+token)
	c.must(err)
	_, err = c.ClaimBuild(c.ctx, token, "session-"+token, exitNow)
	c.must(err)
	c.must(c.AppendBuildLogs(c.ctx, b.ID, []string{"hello"}, 10))
	for _, name := range []string{"app.zip", "late.zip"} {
		artifact, err := c.ReserveBuildArtifact(c.ctx, BuildArtifact{
			BuildID: b.ID, Name: name, Size: 1, SHA256: strings.Repeat("0", 64), StorageKey: fmt.Sprintf("%d/%d/%s", w.ID, b.ID, name), ExpiresAt: exitNow.Add(time.Hour),
		}, ArtifactLimits{Bytes: 100, Files: 9})
		c.must(err)
		if name == "app.zip" {
			c.must(c.CommitBuildArtifact(c.ctx, artifact.ID, exitNow.Add(time.Hour)))
		}
	}
	b, _, err = c.FinishBuild(c.ctx, b.ID, BuildSucceeded, "", exitNow)
	c.must(err)
	return b
}

func (c exitCase) secret(w Workspace) error {
	return c.SetBuildSecret(c.ctx, BuildSecret{WorkspaceID: w.ID, RepositoryGitHubID: 101, Kind: "env", Name: "NSGO_X", Ciphertext: []byte("x"), UpdatedAt: exitNow})
}

func (c exitCase) trigger(w Workspace, user User) error {
	_, err := c.CreateBuildTrigger(c.ctx, BuildTrigger{
		WorkspaceID: w.ID, RepositoryGitHubID: 101, UserID: user.ID, CreatedBy: user.Login, RefKind: RefBranch, Pattern: user.Login, AppDir: ".", Target: "web", Pool: PoolPlatform, CreatedAt: exitNow,
	})
	return err
}

func (c exitCase) apiToken(user User) APIToken {
	return APIToken{UserID: user.ID, Name: "Phone", Client: "app", Scopes: []string{"read"}, CreatedAt: exitNow, LastUsedAt: exitNow, ExpiresAt: exitNow.Add(time.Hour)}
}

func (c exitCase) apiCode(user User) APICode {
	return APICode{Kind: CodePairing, UserID: user.ID, Scopes: []string{"read"}, ExpiresAt: exitNow.Add(time.Hour)}
}

func (c exitCase) email(user User) {
	c.Helper()
	c.must(c.SetPendingEmail(c.ctx, user.ID, user.Login+"@example.com", "code", exitNow.Add(time.Hour)))
	if ok, err := c.ConfirmEmail(c.ctx, user.ID, "code", 5, exitNow); err != nil || !ok {
		c.Fatalf("confirmed = %t, %v", ok, err)
	}
}

func (c exitCase) notify(w Workspace, event string) error {
	return c.QueueNotification(c.ctx, Notification{WorkspaceID: w.ID, Event: event, Subject: "s", Body: "b"}, exitNow)
}

// refuse records a push that started no build, with a status for its commit.
func (c exitCase) refuse(w Workspace, delivery string) (bool, error) {
	return c.RefusePush(c.ctx, PushEvent{DeliveryID: delivery, RepositoryGitHubID: 101, InstallationGitHubID: 10, Repository: "acme/one", RefKind: RefBranch, Ref: "main", CommitSHA: delivery},
		BuildTrigger{ID: 1, WorkspaceID: w.ID, AppDir: ".", Target: "web"}, Refusal{Code: cloudapi.CodeNotFound, Reason: "r", CommitStatus: "nsgo-cloud/web"}, exitNow)
}

func (c exitCase) repository(w Workspace) error {
	return c.SaveWorkspaceRepository(c.ctx, WorkspaceRepository{WorkspaceID: w.ID, GitHubID: 101, InstallationGitHubID: 10, FullName: "acme/one"})
}

func (c exitCase) host(w Workspace) error {
	_, err := c.CreateBuildHost(c.ctx, BuildHost{WorkspaceID: w.ID, Name: "mac", OS: OSMacOS}, "host-"+time.Duration(w.ID).String(), exitNow)
	return err
}

// source lets the builds of acme/one read another repository, a different one for each person.
func (c exitCase) source(w Workspace, user User) error {
	return c.AllowSourceRepository(c.ctx, SourceRepository{WorkspaceID: w.ID, RepositoryGitHubID: 101, GitHubID: 200 + user.GitHubID, FullName: "acme/" + user.Login, UserID: user.ID, CreatedAt: exitNow}, 9)
}

func (c exitCase) fill(w Workspace, user User) {
	c.Helper()
	c.must(c.repository(w))
	c.must(c.SetSigningRules(c.ctx, w.ID, 101, []SigningRule{{RefKind: RefBranch, Pattern: "main"}}))
	c.must(c.secret(w))
	c.must(c.trigger(w, user))
	c.must(c.source(w, user))
	c.must(c.host(w))
	c.must(c.AddWorkspaceEvent(c.ctx, WorkspaceEvent{WorkspaceID: w.ID, Actor: user.Login, Action: "filled", CreatedAt: exitNow}))
	_, err := c.Invite(c.ctx, Invitation{WorkspaceID: w.ID, GitHubID: 777, Login: "guest", Role: RoleViewer, InvitedBy: user.Login, ExpiresAt: exitNow.Add(time.Hour)})
	c.must(err)
}

// access counts what a deletion takes away at once.
func (c exitCase) access(w Workspace) []int {
	c.Helper()
	members, err := c.WorkspaceMembers(c.ctx, w.ID)
	c.must(err)
	invitations, err := c.WorkspaceInvitations(c.ctx, w.ID, exitNow)
	c.must(err)
	repos, err := c.WorkspaceRepositories(c.ctx, w.ID)
	c.must(err)
	rules, err := c.SigningRules(c.ctx, w.ID)
	c.must(err)
	secrets, err := c.BuildSecrets(c.ctx, w.ID, 101)
	c.must(err)
	triggers, err := c.BuildTriggers(c.ctx, w.ID)
	c.must(err)
	hosts, err := c.BuildHosts(c.ctx, w.ID)
	c.must(err)
	sources, err := c.SourceRepositories(c.ctx, w.ID)
	c.must(err)
	return []int{len(members), len(invitations), len(repos), len(rules), len(secrets), len(triggers), len(hosts), len(sources)}
}

func testDeleteWorkspace(t *testing.T, st Store) {
	c := exitCase{t, st, context.Background()}
	alice, bob := c.user(1, "alice"), c.user(2, "bob")
	team, other := c.team(alice, "Acme"), c.team(alice, "Other")
	for _, w := range []Workspace{team, other} {
		c.fill(w, alice)
		c.must(c.join(w, bob, RoleAdmin))
	}
	c.must(st.SetStripeCustomer(c.ctx, team.ID, "cus_team", false))
	_, err := st.SetBuildCredits(c.ctx, CreditEntry{WorkspaceID: team.ID, Key: "checkout:cs_1", Credits: 1000, Description: "Purchase of alice", CreatedAt: exitNow})
	c.must(err)
	first, kept := c.ended(team, alice), c.ended(other, alice)
	open, err := c.build(team, bob, nil)
	c.must(err)

	for who, id := range map[string]int64{"an admin": bob.ID, "a stranger": 999} {
		if err := st.DeleteWorkspace(c.ctx, team.ID, id, exitNow); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s deleted the workspace: %v", who, err)
		}
	}
	c.must(st.DeleteWorkspace(c.ctx, team.ID, alice.ID, exitNow))
	if err := st.DeleteWorkspace(c.ctx, team.ID, 0, exitNow); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second deletion = %v", err)
	}
	if got := c.access(team); !slices.Equal(got, []int{0, 0, 0, 0, 0, 0, 0, 0}) {
		t.Fatalf("left at once: %v", got)
	}
	if got := c.access(other); !slices.Equal(got, []int{2, 1, 1, 1, 1, 1, 1, 1}) {
		t.Fatalf("the other workspace has %v", got)
	}
	if _, err := st.TouchBuildHost(c.ctx, "host-"+time.Duration(team.ID).String(), 1, "", exitNow); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a host of a deleted workspace reports: %v", err)
	}
	if _, err := st.WorkspaceByID(c.ctx, team.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted workspace = %v", err)
	}
	// Late requests write nothing.
	for name, write := range map[string]func() error{
		"build": func() error { _, err := c.build(team, alice, nil); return err },
		"launch": func() error {
			_, err := st.LaunchNextBuild(c.ctx, team.ID, Launch{WorkspaceMax: 9, PlatformMax: 9, TokenHash: "l"}, exitNow)
			return err
		},
		"secret":     func() error { return c.secret(team) },
		"trigger":    func() error { return c.trigger(team, alice) },
		"repository": func() error { return c.repository(team) },
		"source":     func() error { return c.source(team, alice) },
		"host":       func() error { return c.host(team) },
		"name":       func() error { return st.RenameWorkspace(c.ctx, team.ID, "Back") },
		"plan":       func() error { return st.SetWorkspacePlan(c.ctx, team.ID, "team") },
		"paid plan":  func() error { return st.SetSubscriptionPlan(c.ctx, team.ID, "team", false, nil) },
		"customer":   func() error { return st.SetStripeCustomer(c.ctx, team.ID, "cus_other", false) },
		"suspension": func() error { return st.SuspendWorkspace(c.ctx, team.ID, "x") },
		"pause":      func() error { return st.SetSigningPause(c.ctx, team.ID, true, exitNow) },
		"invitation": func() error {
			_, err := st.Invite(c.ctx, Invitation{WorkspaceID: team.ID, GitHubID: 3, Role: RoleViewer, ExpiresAt: exitNow.Add(time.Hour)})
			return err
		},
	} {
		if err := write(); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s after the deletion = %v", name, err)
		}
	}
	c.must(st.AddWorkspaceEvent(c.ctx, WorkspaceEvent{WorkspaceID: team.ID, Actor: "late", Action: "late", CreatedAt: exitNow}))
	if events, err := st.WorkspaceEvents(c.ctx, team.ID, 0, 1); err != nil || len(events) != 1 || events[0].Actor == "late" {
		t.Fatalf("events = %+v, %v", events, err)
	}

	left, err := st.DeletedWorkspaces(c.ctx)
	if err != nil || len(left) != 1 || left[0].ID != team.ID || left[0].Name != "" || left[0].StripeCustomer != "cus_team" || left[0].DeletedAt == nil {
		t.Fatalf("deleted workspaces = %+v, %v", left, err)
	}
	ids := func(workspace Workspace, before time.Time) []int64 {
		t.Helper()
		out, err := st.DeletableBuilds(c.ctx, workspace.ID, before, 10)
		c.must(err)
		return out
	}
	later := exitNow.Add(time.Hour)
	// A build machine that may still exist can still send packages.
	if got := ids(team, later); len(got) != 0 {
		t.Fatalf("deletable with a machine = %v", got)
	}
	c.must(st.BuildMachineLaunched(c.ctx, first.RunnerID, exitNow))
	c.must(st.BuildMachineDeleted(c.ctx, first.RunnerID, exitNow.Add(13*time.Hour)))
	c.must(st.BuildMachineDeleted(c.ctx, kept.RunnerID, exitNow))
	// The machine of the build ran until the next day.
	tomorrow := exitNow.Add(20 * time.Hour)
	budget := func(when string) {
		t.Helper()
		want := MachineTime{Day: time.Hour, Month: 13 * time.Hour}
		if use, err := st.MachineUse(c.ctx, tomorrow); err != nil || use.Used != want || use.Reserved != want {
			t.Fatalf("machine time %s = %+v, %v", when, use, err)
		}
		if use, err := st.MachineUse(c.ctx, tomorrow.AddDate(0, 1, 0)); err != nil || use != (MachineUse{}) {
			t.Fatalf("machine time %s, a month later = %+v, %v", when, use, err)
		}
	}
	budget("before the deletion of the build")
	c.must(st.AddPackageDownload(c.ctx, team.ID, MonthStart(exitNow), 5, 7))
	if got := ids(team, later); !slices.Equal(got, []int64{first.ID}) {
		t.Fatalf("deletable = %v, want only the build that ended", got)
	}
	if got := ids(team, exitNow); len(got) != 0 {
		t.Fatalf("deletable too early = %v", got)
	}
	// Nothing of a workspace that is not deleted is in reach.
	if got := ids(other, later); len(got) != 0 {
		t.Fatalf("deletable in the other workspace = %v", got)
	}
	if err := st.DeleteBuild(c.ctx, other.ID, kept.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleting a build of the other workspace = %v", err)
	}
	if err := st.DeleteBuild(c.ctx, team.ID, kept.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleting a build under a wrong workspace = %v", err)
	}
	if _, err := st.FinishWorkspaceDeletion(c.ctx, other.ID, later); !errors.Is(err, ErrNotFound) {
		t.Fatalf("finishing the other workspace = %v", err)
	}
	if err := st.DeleteBuild(c.ctx, team.ID, first.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("deleting a build with a package = %v", err)
	}
	artifacts, err := st.StoredArtifacts(c.ctx, first.ID)
	if err != nil || len(artifacts) != 2 {
		t.Fatalf("packages = %+v, %v", artifacts, err)
	}
	c.must(st.DeleteBuildArtifact(c.ctx, artifacts[0].ID))
	if err := st.DeleteBuild(c.ctx, team.ID, first.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("deleting a build with an unfinished package = %v", err)
	}
	c.must(st.DeleteBuildArtifact(c.ctx, artifacts[1].ID))
	c.must(st.DeleteBuild(c.ctx, team.ID, first.ID))
	if done, err := st.FinishWorkspaceDeletion(c.ctx, team.ID, later); err != nil || done {
		t.Fatalf("finished with an open build: %t, %v", done, err)
	}
	_, _, err = st.FinishBuild(c.ctx, open.ID, BuildCancelled, "", exitNow)
	c.must(err)
	c.must(st.DeleteBuild(c.ctx, team.ID, open.ID))
	for range 2 {
		if done, err := st.FinishWorkspaceDeletion(c.ctx, team.ID, later); err != nil || !done {
			t.Fatalf("finish = %t, %v", done, err)
		}
	}
	if left, err := st.DeletedWorkspaces(c.ctx); err != nil || len(left) != 0 {
		t.Fatalf("left = %+v, %v", left, err)
	}
	budget("after the deletion of the workspace")
	if usage, err := st.PackageUsage(c.ctx, team.ID, MonthStart(exitNow)); err != nil || usage != (PackageUsage{}) {
		t.Fatalf("package usage = %+v, %v", usage, err)
	}
	// The payments stay, without a word about the customer.
	paid, err := st.WorkspaceByStripeCustomer(c.ctx, "cus_team")
	if err != nil || paid.ID != team.ID || paid.DeletedAt == nil {
		t.Fatalf("customer = %+v, %v", paid, err)
	}
	if entries, err := st.BuildCreditEntries(c.ctx, team.ID, 10); err != nil || len(entries) != 1 || entries[0].Credits != 1000 || entries[0].Description != "" {
		t.Fatalf("credits = %+v, %v", entries, err)
	}
	if events, err := st.WorkspaceEvents(c.ctx, team.ID, 0, 10); err != nil || len(events) != 0 {
		t.Fatalf("audit log = %+v, %v", events, err)
	}
	if lines, err := st.BuildLogsAfter(c.ctx, kept.ID, 0, 10); err != nil || len(lines) != 1 {
		t.Fatalf("log of the other workspace = %+v, %v", lines, err)
	}

	// Without payments, nothing is left at all.
	c.must(st.DeleteWorkspace(c.ctx, other.ID, alice.ID, exitNow))
	artifacts, err = st.StoredArtifacts(c.ctx, kept.ID)
	c.must(err)
	for _, artifact := range artifacts {
		c.must(st.DeleteBuildArtifact(c.ctx, artifact.ID))
	}
	c.must(st.DeleteBuild(c.ctx, other.ID, kept.ID))
	if done, err := st.FinishWorkspaceDeletion(c.ctx, other.ID, later); err != nil || !done {
		t.Fatalf("finish = %t, %v", done, err)
	}
	if _, err := st.FinishWorkspaceDeletion(c.ctx, other.ID, later); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a workspace without payments left a row: %v", err)
	}
}

func testDeleteAccount(t *testing.T, st Store) {
	c := exitCase{t, st, context.Background()}
	alice, bob := c.user(1, "alice"), c.user(2, "bob")
	personal, err := st.PersonalWorkspace(c.ctx, alice.ID)
	c.must(err)
	c.fill(personal, alice)
	owned, joined := c.team(alice, "Owned"), c.team(bob, "Joined")
	c.must(c.join(owned, bob, RoleDeveloper))
	c.must(c.join(joined, alice, RoleDeveloper))
	c.must(c.trigger(joined, alice))
	c.must(c.trigger(joined, bob))
	c.must(c.repository(joined))
	c.must(c.source(joined, alice))
	c.must(c.source(joined, bob))
	mine, theirs := c.ended(personal, alice), c.ended(joined, alice)
	_, err = st.CreateSession(c.ctx, alice.ID, "session", exitNow.Add(time.Hour))
	c.must(err)
	c.must(st.SaveGitHubToken(c.ctx, alice.ID, []byte("token")))
	token, err := st.CreateAPIToken(c.ctx, "api-token", c.apiToken(alice))
	c.must(err)
	c.must(st.SaveAPIDevice(c.ctx, APIDevice{ID: "phone", UserID: alice.ID, TokenID: token.ID, Platform: "ios", PushToken: "push", Events: []string{}}))
	c.must(st.SaveAPICode(c.ctx, "api-code", c.apiCode(alice), exitNow))
	request := APIRequest{UserID: alice.ID, Key: "key", Hash: "first", CreatedAt: exitNow}
	_, _, err = st.HoldAPIRequest(c.ctx, request)
	c.must(err)
	c.must(st.AddAudit(c.ctx, alice.ID, "login", "alice"))
	c.must(st.GrantAccess(c.ctx, AccessGrant{GitHubID: 1, Login: "alice", CreatedAt: exitNow}))
	c.must(st.AcceptTerms(c.ctx, TermsAcceptance{UserID: alice.ID, Version: "1", Place: TermsAtSignIn, AcceptedAt: exitNow}))
	c.must(st.AcceptTerms(c.ctx, TermsAcceptance{UserID: alice.ID, Version: "1", Place: TermsAtCheckout, WorkspaceID: joined.ID, AcceptedAt: exitNow}))
	installation, err := st.UpsertInstallation(c.ctx, alice.ID, 10, "alice")
	c.must(err)
	c.must(st.ReplaceRepositories(c.ctx, alice.ID, installation.ID, []Repository{{GitHubID: 101, FullName: "acme/one"}}))
	_, err = st.Invite(c.ctx, Invitation{WorkspaceID: c.team(bob, "Open").ID, GitHubID: 1, Login: "alice", Role: RoleViewer, InvitedBy: "bob", ExpiresAt: exitNow.Add(time.Hour)})
	c.must(err)

	deletion := AccountDeletion{UserID: alice.ID, PeriodStart: MonthStart(exitNow), Hold: FreeBuildHold{Key: "alice-key", EndsAt: MonthStart(exitNow).AddDate(0, 1, 0)}}
	var needed *SoleOwnerError
	if _, err := st.DeleteAccount(c.ctx, deletion, exitNow); !errors.As(err, &needed) || len(needed.Workspaces) != 1 || needed.Workspaces[0].ID != owned.ID || needed.Workspaces[0].Name != "Owned" {
		t.Fatalf("deleting an only owner = %v", err)
	}
	if _, err := st.WorkspaceByID(c.ctx, personal.ID); err != nil {
		t.Fatalf("a refused deletion changed something: %v", err)
	}
	c.must(st.SetMemberRole(c.ctx, owned.ID, bob.ID, RoleOwner))
	exit, err := st.DeleteAccount(c.ctx, deletion, exitNow)
	slices.Sort(exit.Teams)
	if err != nil || exit.PersonalID != personal.ID || !slices.Equal(exit.Teams, []int64{owned.ID, joined.ID}) {
		t.Fatalf("exit = %+v, %v", exit, err)
	}
	if _, err := st.DeleteAccount(c.ctx, deletion, exitNow); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second deletion = %v", err)
	}

	gone, err := st.UserByID(c.ctx, alice.ID)
	if err != nil || gone.Login != deletedLogin || gone.Name != "" || gone.AvatarURL != "" || gone.GitHubID == 1 {
		t.Fatalf("user = %+v, %v", gone, err)
	}
	if _, err := st.SessionByHash(c.ctx, "session"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("session = %v", err)
	}
	if _, err := st.APITokenByHash(c.ctx, "api-token", exitNow); !errors.Is(err, ErrNotFound) {
		t.Fatalf("token of an app = %v", err)
	}
	if _, err := st.TakeAPICode(c.ctx, "api-code", CodePairing, exitNow); !errors.Is(err, ErrNotFound) {
		t.Fatalf("pairing code = %v", err)
	}
	if devices, err := st.APIDevicesByUser(c.ctx, alice.ID); err != nil || len(devices) != 0 {
		t.Fatalf("devices = %+v, %v", devices, err)
	}
	request.Hash = "second"
	if held, fresh, err := st.HoldAPIRequest(c.ctx, request); err != nil || !fresh {
		t.Fatalf("idempotency key = %+v, %t, %v", held, fresh, err)
	}
	if _, err := st.UserByLogin(c.ctx, deletedLogin); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a deleted account has a login: %v", err)
	}
	if _, err := st.AccessGrant(c.ctx, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("grant = %v", err)
	}
	if got := c.access(personal); !slices.Equal(got, []int{0, 0, 0, 0, 0, 0, 0, 0}) {
		t.Fatalf("personal workspace has %v", got)
	}
	if open, err := st.InvitationsFor(c.ctx, 1, exitNow); err != nil || len(open) != 0 {
		t.Fatalf("invitations = %+v, %v", open, err)
	}
	if audit, err := st.AuditByUser(c.ctx, alice.ID, 10); err != nil || len(audit) != 0 {
		t.Fatalf("audit = %+v, %v", audit, err)
	}
	if repos, err := st.RepositoriesByUser(c.ctx, alice.ID); err != nil || len(repos) != 0 {
		t.Fatalf("repositories = %+v, %v", repos, err)
	}
	if terms, err := st.TermsAcceptances(c.ctx, alice.ID); err != nil || len(terms) != 1 || terms[0].Place != TermsAtCheckout {
		t.Fatalf("terms = %+v, %v", terms, err)
	}
	// The team keeps the build and bob's trigger.
	if b, err := st.BuildByID(c.ctx, joined.ID, theirs.ID); err != nil || b.CreatedBy != "alice" {
		t.Fatalf("team build = %+v, %v", b, err)
	}
	if triggers, err := st.BuildTriggers(c.ctx, joined.ID); err != nil || len(triggers) != 1 || triggers[0].UserID != bob.ID {
		t.Fatalf("triggers = %+v, %v", triggers, err)
	}
	if sources, err := st.SourceRepositories(c.ctx, joined.ID); err != nil || len(sources) != 1 || sources[0].UserID != bob.ID {
		t.Fatalf("source repositories = %+v, %v", sources, err)
	}
	if _, err := st.BuildByID(c.ctx, personal.ID, mine.ID); err != nil {
		t.Fatalf("the build went before its package: %v", err)
	}

	// A request that began before the deletion changes nothing any more.
	for name, late := range map[string]func() error{
		"session":   func() error { _, err := st.CreateSession(c.ctx, alice.ID, "late", exitNow.Add(time.Hour)); return err },
		"token":     func() error { return st.SaveGitHubToken(c.ctx, alice.ID, []byte("late")) },
		"app":       func() error { _, err := st.CreateAPIToken(c.ctx, "late", c.apiToken(alice)); return err },
		"app code":  func() error { return st.SaveAPICode(c.ctx, "late", c.apiCode(alice), exitNow) },
		"personal":  func() error { _, err := st.PersonalWorkspace(c.ctx, alice.ID); return err },
		"workspace": func() error { _, err := st.CreateWorkspace(c.ctx, alice.ID, "Late", exitNow); return err },
		"trigger":   func() error { return c.trigger(joined, alice) },
		"source":    func() error { return c.source(joined, alice) },
		"join":      func() error { return c.join(joined, alice, RoleOwner) },
	} {
		if err := late(); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s of a deleted account = %v", name, err)
		}
	}
	c.must(st.AddAudit(c.ctx, alice.ID, "logout", "alice"))
	c.must(st.ReplaceRepositories(c.ctx, alice.ID, installation.ID, []Repository{{GitHubID: 101, FullName: "acme/one"}}))
	if audit, _ := st.AuditByUser(c.ctx, alice.ID, 10); len(audit) != 0 {
		t.Fatalf("late audit = %+v", audit)
	}
	if repos, _ := st.RepositoriesByUser(c.ctx, alice.ID); len(repos) != 0 {
		t.Fatalf("late repositories = %+v", repos)
	}

	// The authorization stays until it is given back.
	if accounts, err := st.DeletedAccounts(c.ctx); err != nil || len(accounts) != 1 || accounts[0].UserID != alice.ID || !accounts[0].DeletedAt.Equal(exitNow) {
		t.Fatalf("deleted accounts = %+v, %v", accounts, err)
	}
	if token, err := st.GitHubToken(c.ctx, alice.ID); err != nil || string(token) != "token" {
		t.Fatalf("token = %q, %v", token, err)
	}
	if err := st.FinishAccountDeletion(c.ctx, bob.ID, true, exitNow); !errors.Is(err, ErrNotFound) {
		t.Fatalf("finishing a living account = %v", err)
	}
	// A synchronisation that began before the deletion ends after it.
	owner := func() int64 {
		t.Helper()
		i, err := st.UpsertInstallation(c.ctx, 0, 10, "alice")
		c.must(err)
		return i.UserID
	}
	_, err = st.UpsertInstallation(c.ctx, alice.ID, 10, "alice")
	c.must(err)
	c.must(st.FinishAccountDeletion(c.ctx, alice.ID, false, exitNow))
	if accounts, err := st.DeletedAccounts(c.ctx); err != nil || len(accounts) != 1 || owner() != 0 {
		t.Fatalf("deleted accounts while requests can still run = %+v, %v; the installation belongs to %d", accounts, err, owner())
	}
	_, err = st.UpsertInstallation(c.ctx, alice.ID, 10, "alice")
	c.must(err)
	c.must(st.FinishAccountDeletion(c.ctx, alice.ID, true, exitNow))
	if owner() != 0 {
		t.Fatal("the installation belongs to a deleted account")
	}
	if _, err := st.GitHubToken(c.ctx, alice.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("token after the end = %v", err)
	}
	if accounts, err := st.DeletedAccounts(c.ctx); err != nil || len(accounts) != 0 {
		t.Fatalf("deleted accounts = %+v, %v", accounts, err)
	}

	// The same person comes back as somebody new, without a second free allowance in this month.
	again := c.user(1, "alice")
	if again.ID == alice.ID {
		t.Fatal("the new account took over the deleted one")
	}
	fresh, err := st.PersonalWorkspace(c.ctx, again.ID)
	c.must(err)
	free := &FreeAllowance{UserID: again.ID, Key: "alice-key"}
	var quota *QuotaError
	if _, err := c.build(fresh, again, free); !errors.As(err, &quota) || quota.Code != cloudapi.CodeBuildsExhausted {
		t.Fatalf("free build after a deletion = %v", err)
	}
	c.must(st.PruneFreeBuildHolds(c.ctx, exitNow))
	if _, err := c.build(fresh, again, free); !errors.As(err, &quota) {
		t.Fatalf("a hold ended too early: %v", err)
	}
	c.must(st.PruneFreeBuildHolds(c.ctx, deletion.Hold.EndsAt))
	if _, err := c.build(fresh, again, free); err != nil {
		t.Fatalf("free build in the next month = %v", err)
	}

	// A person who may not sign in does not come back this way.
	c.must(st.RevokeAccess(c.ctx, 1, "alice", exitNow))
	if _, err := st.DeleteAccount(c.ctx, AccountDeletion{UserID: again.ID, PeriodStart: exitNow}, exitNow); err != nil {
		t.Fatal(err)
	}
	if grant, err := st.AccessGrant(c.ctx, 1); err != nil || grant.RevokedAt == nil {
		t.Fatalf("revocation = %+v, %v", grant, err)
	}
}

func testDeletionOfPendingWork(t *testing.T, st Store) {
	c := exitCase{t, st, context.Background()}
	alice, bob := c.user(1, "alice"), c.user(2, "bob")
	c.email(alice)
	c.email(bob)
	team, other := c.team(alice, "Acme"), c.team(bob, "Other")
	c.must(c.join(other, alice, RoleAdmin))
	builds := map[int64]Build{}
	for _, w := range []Workspace{team, other} {
		b, err := st.CreateBuild(c.ctx, Build{
			WorkspaceID: w.ID, UserID: alice.ID, RepositoryGitHubID: 101, InstallationGitHubID: 10, Repository: "acme/one", Ref: "main", RefKind: RefBranch, CommitSHA: "built-" + w.Name, AppDir: ".", Target: "web",
			HostOS: OSLinux, Pool: PoolPlatform, CreditsPerMinute: 1, RetentionDays: 7, OnPush: true, DeliveryID: "built-" + w.Name, TriggerID: 1, CommitStatus: "nsgo-cloud/web",
		}, BuildLimits{Credits: 100, Builds: 15, MaxMinutes: 5}, MonthStart(exitNow), exitNow)
		c.must(err)
		builds[w.ID] = b
		if ok, err := c.refuse(w, "refused-"+w.Name); err != nil || !ok {
			t.Fatalf("refused = %t, %v", ok, err)
		}
		c.must(c.notify(w, "event-"+w.Name))
	}
	clock := exitNow
	// Each call comes after the claims of the one before have ended.
	statuses := func() []string {
		t.Helper()
		clock = clock.Add(time.Minute)
		out := []string{}
		for {
			s, err := st.ClaimCommitStatus(c.ctx, clock, clock.Add(time.Second))
			if errors.Is(err, ErrNotFound) {
				slices.Sort(out)
				return out
			}
			c.must(err)
			out = append(out, s.CommitSHA+" "+string(s.State))
		}
	}
	mail := func() []string {
		t.Helper()
		clock = clock.Add(time.Minute)
		out := []string{}
		for {
			n, err := st.ClaimNotification(c.ctx, clock, clock.Add(time.Second))
			if errors.Is(err, ErrNotFound) {
				slices.Sort(out)
				return out
			}
			c.must(err)
			out = append(out, n.Address+" "+n.Event)
		}
	}
	same := func(what string, got []string, want ...string) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Fatalf("%s = %q, want %q", what, got, want)
		}
	}

	c.must(st.DeleteWorkspace(c.ctx, team.ID, alice.ID, exitNow))
	if ok, err := c.refuse(team, "late"); err != nil || ok {
		t.Fatalf("a push was recorded after the deletion: %t, %v", ok, err)
	}
	c.must(c.notify(team, "late"))
	for w, want := range map[int64]int{team.ID: 0, other.ID: 1} {
		if refused, err := st.RefusedPushes(c.ctx, w, 10); err != nil || len(refused) != want {
			t.Fatalf("refused pushes = %+v, %v, want %d", refused, err, want)
		}
	}
	if ran, err := st.TriggersRun(c.ctx, "built-Acme"); err != nil || len(ran) != 0 {
		t.Fatalf("runs = %v, %v", ran, err)
	}
	same("mail", mail(), "alice@example.com event-Other", "bob@example.com event-Other")

	// GitHub hears that the build was cancelled, or its commit would wait for ever.
	_, _, err := st.FinishBuild(c.ctx, builds[team.ID].ID, BuildCancelled, "", exitNow)
	c.must(err)
	same("statuses", statuses(), "built-Acme cancelled", "built-Other queued", "refused-Acme ", "refused-Other ")
	c.must(st.DeleteBuild(c.ctx, team.ID, builds[team.ID].ID))
	same("statuses after the build", statuses(), "built-Other queued", "refused-Acme ", "refused-Other ")
	if done, err := st.FinishWorkspaceDeletion(c.ctx, team.ID, exitNow); err != nil || !done {
		t.Fatalf("finish = %t, %v", done, err)
	}
	same("statuses at the end", statuses(), "built-Other queued", "refused-Other ")

	_, err = st.DeleteAccount(c.ctx, AccountDeletion{UserID: alice.ID, PeriodStart: exitNow}, exitNow)
	c.must(err)
	if err := st.SetPendingEmail(c.ctx, alice.ID, "late@example.com", "code", exitNow.Add(time.Hour)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("late address = %v", err)
	}
	if address, err := st.UserEmail(c.ctx, alice.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("address = %+v, %v", address, err)
	}
	if address, err := st.UserEmail(c.ctx, bob.ID); err != nil || address.Address != "bob@example.com" {
		t.Fatalf("address of bob = %+v, %v", address, err)
	}
	same("mail at the end", mail(), "bob@example.com event-Other")
}

func testConvertWorkspace(t *testing.T, st Store) {
	c := exitCase{t, st, context.Background()}
	alice := c.user(1, "alice")
	personal, err := st.PersonalWorkspace(c.ctx, alice.ID)
	c.must(err)
	c.fill(personal, alice)
	conversion := Conversion{WorkspaceID: personal.ID, UserID: alice.ID, Name: "Acme", PeriodStart: MonthStart(exitNow), Hold: FreeBuildHold{Key: "alice-key", EndsAt: exitNow.AddDate(0, 1, 0)}}
	free := &FreeAllowance{UserID: alice.ID, Key: "alice-key"}
	if _, err := c.build(personal, alice, free); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ConvertWorkspace(c.ctx, conversion); !errors.Is(err, ErrFreeBuildsUsed) {
		t.Fatalf("conversion after free builds = %v", err)
	}
	wrong := conversion
	wrong.UserID, wrong.Paid = 999, true
	if _, err := st.ConvertWorkspace(c.ctx, wrong); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a stranger converted the workspace: %v", err)
	}
	conversion.Paid = true
	team, err := st.ConvertWorkspace(c.ctx, conversion)
	if err != nil || team.ID != personal.ID || team.Personal() || team.Name != "Acme" {
		t.Fatalf("converted = %+v, %v", team, err)
	}
	if got := c.access(team); !slices.Equal(got, []int{1, 1, 1, 1, 1, 1, 1, 1}) {
		t.Fatalf("the team has %v", got)
	}
	if _, err := st.ConvertWorkspace(c.ctx, conversion); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second conversion = %v", err)
	}
	fresh, err := st.PersonalWorkspace(c.ctx, alice.ID)
	if err != nil || fresh.ID == team.ID || !fresh.Personal() {
		t.Fatalf("new personal workspace = %+v, %v", fresh, err)
	}
	var quota *QuotaError
	if _, err := c.build(fresh, alice, free); !errors.As(err, &quota) || quota.Code != cloudapi.CodeBuildsExhausted {
		t.Fatalf("second free allowance = %v", err)
	}
	// A request that read the workspace while it was personal.
	if _, err := c.build(team, alice, free); !errors.As(err, &quota) || quota.Code != cloudapi.CodePlanRequired {
		t.Fatalf("free build in a team = %v", err)
	}
}

func testTermsAcceptances(t *testing.T, st Store) {
	c := exitCase{t, st, context.Background()}
	alice := c.user(1, "alice")
	team := c.team(alice, "Acme")
	for i, a := range []TermsAcceptance{
		{Version: "1", Place: TermsAtSignIn}, {Version: "1", Place: TermsAtSignIn}, {Version: "2", Place: TermsAtSignIn},
		{Version: "2", Place: TermsAtCheckout, WorkspaceID: team.ID}, {Version: "2", Place: TermsAtCheckout, WorkspaceID: team.ID},
	} {
		a.UserID, a.AcceptedAt = alice.ID, exitNow.Add(time.Duration(i)*time.Minute)
		c.must(st.AcceptTerms(c.ctx, a))
	}
	got, err := st.TermsAcceptances(c.ctx, alice.ID)
	c.must(err)
	// The first acceptance of a version counts at sign-in, and every checkout has its own.
	if len(got) != 4 || got[0].WorkspaceID != team.ID || got[2].Version != "2" || got[3].Version != "1" || !got[3].AcceptedAt.Equal(exitNow) {
		t.Fatalf("acceptances = %+v", got)
	}
	if other, err := st.TermsAcceptances(c.ctx, 999); err != nil || len(other) != 0 {
		t.Fatalf("acceptances of nobody = %+v, %v", other, err)
	}
}

// Whoever adds a table must decide what a deletion does with it.
func TestPostgresDeletionKnowsEveryTable(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	for column, known := range map[string][]string{
		"workspace_id": slices.Concat(workspaceAccess, workspaceRest, workspaceKept),
		"user_id":      slices.Concat(userRows, userKept),
	} {
		rows, err := st.pool.Query(ctx, `
			select c.table_name::text from information_schema.columns c join information_schema.tables t using (table_schema, table_name)
			where c.table_schema = current_schema() and c.column_name = $1 and t.table_type = 'BASE TABLE' order by 1`, column)
		if err != nil {
			t.Fatal(err)
		}
		tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		for _, table := range tables {
			if !slices.Contains(known, table) {
				t.Errorf("a deletion does not know the %s of %s: add the table to a list in exit_postgres.go", column, table)
			}
		}
		for _, table := range known {
			if !slices.Contains(tables, table) {
				t.Errorf("%s has no %s", table, column)
			}
		}
	}
	// Other names refer to a person or a workspace too.
	rows, err := st.pool.Query(ctx, `
		select distinct c.conrelid::regclass::text || '.' || a.attname from pg_constraint c
		join pg_attribute a on a.attrelid = c.conrelid and a.attnum = any(c.conkey)
		where c.contype = 'f' and c.confrelid in ('users'::regclass, 'workspaces'::regclass) and a.attname not in ('user_id', 'workspace_id')`)
	if err != nil {
		t.Fatal(err)
	}
	others, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !slices.Equal(others, []string{"workspaces.personal_user_id"}) {
		t.Fatalf("other references = %v, %v", others, err)
	}
}

// An operator who removes the row of a member does not remove the builds of a team.
func TestPostgresTeamBuildsOutliveTheirMember(t *testing.T) {
	st := testStore(t)
	c := exitCase{t, st, context.Background()}
	alice, bob := c.user(1, "alice"), c.user(2, "bob")
	team := c.team(bob, "Acme")
	c.must(c.join(team, alice, RoleDeveloper))
	b := c.ended(team, alice)
	if _, err := st.pool.Exec(c.ctx, `delete from users where id = $1`, alice.ID); err != nil {
		t.Fatal(err)
	}
	got, err := st.BuildByID(c.ctx, team.ID, b.ID)
	if err != nil || got.UserID != 0 || got.CreatedBy != "alice" {
		t.Fatalf("build = %+v, %v", got, err)
	}
	if artifacts, err := st.BuildArtifacts(c.ctx, b.ID); err != nil || len(artifacts) != 1 {
		t.Fatalf("packages = %+v, %v", artifacts, err)
	}
}

// atOnce runs steps at the same moment and returns their errors.
func atOnce(steps ...func() error) []error {
	errs, start := make([]error, len(steps)), make(chan struct{})
	var wait sync.WaitGroup
	for i, step := range steps {
		wait.Go(func() {
			<-start
			errs[i] = step()
		})
	}
	close(start)
	wait.Wait()
	return errs
}

func TestPostgresDeletionRaces(t *testing.T) {
	st := testStore(t)
	c := exitCase{t, st, context.Background()}
	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		c.must(st.pool.QueryRow(c.ctx, query, args...).Scan(&n))
		return n
	}
	expected := func(name string, errs []error) {
		t.Helper()
		var needed *SoleOwnerError
		for i, err := range errs {
			if err != nil && !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrLastOwner) && !errors.As(err, &needed) {
				t.Fatalf("%s: step %d = %v", name, i, err)
			}
		}
	}
	for round := range 25 {
		base := int64(1000 + 10*round)
		alice, bob := c.user(base+1, "alice"), c.user(base+2, "bob")

		// Everything that writes to a workspace, while its owner deletes it.
		team := c.team(alice, "Acme")
		c.fill(team, alice)
		c.email(alice)
		running, err := c.build(team, alice, nil)
		c.must(err)
		invitation, err := st.Invite(c.ctx, Invitation{WorkspaceID: team.ID, GitHubID: bob.GitHubID, Login: "bob", Role: RoleOwner, InvitedBy: "alice", ExpiresAt: exitNow.Add(time.Hour)})
		c.must(err)
		errs := atOnce(
			func() error { return st.DeleteWorkspace(c.ctx, team.ID, alice.ID, exitNow) },
			func() error { _, err := st.AcceptInvitation(c.ctx, invitation.ID, bob, -1, exitNow); return err },
			func() error { _, err := c.build(team, alice, nil); return err },
			func() error { return c.secret(team) },
			func() error { return c.trigger(team, bob) },
			func() error { return c.repository(team) },
			func() error {
				_, err := st.CreateBuildHost(c.ctx, BuildHost{WorkspaceID: team.ID, Name: "late", OS: OSMacOS}, fmt.Sprintf("late-host-%d", team.ID), exitNow)
				return err
			},
			func() error { return st.DeleteWorkspaceRepository(c.ctx, team.ID, 101) },
			func() error {
				return st.SetSigningRules(c.ctx, team.ID, 101, []SigningRule{{RefKind: RefTag, Pattern: "v*"}})
			},
			func() error { _, _, err := st.FinishBuild(c.ctx, running.ID, BuildSucceeded, "", exitNow); return err },
			func() error { return st.SetSubscriptionPlan(c.ctx, team.ID, "team", false, nil) },
			func() error { _, err := c.refuse(team, fmt.Sprintf("push-%d", base)); return err },
			func() error { return c.notify(team, fmt.Sprintf("late-%d", base)) },
		)
		expected("workspace", errs)
		if errs[0] != nil {
			t.Fatalf("deletion = %v", errs[0])
		}
		if got := c.access(team); !slices.Equal(got, []int{0, 0, 0, 0, 0, 0, 0, 0}) {
			t.Fatalf("round %d: left at once: %v", round, got)
		}
		for _, table := range workspaceAccess {
			if n := count(`select count(*) from `+table+` where workspace_id = $1`, team.ID); n != 0 {
				t.Fatalf("round %d: a deleted workspace has %d rows in %s", round, n, table)
			}
		}

		// A person who joins or creates something, while the account goes.
		joined, member := c.team(bob, "Joined"), c.team(bob, "Member")
		c.must(c.join(member, alice, RoleAdmin))
		invitation, err = st.Invite(c.ctx, Invitation{WorkspaceID: joined.ID, GitHubID: alice.GitHubID, Login: "alice", Role: RoleDeveloper, InvitedBy: "bob", ExpiresAt: exitNow.Add(time.Hour)})
		c.must(err)
		errs = atOnce(
			func() error {
				_, err := st.DeleteAccount(c.ctx, AccountDeletion{UserID: alice.ID, PeriodStart: exitNow}, exitNow)
				return err
			},
			func() error { _, err := st.AcceptInvitation(c.ctx, invitation.ID, alice, -1, exitNow); return err },
			func() error { _, err := st.PersonalWorkspace(c.ctx, alice.ID); return err },
			func() error { _, err := st.CreateWorkspace(c.ctx, alice.ID, "Late", exitNow); return err },
			func() error {
				_, err := st.CreateSession(c.ctx, alice.ID, c.Name()+time.Duration(base).String(), exitNow.Add(time.Hour))
				return err
			},
			func() error { _, err := c.build(joined, alice, nil); return err },
			func() error { return c.trigger(joined, alice) },
			func() error { return st.SaveGitHubToken(c.ctx, alice.ID, []byte("late")) },
			func() error {
				_, err := st.CreateAPIToken(c.ctx, fmt.Sprintf("late-%d", base), c.apiToken(alice))
				return err
			},
			func() error { return st.SaveAPICode(c.ctx, fmt.Sprintf("late-%d", base), c.apiCode(alice), exitNow) },
			func() error {
				return st.SetPendingEmail(c.ctx, alice.ID, "late@example.com", "code", exitNow.Add(time.Hour))
			},
			func() error { return c.notify(member, fmt.Sprintf("member-%d", base)) },
		)
		expected("account", errs)
		if errs[0] == nil {
			for _, table := range userRows {
				if n := count(`select count(*) from `+table+` where user_id = $1`, alice.ID); n != 0 {
					t.Fatalf("round %d: a deleted account has %d rows in %s", round, n, table)
				}
			}
			if n := count(`select count(*) from workspaces where personal_user_id = $1`, alice.ID); n != 0 {
				t.Fatalf("round %d: a deleted account has a personal workspace", round)
			}
		} else if n := count(`select count(*) from workspaces w where deleted_at is null and name = 'Late' and exists (select 1 from workspace_members m where m.workspace_id = w.id and m.user_id = $1)`, alice.ID); n != 1 {
			t.Fatalf("round %d: the deletion failed without a reason: %v", round, errs[0])
		}

		// Two owners who go at the same moment: one of them has to stay.
		carol, dave := c.user(base+3, "carol"), c.user(base+4, "dave")
		pair := c.team(carol, "Pair")
		c.must(c.join(pair, dave, RoleOwner))
		errs = atOnce(
			func() error {
				_, err := st.DeleteAccount(c.ctx, AccountDeletion{UserID: carol.ID, PeriodStart: exitNow}, exitNow)
				return err
			},
			func() error { return st.RemoveMember(c.ctx, pair.ID, dave.ID) },
		)
		expected("owners", errs)
		if (errs[0] == nil) == (errs[1] == nil) {
			t.Fatalf("round %d: both owners or none left: %v", round, errs)
		}
		if n := count(`select count(*) from workspace_members where workspace_id = $1 and role = 'owner'`, pair.ID); n != 1 {
			t.Fatalf("round %d: the team has %d owners", round, n)
		}
	}
}

// A conversion and a free build that started at the same moment never give two allowances.
func TestPostgresConversionRace(t *testing.T) {
	st := testStore(t)
	c := exitCase{t, st, context.Background()}
	for round := range 25 {
		alice := c.user(int64(2000+round), "alice")
		personal, err := st.PersonalWorkspace(c.ctx, alice.ID)
		c.must(err)
		errs := atOnce(
			func() error {
				_, err := st.ConvertWorkspace(c.ctx, Conversion{WorkspaceID: personal.ID, UserID: alice.ID, Name: "Acme", PeriodStart: MonthStart(exitNow)})
				return err
			},
			func() error {
				_, err := c.build(personal, alice, &FreeAllowance{UserID: alice.ID, Key: "k"})
				return err
			},
		)
		if (errs[0] == nil) == (errs[1] == nil) {
			t.Fatalf("round %d: %v", round, errs)
		}
	}
}
