package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/blob"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/signing"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func (f *fakeGitHub) RevokeAuthorization(_ context.Context, token string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.revokeErr != nil {
		return f.revokeErr
	}
	f.revoked = append(f.revoked, token)
	return nil
}

func (b *buildHarness) must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// useClock makes the control plane read the harness's clock.
func (b *buildHarness) useClock() { b.app.now = func() time.Time { return b.clock } }

func (b *buildHarness) alice(t *testing.T) store.User {
	t.Helper()
	user, err := b.store.UserByLogin(context.Background(), "alice")
	b.must(t, err)
	return user
}

// team makes a team of alice and selects it.
func (b *buildHarness) team(t *testing.T, name, plan string) int64 {
	t.Helper()
	if got := b.send(t, "/workspaces", url.Values{"name": {name}}); got != http.StatusSeeOther {
		t.Fatalf("create = %d", got)
	}
	id := idOf(b.cookie(t, workspaceCookie))
	if plan != "" {
		b.must(t, b.store.SetWorkspacePlan(context.Background(), id, plan))
	}
	return id
}

// running starts a build of a workspace that its machine works on, with one package that is stored and one that is not. It returns the runner's session.
func (b *buildHarness) running(t *testing.T, workspaceID int64) (store.Build, string) {
	t.Helper()
	ctx := context.Background()
	b.workspaceID = workspaceID
	build := b.start(t)
	launch, session := b.machines.last(t).LaunchToken, strings.Repeat("s", 40)+apiID(build.ID)
	_, err := b.store.OfferBuild(ctx, hashToken(launch), hashToken(session))
	b.must(t, err)
	_, err = b.store.ClaimBuild(ctx, hashToken(launch), hashToken(session), b.app.now())
	b.must(t, err)
	b.must(t, b.store.AppendBuildLogs(ctx, build.ID, []string{"log line"}, 10))
	for _, name := range []string{"stored.zip", "late.zip"} {
		key := fmt.Sprintf("%d/%d/%s", workspaceID, build.ID, strings.TrimSuffix(name, ".zip"))
		artifact, err := b.store.ReserveBuildArtifact(ctx, store.BuildArtifact{
			BuildID: build.ID, Name: name, Size: 1, SHA256: strings.Repeat("0", 64), StorageKey: key, ExpiresAt: b.app.now().Add(uploadLife),
		}, store.ArtifactLimits{Bytes: 100, Files: 9})
		b.must(t, err)
		file := filepath.Join(t.TempDir(), "package")
		b.must(t, os.WriteFile(file, []byte("x"), 0o600))
		b.must(t, b.app.packages.Put(ctx, key, file, 1, ""))
		if name == "stored.zip" {
			b.must(t, b.store.CommitBuildArtifact(ctx, artifact.ID, b.app.now().AddDate(0, 0, 30)))
		}
	}
	build, err = b.store.BuildByID(ctx, workspaceID, build.ID)
	b.must(t, err)
	return build, session
}

// stored lists the folders of builds with packages.
func (b *buildHarness) stored(t *testing.T) []string {
	t.Helper()
	out := []string{}
	b.must(t, filepath.WalkDir(b.cfg.Builds.ArtifactDir, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			folder, _ := filepath.Rel(b.cfg.Builds.ArtifactDir, filepath.Dir(path))
			out = append(out, filepath.ToSlash(folder))
		}
		return err
	}))
	return slices.Compact(out)
}

// failingPackages is a bucket that refuses to delete.
type failingPackages struct {
	blob.Store
	err error
}

func (f *failingPackages) Delete(ctx context.Context, key string) error {
	if f.err != nil {
		return f.err
	}
	return f.Store.Delete(ctx, key)
}

func TestDeleteWorkspace(t *testing.T) {
	h, ctx := newBuildHarness(t, "", "starter"), context.Background()
	h.useClock()
	kept, _ := h.running(t, h.workspaceID)
	personal := h.workspaceID
	team := h.team(t, "Acme", "team")
	bob := h.asUser(t, "bob", 2)
	if got := h.send(t, "/workspace/invitations", url.Values{"login": {"bob"}, "role": {"admin"}}); got != http.StatusSeeOther {
		t.Fatalf("invite = %d", got)
	}
	invited, err := h.store.InvitationsFor(ctx, 2, h.clock)
	if err != nil || len(invited) != 1 {
		t.Fatalf("invitations = %+v, %v", invited, err)
	}
	if got := bob.send(t, "/invitations/"+apiID(invited[0].ID)+"/accept", nil); got != http.StatusSeeOther {
		t.Fatalf("join = %d", got)
	}
	if resp := h.postForm(t, "/builds/triggers", h.form(t, url.Values{"ref_kind": {"branch"}, "pattern": {"main"}})); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("add trigger = %d", resp.StatusCode)
	}
	ended, _ := h.running(t, team)
	h.app.endBuild(ctx, ended.ID, store.BuildSucceeded, "")
	open, session := h.running(t, team)
	_, err = h.store.SetBuildCredits(ctx, store.CreditEntry{WorkspaceID: team, Key: "gift", Credits: 300, CreatedAt: h.clock})
	h.must(t, err)

	if resp, _ := bob.get(t, "/workspace/delete"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("the page of an admin = %d", resp.StatusCode)
	}
	if got := bob.send(t, "/workspace/delete", url.Values{"workspace": {apiID(team)}, "name": {"Acme"}}); got != http.StatusForbidden {
		t.Fatalf("an admin deletes = %d", got)
	}
	_, page := h.get(t, "/workspace/delete")
	for _, want := range []string{"Type Acme to confirm", "300 prepaid credits are lost", "At once", "Within a few hours", "What stays"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	for _, name := range []string{"", "acme", "alice"} {
		if got := h.send(t, "/workspace/delete", url.Values{"workspace": {apiID(team)}, "name": {name}}); got != http.StatusBadRequest {
			t.Fatalf("%q = %d", name, got)
		}
	}
	if b, err := h.store.BuildByID(ctx, team, open.ID); err != nil || b.Status != store.BuildRunning {
		t.Fatalf("a refused deletion changed the build: %+v, %v", b, err)
	}

	if got := h.send(t, "/workspace/delete", url.Values{"workspace": {apiID(team)}, "name": {"Acme"}}); got != http.StatusSeeOther {
		t.Fatalf("delete = %d", got)
	}
	b, err := h.store.BuildByID(ctx, team, open.ID)
	if err != nil || b.Status != store.BuildCancelled || b.Reason != workspaceDeleted || !slices.Contains(h.machines.destroyed, open.RunnerID) {
		t.Fatalf("the running build = %+v, %v; destroyed %v", b, err, h.machines.destroyed)
	}
	for _, path := range []string{"/builds/" + apiID(open.ID), "/builds/" + apiID(ended.ID)} {
		for who, client := range map[string]*harness{"alice": h.harness, "bob": bob} {
			if resp, _ := client.get(t, path); resp.StatusCode != http.StatusNotFound {
				t.Errorf("%s of %s = %d", path, who, resp.StatusCode)
			}
		}
	}
	if _, page := h.get(t, "/workspace"); strings.Contains(page, "Acme") {
		t.Fatal("the workspace page still has the team")
	}
	// The machine, GitHub and an open page do not know it yet.
	if got := h.runnerPost(t, "/api/v1/builds/uploads", session, `{"name":"x.zip","size":1,"sha256":"`+strings.Repeat("0", 64)+`"}`); got < 400 {
		t.Fatalf("an upload after the deletion = %d", got)
	}
	launched := len(h.machines.launched)
	if resp, _ := h.postWebhook(t, "push", "late-push", pushOf("refs/heads/main", strings.Repeat("c", 40))); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("webhook = %d", resp.StatusCode)
	}
	if got := h.send(t, "/builds", url.Values{"workspace": {apiID(team)}, "repository": {"101"}, "ref": {"main"}, "target": {"linux_x64"}}); got != http.StatusNotFound {
		t.Fatalf("a build after the deletion = %d", got)
	}
	if len(h.machines.launched) != launched {
		t.Fatal("a deleted workspace started a build")
	}

	// A package goes first when nothing can still arrive, and its record stays until then.
	folder := func(b store.Build) string { return fmt.Sprintf("%d/%d", b.WorkspaceID, b.ID) }
	all := []string{folder(kept), folder(ended), folder(open)}
	slices.Sort(all)
	expect := func(when string, want ...string) {
		t.Helper()
		if got := h.stored(t); !slices.Equal(got, want) {
			t.Fatalf("%s: stored = %v, want %v", when, got, want)
		}
	}
	h.clock = h.clock.Add(50 * time.Minute)
	h.must(t, h.app.MaintainExits(ctx))
	expect("before the delay", all...)
	h.clock = h.clock.Add(11 * time.Minute)
	broken := &failingPackages{Store: h.app.packages, err: errors.New("the bucket is down")}
	h.app.UsePackageStore(broken)
	h.must(t, h.app.MaintainExits(ctx))
	expect("while the bucket is down", all...)
	if left, err := h.store.DeletedWorkspaces(ctx); err != nil || len(left) != 1 {
		t.Fatalf("finished while the bucket was down: %+v, %v", left, err)
	}
	broken.err = nil
	h.must(t, h.app.MaintainExits(ctx))
	expect("afterwards", folder(kept))
	if left, err := h.store.DeletedWorkspaces(ctx); err != nil || len(left) != 0 {
		t.Fatalf("left = %+v, %v", left, err)
	}
	if lines, _ := h.store.BuildLogsAfter(ctx, ended.ID, 0, 10); len(lines) != 0 {
		t.Fatalf("log = %+v", lines)
	}
	h.must(t, h.app.MaintainExits(ctx))
	if b, err := h.store.BuildByID(ctx, personal, kept.ID); err != nil || b.Status != store.BuildRunning {
		t.Fatalf("the build of the other workspace = %+v, %v", b, err)
	}
}

// A wrong record in a deleted workspace does not delete the package of another one.
func TestPurgeStaysInItsFolder(t *testing.T) {
	h, ctx := newBuildHarness(t, "", "starter"), context.Background()
	h.useClock()
	kept, _ := h.running(t, h.workspaceID)
	team := h.team(t, "Acme", "team")
	build := h.runningBare(t, team)
	_, err := h.store.ReserveBuildArtifact(ctx, store.BuildArtifact{
		BuildID: build.ID, Name: "x.zip", Size: 1, SHA256: strings.Repeat("0", 64), StorageKey: fmt.Sprintf("%d/%d/stored", kept.WorkspaceID, kept.ID), ExpiresAt: h.clock.Add(48 * time.Hour),
	}, store.ArtifactLimits{Bytes: 100, Files: 9})
	h.must(t, err)
	h.must(t, h.store.DeleteWorkspace(ctx, team, 0, h.clock))
	h.must(t, h.app.MaintainBuilds(ctx))
	if b, err := h.store.BuildByID(ctx, team, build.ID); err != nil || b.Status != store.BuildCancelled {
		t.Fatalf("maintenance left the build = %+v, %v", b, err)
	}
	h.clock = h.clock.Add(2 * time.Hour)
	h.must(t, h.app.MaintainExits(ctx))
	if got := h.stored(t); len(got) != 1 {
		t.Fatalf("stored = %v", got)
	}
	if left, err := h.store.DeletedWorkspaces(ctx); err != nil || len(left) != 1 {
		t.Fatalf("a wrong record was passed over: %+v, %v", left, err)
	}
}

// runningBare is running without packages.
func (b *buildHarness) runningBare(t *testing.T, workspaceID int64) store.Build {
	t.Helper()
	ctx := context.Background()
	b.workspaceID = workspaceID
	build := b.start(t)
	launch := hashToken(b.machines.last(t).LaunchToken)
	_, err := b.store.OfferBuild(ctx, launch, "session")
	b.must(t, err)
	_, err = b.store.ClaimBuild(ctx, launch, "session", b.app.now())
	b.must(t, err)
	return build
}

func TestSubscriptionBlocksDeletion(t *testing.T) {
	h, fake := newStripeHarness(t, false)
	ctx := context.Background()
	team := h.team(t, "Acme", "")
	h.must(t, h.store.SetStripeCustomer(ctx, team, "cus_1", false))
	remove := func() (int, string) {
		t.Helper()
		resp, page := h.postFormBody(t, "/workspace/delete", url.Values{"csrf": {h.cookie(t, csrfCookie)}, "workspace": {apiID(team)}, "name": {"Acme"}})
		return resp.StatusCode, page
	}
	// Stripe knows it before the control plane does.
	fake.subscriptions = subscription("active", "price_team", 0)
	if got, page := remove(); got != http.StatusConflict || !strings.Contains(page, "Cancel it under Manage subscription") || !strings.Contains(page, `>Open billing</a>`) {
		t.Fatalf("with a subscription = %d", got)
	}
	h.stripeEvent(t, "customer.subscription.created", `{"id":"sub_1","customer":"cus_1"}`, "whsec", false)
	fake.subscriptions = subscription("active", "price_team", time.Date(2027, 1, 20, 0, 0, 0, 0, time.UTC).Unix())
	h.stripeEvent(t, "customer.subscription.updated", `{"id":"sub_1","customer":"cus_1"}`, "whsec", false)
	if got, page := remove(); got != http.StatusConflict || !strings.Contains(page, "runs until 2027-01-20") {
		t.Fatalf("with a cancelled subscription = %d", got)
	}
	fake.subscriptions = ""
	h.stripeEvent(t, "customer.subscription.deleted", `{"id":"sub_1","customer":"cus_1"}`, "whsec", false)
	fake.sessions = []string{"cs_open"}
	if got, _ := remove(); got != http.StatusSeeOther {
		t.Fatalf("after the subscription = %d", got)
	}
	h.must(t, h.app.MaintainExits(ctx))
	if !slices.Equal(fake.expired, []string{"cs_open"}) || len(fake.cancelled) != 0 {
		t.Fatalf("expired %v, cancelled %v", fake.expired, fake.cancelled)
	}

	// Checkouts that were paid at that moment.
	fake.subscriptions = subscription("active", "price_team", 0)
	if got := h.stripeEvent(t, "checkout.session.completed", `{"id":"cs_plan","customer":"cus_1"}`, "whsec", false); got != http.StatusNoContent {
		t.Fatalf("a late plan = %d", got)
	}
	if !slices.Equal(fake.cancelled, []string{"sub_1"}) {
		t.Fatalf("cancelled = %v", fake.cancelled)
	}
	fake.paid, fake.quantity, fake.price = "paid", 2, "price_credits"
	for range 2 {
		if got := h.stripeEvent(t, "checkout.session.completed", `{"id":"cs_credits","customer":"cus_1"}`, "whsec", false); got != http.StatusNoContent {
			t.Fatalf("late credits = %d", got)
		}
	}
	fake.dispute = "needs_response"
	if got := h.stripeEvent(t, "charge.dispute.created", `{"id":"dp_1","customer":"cus_1","payment_intent":"pi_1"}`, "whsec", false); got != http.StatusNoContent {
		t.Fatalf("a late dispute = %d", got)
	}
	h.app.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	h.must(t, h.app.MaintainExits(ctx))
	gone, err := h.store.WorkspaceByStripeCustomer(ctx, "cus_1")
	if err != nil || gone.ID != team || gone.DeletedAt == nil || gone.Name != "" || gone.Plan != "" {
		t.Fatalf("what stays = %+v, %v", gone, err)
	}
	entries, err := h.store.BuildCreditEntries(ctx, team, 10)
	if err != nil || len(entries) != 2 || entries[0].Credits+entries[1].Credits != 0 || entries[0].Description+entries[1].Description != "" {
		t.Fatalf("ledger = %+v, %v", entries, err)
	}
}

func TestDeleteAccount(t *testing.T) {
	h, ctx := newBuildHarness(t, "", ""), context.Background()
	h.useClock()
	h.github.repos["alice-token"][10][0].Private = false
	h.get(t, "/builds")
	user := h.alice(t)
	h.must(t, h.app.syncRepositories(ctx, user.ID, "alice-token"))
	mine := h.start(t)
	team := h.team(t, "Acme", "team")
	h.workspaceID = team
	inTeam := h.start(t)
	h.app.endBuild(ctx, inTeam.ID, store.BuildSucceeded, "")

	remove := func(login string) (int, string) {
		t.Helper()
		resp, page := h.postFormBody(t, "/account/delete", url.Values{"csrf": {h.cookie(t, csrfCookie)}, "login": {login}})
		return resp.StatusCode, page
	}
	if got, page := remove("bob"); got != http.StatusBadRequest || !strings.Contains(page, "Nothing was deleted") {
		t.Fatalf("a wrong login = %d", got)
	}
	if _, page := h.get(t, "/account"); !strings.Contains(page, "no other owner") || strings.Contains(page, "to confirm") {
		t.Fatal("the page does not say what to do first")
	}
	got, page := remove("alice")
	if got != http.StatusConflict || !strings.Contains(page, "only owner of Acme") {
		t.Fatalf("an only owner = %d", got)
	}
	bob, err := h.store.UpsertUser(ctx, 2, "bob", "", "")
	h.must(t, err)
	sent, err := h.store.Invite(ctx, store.Invitation{WorkspaceID: team, GitHubID: 2, Login: "bob", Role: store.RoleOwner, InvitedBy: "alice", ExpiresAt: h.clock.Add(time.Hour)})
	h.must(t, err)
	_, err = h.store.AcceptInvitation(ctx, sent.ID, bob, -1, h.clock)
	h.must(t, err)
	if _, page := h.get(t, "/account"); !strings.Contains(page, "Type alice to confirm") || !strings.Contains(page, ">1 January 2027</time>") || !strings.Contains(page, "until you uninstall it on GitHub") {
		t.Fatal("the page does not say what happens")
	}

	h.github.revokeErr = errors.New("outage")
	if got, page = remove("Alice"); got != http.StatusOK || !strings.Contains(page, "https://github.com/settings/installations") {
		t.Fatalf("delete = %d", got)
	}
	if resp, _ := h.get(t, "/builds"); resp.Header.Get("Location") != "/login" {
		t.Fatalf("still signed in: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if b, err := h.store.BuildByID(ctx, mine.WorkspaceID, mine.ID); err != nil || b.Status != store.BuildCancelled {
		t.Fatalf("the open build = %+v, %v", b, err)
	}
	if b, err := h.store.BuildByID(ctx, team, inTeam.ID); err != nil || b.Status != store.BuildSucceeded || b.CreatedBy != "alice" {
		t.Fatalf("the build of the team = %+v, %v", b, err)
	}
	if events, _ := h.store.WorkspaceEvents(ctx, team, 0, 1); len(events) != 1 || events[0].Action != "account_deleted" {
		t.Fatalf("audit log of the team = %+v", events)
	}
	h.must(t, h.app.MaintainExits(ctx))
	if accounts, err := h.store.DeletedAccounts(ctx); err != nil || len(accounts) != 1 {
		t.Fatalf("the authorization was forgotten before it ended: %+v, %v", accounts, err)
	}
	h.github.revokeErr = nil
	h.must(t, h.app.MaintainExits(ctx))
	// The authorization is gone at once, and the account is looked at again when no request from before can run any more.
	if _, err := h.store.GitHubToken(ctx, user.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("token = %v", err)
	}
	if accounts, _ := h.store.DeletedAccounts(ctx); len(accounts) != 1 {
		t.Fatalf("finished too early: %+v", accounts)
	}
	back := h.clock
	h.clock = h.clock.Add(purgeDelay)
	h.must(t, h.app.MaintainExits(ctx))
	h.clock = back
	if accounts, _ := h.store.DeletedAccounts(ctx); len(accounts) != 0 || !slices.Equal(h.github.revoked, []string{"alice-token"}) {
		t.Fatalf("left %+v, revoked %v", accounts, h.github.revoked)
	}

	// Coming back makes a new account, without new free builds in the same month.
	h.login(t, "alice-code")
	h.get(t, "/builds")
	if again := h.alice(t); again.ID == user.ID {
		t.Fatal("the deleted account came back")
	}
	if resp := h.postForm(t, "/builds", h.form(t, nil)); resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("a second free allowance = %d", resp.StatusCode)
	}
	h.clock = time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	h.must(t, h.app.MaintainExits(ctx))
	if resp := h.postForm(t, "/builds", h.form(t, nil)); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("a free build in the next month = %d", resp.StatusCode)
	}
}

func TestDeleteAccountThroughTheAPI(t *testing.T) {
	h, ctx := newSignInHarness(t), t.Context()
	reader, phone := h.signInApp(t, "Reader", cloudapi.ScopeRead), h.signInApp(t, "Phone")
	wantCode(t, "without the account scope", h.api(reader.Token).DeleteMe(ctx), cloudapi.CodeForbiddenScope)
	team := h.team(t, "Acme", "")
	err := h.api(phone.Token).DeleteMe(ctx)
	wantCode(t, "an only owner", err, cloudapi.CodeLastOwner)
	if refused, ok := errors.AsType[*cloudapi.Error](err); !ok || !strings.Contains(string(refused.Details), `"`+apiID(team)+`"`) {
		t.Fatalf("the details do not name the team: %+v", err)
	}
	h.must(t, h.store.DeleteWorkspace(ctx, team, 0, h.clock))
	h.must(t, h.api(phone.Token).DeleteMe(ctx))
	for name, token := range map[string]cloudapi.Token{"the phone": phone, "the reader": reader} {
		_, err := h.api(token.Token).Me(ctx)
		wantCode(t, name+" afterwards", err, cloudapi.CodeUnauthenticated)
	}
	if resp, _ := h.get(t, "/builds"); resp.Header.Get("Location") != "/login" {
		t.Fatalf("the browser is still signed in: %d", resp.StatusCode)
	}
}

func TestDeletionAndTheOutbox(t *testing.T) {
	h, ctx := pushHarness(t), context.Background()
	mailer := mailHarness(t, h)
	charged, _ := h.running(t, h.workspaceID)
	h.app.endBuild(ctx, charged.ID, store.BuildSucceeded, "")
	if ids, err := h.store.ChargedWorkspaces(ctx, h.clock.Add(-time.Hour)); err != nil || !slices.Equal(ids, []int64{h.workspaceID}) {
		t.Fatalf("charged = %v, %v", ids, err)
	}
	h.push(t, "before")
	h.app.workOutbox(ctx)
	h.must(t, h.app.queuePaymentMessage(ctx, store.Workspace{ID: h.workspaceID}, plans.Plan{}))
	h.github.statuses = nil
	h.must(t, h.store.SetWorkspacePlan(ctx, h.workspaceID, ""))
	if got := h.send(t, "/account/delete", url.Values{"login": {"alice"}}); got != http.StatusOK {
		t.Fatalf("delete = %d", got)
	}
	// A workspace that is gone holds nothing back, and GitHub hears that its build was stopped.
	h.must(t, h.app.queueNotifications(ctx))
	if got := h.push(t, "after"); got != http.StatusAccepted {
		t.Fatalf("a push after the deletion = %d", got)
	}
	h.app.workOutbox(ctx)
	if want := []string{"acme/one@c nsgo-cloud/linux_x64 error"}; !slices.Equal(h.github.statuses, want) {
		t.Fatalf("statuses = %q", h.github.statuses)
	}
	if sent := mailer.take(); len(sent) != 0 {
		t.Fatalf("mail to a deleted account: %q", sent)
	}
	if refused := h.refused(t); len(refused) != 0 {
		t.Fatalf("refused pushes = %+v", refused)
	}
}

// GitHub can refuse for good. The token does not stay forever then.
func TestDeletedAccountForgetsItsToken(t *testing.T) {
	for name, tc := range map[string]struct {
		err   error
		after time.Duration
		left  int
	}{
		"outage":           {errors.New("outage"), 24 * time.Hour, 1},
		"outage of a week": {errors.New("outage"), 8 * 24 * time.Hour, 0},
		"no authorization": {githubclient.ErrUnauthorized, time.Hour, 0},
	} {
		h, ctx := newBuildHarness(t, "", ""), context.Background()
		h.useClock()
		h.github.revokeErr = tc.err
		h.must(t, h.app.deleteAccount(ctx, h.alice(t), "alice"))
		h.clock = h.clock.Add(tc.after)
		h.must(t, h.app.MaintainExits(ctx))
		if accounts, err := h.store.DeletedAccounts(ctx); err != nil || len(accounts) != tc.left {
			t.Errorf("%s: left = %+v, %v", name, accounts, err)
		}
	}
}

func TestConvertWorkspace(t *testing.T) {
	h, ctx := newBuildHarness(t, "", ""), context.Background()
	h.useClock()
	h.github.repos["alice-token"][10][0].Private = false
	user := h.alice(t)
	h.must(t, h.app.syncRepositories(ctx, user.ID, "alice-token"))
	personal := h.workspaceID
	h.app.endBuild(ctx, h.start(t).ID, store.BuildSucceeded, "")
	convert := func(name string) int {
		return h.send(t, "/workspace/convert", url.Values{"workspace": {apiID(personal)}, "name": {name}})
	}
	if got := convert("Acme"); got != http.StatusPaymentRequired {
		t.Fatalf("after free builds = %d", got)
	}
	h.must(t, h.store.SetWorkspacePlan(ctx, personal, "starter"))
	if resp := h.postForm(t, "/builds/secrets", h.form(t, url.Values{"kind": {"env"}, "name": {"NSGO_CERTIFICATE_PASSWORD"}, "value": {"hunter2"}})); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save secret = %d", resp.StatusCode)
	}
	h.allowSigning(t, "main", "")
	if got := convert("<b>"); got != http.StatusBadRequest {
		t.Fatalf("a bad name = %d", got)
	}
	h.must(t, h.store.SuspendWorkspace(ctx, personal, "Unusual activity."))
	if got := convert("Acme"); got != http.StatusForbidden {
		t.Fatalf("a suspended workspace = %d", got)
	}
	h.must(t, h.store.SuspendWorkspace(ctx, personal, ""))
	if got := convert("Acme"); got != http.StatusSeeOther {
		t.Fatalf("convert = %d", got)
	}
	if got := convert("Acme"); got != http.StatusConflict {
		t.Fatalf("convert again = %d", got)
	}
	team, err := h.store.WorkspaceByID(ctx, personal)
	if err != nil || team.Personal() || team.Name != "Acme" || team.Plan != "starter" {
		t.Fatalf("team = %+v, %v", team, err)
	}

	// The build of the team signs with the credential that the personal workspace saved.
	build := h.start(t)
	if build.WorkspaceID != personal {
		t.Fatalf("the team is not selected: %+v", build)
	}
	spec, _, err := h.app.buildSpec(ctx, build)
	if err != nil || len(spec.Secrets) != 1 || string(spec.Secrets[0].Value) != "hunter2" {
		t.Fatalf("spec has %d secrets, %v", len(spec.Secrets), err)
	}

	// The new personal workspace is empty and has no free builds until the next month.
	fresh, err := h.store.PersonalWorkspace(ctx, user.ID)
	if err != nil || fresh.ID == personal {
		t.Fatalf("personal workspace = %+v, %v", fresh, err)
	}
	form := h.form(t, url.Values{"workspace": {apiID(fresh.ID)}})
	if resp := h.postForm(t, "/builds", form); resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("a second free allowance = %d", resp.StatusCode)
	}
	h.clock = h.clock.AddDate(0, 1, 0)
	if resp := h.postForm(t, "/builds", form); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("a free build in the next month = %d", resp.StatusCode)
	}
}

func TestExportWorkspace(t *testing.T) {
	h, ctx := newBuildHarness(t, "", "starter"), context.Background()
	h.useClock()
	if resp := h.postForm(t, "/builds/secrets", h.form(t, url.Values{"kind": {"env"}, "name": {"NSGO_CERTIFICATE_PASSWORD"}, "value": {"hunter2"}})); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save secret = %d", resp.StatusCode)
	}
	secrets, err := h.store.BuildSecrets(ctx, h.workspaceID, 101)
	h.must(t, err)
	if _, err := h.store.SetBuildSecretScope(ctx, h.workspaceID, secrets[0].ID, signing.Scope{Systems: []string{"windows"}, Packages: "direct"}); err != nil {
		t.Fatal(err)
	}
	h.allowSigning(t, "main", "")
	h.must(t, h.store.AllowSourceRepository(ctx, store.SourceRepository{WorkspaceID: h.workspaceID, RepositoryGitHubID: 101, GitHubID: 102, FullName: "acme/lib", UserID: 1}, 1))
	build, _ := h.running(t, h.workspaceID)
	resp, body := h.get(t, "/workspace/export")
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") || strings.Contains(body, "hunter2") {
		t.Fatalf("export = %d %v", resp.StatusCode, resp.Header)
	}
	var export workspaceExport
	h.must(t, json.Unmarshal([]byte(body), &export))
	if len(export.Members) != 1 || len(export.Repositories) != 1 || len(export.SigningRefs) != 1 || len(export.Sources) != 1 || export.Sources[0].FullName != "acme/lib" || export.Sources[0].AllowedBy != "alice" || len(export.Secrets) != 1 || export.Secrets[0].Name != "NSGO_CERTIFICATE_PASSWORD" ||
		!slices.Equal(export.Secrets[0].Systems, []string{"windows"}) || export.Secrets[0].Packages != "direct" || len(export.Builds) != 1 || export.Builds[0].ID != apiID(build.ID) || len(export.Builds[0].Packages) != 1 || len(export.AuditLog) == 0 {
		t.Fatalf("export = %s", body)
	}
	if events, _ := h.store.WorkspaceEvents(ctx, h.workspaceID, 0, 1); len(events) != 1 || events[0].Action != "workspace_exported" {
		t.Fatalf("audit log = %+v", events)
	}
}

func withTerms(cfg *config.Config) {
	cfg.Support = testSupport
	cfg.Builds.TermsVersion = "2027-01"
}

func TestTermsAtSignIn(t *testing.T) {
	h, ctx := closedHarness(t, withTerms), context.Background()
	alice, resp, _ := h.signIn(t, "alice", 1)
	if resp.Header.Get("Location") != "/terms" {
		t.Fatalf("the first sign-in leads to %q", resp.Header.Get("Location"))
	}
	_, page := alice.get(t, "/terms")
	for _, want := range []string{testSupport.TermsURL, testSupport.PrivacyURL, `name="accept"`, `value="2027-01"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	for _, path := range []string{"/builds", "/devices", "/repositories"} {
		if resp, _ := alice.get(t, path); resp.Header.Get("Location") != "/terms" {
			t.Errorf("%s before the terms = %d %q", path, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	if got := alice.send(t, "/workspaces", url.Values{"name": {"Acme"}}); got != http.StatusForbidden {
		t.Fatalf("a form before the terms = %d", got)
	}
	// Leaving needs no agreement.
	if resp, _ := alice.get(t, "/account"); resp.StatusCode != http.StatusOK {
		t.Fatalf("/account = %d", resp.StatusCode)
	}
	for name, form := range map[string]url.Values{
		"no answer":       {"version": {"2027-01"}},
		"another version": {"version": {"2026-01"}, "accept": {"yes"}},
	} {
		if got := alice.send(t, "/terms", form); got != http.StatusForbidden {
			t.Errorf("%s = %d", name, got)
		}
	}
	accept := func(version string) {
		t.Helper()
		if got := alice.send(t, "/terms", url.Values{"version": {version}, "accept": {"yes"}}); got != http.StatusSeeOther {
			t.Fatalf("accept = %d", got)
		}
		if resp, _ := alice.get(t, "/builds"); resp.StatusCode != http.StatusOK {
			t.Fatalf("/builds after the terms = %d", resp.StatusCode)
		}
	}
	// An app that waits for the sign-in comes back after the terms.
	path := signInPath(cloudapi.NewAuthorization(cloudapi.ClientApp, "Phone", cloudapi.AppScopes), cloudapi.AppRedirect)
	if resp, _ := alice.get(t, path); resp.Header.Get("Location") != "/terms" {
		t.Fatalf("an app before the terms = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	resp = alice.postForm(t, "/terms", url.Values{"csrf": {alice.cookie(t, csrfCookie)}, "version": {"2027-01"}, "accept": {"yes"}})
	if location := resp.Header.Get("Location"); !strings.HasPrefix(location, cloudapi.AuthorizePath+"?") {
		t.Fatalf("the terms lead the app to %q", location)
	}
	if resp, _ := alice.get(t, resp.Header.Get("Location")); resp.StatusCode != http.StatusOK {
		t.Fatalf("the consent page after the terms = %d", resp.StatusCode)
	}
	if _, resp, _ := h.signIn(t, "alice", 1); resp.Header.Get("Location") != "/builds" {
		t.Fatalf("the next sign-in leads to %q", resp.Header.Get("Location"))
	}
	if got := alice.send(t, "/workspaces", url.Values{"name": {"Acme"}}); got != http.StatusSeeOther {
		t.Fatalf("a team after the terms = %d", got)
	}
	user, err := h.store.UserByLogin(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	h.app.cfg.Builds.TermsVersion = "2027-02"
	if resp, _ := alice.get(t, "/builds"); resp.Header.Get("Location") != "/terms" {
		t.Fatal("a new version was not asked for")
	}
	if _, page := alice.get(t, "/terms"); !strings.Contains(page, "The terms have changed") {
		t.Fatal("the page does not say that the terms changed")
	}
	// A person who does not agree can take the data along, hand a team over or delete it, but not go on.
	if got := alice.send(t, "/workspaces", url.Values{"name": {"More"}}); got != http.StatusForbidden {
		t.Fatalf("a new team without the new terms = %d", got)
	}
	for _, path := range []string{"/workspace", "/billing", "/workspace/export", "/workspace/delete"} {
		if resp, _ := alice.get(t, path); resp.StatusCode != http.StatusOK {
			t.Errorf("%s without the new terms = %d %q", path, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	selected := alice.cookie(t, workspaceCookie)
	if got := alice.send(t, "/workspace/members/"+apiID(user.ID)+"/role", url.Values{"workspace": {selected}, "role": {"owner"}}); got != http.StatusSeeOther {
		t.Fatalf("a role without the new terms = %d", got)
	}
	if got := alice.send(t, "/workspace/delete", url.Values{"workspace": {selected}, "name": {"Acme"}}); got != http.StatusSeeOther {
		t.Fatalf("a deletion without the new terms = %d", got)
	}
	accept("2027-02")
	accepted, err := h.store.TermsAcceptances(ctx, user.ID)
	if err != nil || len(accepted) != 2 || accepted[0].Version != "2027-02" || accepted[1].Version != "2027-01" || accepted[1].Place != store.TermsAtSignIn || accepted[1].AcceptedAt.IsZero() {
		t.Fatalf("accepted = %+v, %v", accepted, err)
	}
}

func TestTermsAtCheckout(t *testing.T) {
	h, fake := newStripeHarness(t, false)
	ctx := context.Background()
	h.app.cfg.Support, h.app.cfg.Builds.TermsVersion = testSupport, "2"
	user := h.alice(t)
	h.must(t, h.store.AcceptTerms(ctx, store.TermsAcceptance{UserID: user.ID, Version: "2", Place: store.TermsAtSignIn, AcceptedAt: time.Now()}))
	if _, page := h.get(t, "/billing"); strings.Count(page, `name="terms_version" value="2"`) != 1 {
		t.Fatal("the plans do not ask for the terms")
	}
	buy := func(path string, form url.Values) int {
		t.Helper()
		return h.postForm(t, path, h.form(t, form)).StatusCode
	}
	if got := buy("/billing/plan", url.Values{"plan": {"starter"}}); got != http.StatusForbidden {
		t.Fatalf("a plan without the terms = %d", got)
	}
	if got := buy("/billing/plan", url.Values{"plan": {"starter"}, "accept": {"yes"}, "terms_version": {"1"}}); got != http.StatusForbidden {
		t.Fatalf("a plan with old terms = %d", got)
	}
	if len(fake.checkouts) != 0 {
		t.Fatal("a checkout opened without the terms")
	}
	if got := buy("/billing/plan", url.Values{"plan": {"starter"}, "accept": {"yes"}, "terms_version": {"2"}}); got != http.StatusSeeOther {
		t.Fatalf("a plan = %d", got)
	}
	h.must(t, h.store.SetWorkspacePlan(ctx, h.workspaceID, "starter"))
	if got := buy("/billing/credits", url.Values{"packs": {"1"}}); got != http.StatusForbidden {
		t.Fatalf("credits without the terms = %d", got)
	}
	if got := buy("/billing/credits", url.Values{"packs": {"1"}, "accept": {"yes"}, "terms_version": {"2"}}); got != http.StatusSeeOther {
		t.Fatalf("credits = %d", got)
	}
	accepted, err := h.store.TermsAcceptances(ctx, user.ID)
	if err != nil || len(accepted) != 3 || accepted[0].Place != store.TermsAtCheckout || accepted[0].WorkspaceID != h.workspaceID || accepted[1].WorkspaceID != h.workspaceID {
		t.Fatalf("accepted = %+v, %v", accepted, err)
	}
	if _, page := h.get(t, "/account"); !strings.Contains(page, "Checkout of workspace "+apiID(h.workspaceID)) {
		t.Fatal("the account page does not show the acceptance")
	}
	// Someone who does not accept new terms can still end the subscription.
	h.app.cfg.Builds.TermsVersion = "3"
	if got := buy("/billing/manage", nil); got != http.StatusSeeOther {
		t.Fatalf("manage without the new terms = %d", got)
	}
}

// The runner service has no builds, so nothing of this exists there.
func TestRunnerServiceAsksForNothing(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		singleUser(t, gh)
		cfg.Support = testSupport
	})
	h.login(t, "alice-code")
	for _, path := range []string{"/terms", "/account", "/workspace/delete", "/workspace/export"} {
		if resp, _ := h.get(t, path); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s = %d", path, resp.StatusCode)
		}
	}
	for _, path := range []string{"/dashboard", "/repositories", "/runners"} {
		if resp, page := h.get(t, path); resp.StatusCode != http.StatusOK || strings.Contains(page, `href="/account"`) || strings.Contains(page, `name="accept"`) {
			t.Errorf("%s = %d", path, resp.StatusCode)
		}
	}
}

// Who does not agree can leave from the page itself, which stands alone because the console is closed to them.
func TestTermsPageLetsPeopleLeave(t *testing.T) {
	h := closedHarness(t, withTerms)
	alice, _, _ := h.signIn(t, "alice", 1)
	_, page := alice.get(t, "/terms")
	if strings.Contains(page, `class="nav"`) || strings.Contains(page, `href="/builds/new"`) || !strings.Contains(page, `method="post" action="/logout"`) {
		t.Error("the page has the side bar or no way out")
	}
	if got := alice.send(t, "/logout", nil); got != http.StatusFound {
		t.Fatalf("sign out before the terms = %d", got)
	}
	if resp, _ := alice.get(t, "/terms"); resp.StatusCode == http.StatusOK {
		t.Error("still signed in")
	}
}
