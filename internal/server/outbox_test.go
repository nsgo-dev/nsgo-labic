package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/secretbox"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

var pushedCommit = strings.Repeat("c", 40)

// pushHarness has a trigger for the main branch, and a clock that only the test moves.
func pushHarness(t *testing.T) *buildHarness {
	t.Helper()
	h := buildHarnessWith(t, "", "starter", func(b *config.Builds) { b.CommitStatus = true })
	h.app.now = func() time.Time { return h.clock }
	h.trigger(t, "main")
	return h
}

func (b *buildHarness) trigger(t *testing.T, branch string) {
	t.Helper()
	if resp := b.postForm(t, "/builds/triggers", b.form(t, url.Values{"ref_kind": {"branch"}, "pattern": {branch}})); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("add trigger = %d", resp.StatusCode)
	}
}

func (b *buildHarness) push(t *testing.T, delivery string) int {
	t.Helper()
	resp, _ := b.postWebhook(t, "push", delivery, pushOf("refs/heads/main", pushedCommit))
	return resp.StatusCode
}

func (b *buildHarness) count(t *testing.T) int {
	t.Helper()
	builds, err := b.store.BuildsByWorkspace(context.Background(), b.workspaceID, store.BuildFilter{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	return len(builds)
}

func (b *buildHarness) refused(t *testing.T) []store.RefusedPush {
	t.Helper()
	refused, err := b.store.RefusedPushes(context.Background(), b.workspaceID, 50)
	if err != nil {
		t.Fatal(err)
	}
	return refused
}

// another returns a second server on the same database, as after a restart or during an update.
func (b *buildHarness) another(t *testing.T) *Server {
	t.Helper()
	box, err := secretbox.New([]byte(strings.Repeat("s", 32)))
	if err != nil {
		t.Fatal(err)
	}
	app, err := New(b.cfg, b.store, b.github, b.gcp, box)
	if err != nil {
		t.Fatal(err)
	}
	app.UseBuilds(b.machines, secretbox.NewVault(box, nil))
	app.now, app.background = b.app.now, b.app.background
	return app
}

func TestPushSurvivesACrash(t *testing.T) {
	h, ctx := pushHarness(t), context.Background()
	inline := h.app.background
	h.app.background = func(func()) {} // The process stops right after its answer.
	if got := h.push(t, "d1"); got != http.StatusAccepted || h.count(t) != 0 {
		t.Fatalf("push = %d with %d builds", got, h.count(t))
	}
	h.app.background = inline
	h.another(t).workOutbox(ctx)
	if h.count(t) != 1 {
		t.Fatalf("a push started %d builds after a restart", h.count(t))
	}
	if build := h.latest(t); !build.OnPush || build.CommitSHA != pushedCommit || build.CreatedBy != "alice" {
		t.Fatalf("build = %+v", build)
	}
	if len(h.machines.launched) != 1 || !slices.Equal(h.github.statuses, []string{"acme/one@c nsgo-cloud/linux_x64 pending"}) {
		t.Fatalf("launched = %d, statuses = %q", len(h.machines.launched), h.github.statuses)
	}
	h.push(t, "d1")
	h.clock = h.clock.Add(time.Hour)
	h.app.workOutbox(ctx)
	h.another(t).workOutbox(ctx)
	if h.count(t) != 1 {
		t.Fatalf("one delivery started %d builds", h.count(t))
	}
}

func TestPushContinuesAfterItsFirstTrigger(t *testing.T) {
	h, ctx := pushHarness(t), context.Background()
	h.trigger(t, "m*")
	h.app.background = func(func()) {}
	h.push(t, "d1")
	push, err := h.store.ClaimPush(ctx, h.clock, h.clock.Add(pushLease))
	if err != nil {
		t.Fatal(err)
	}
	triggers, _ := h.store.BuildTriggers(ctx, h.workspaceID)
	if err := h.app.runTrigger(ctx, triggers[0], push); err != nil {
		t.Fatal(err)
	}
	// The process stopped here. Its claim covers the push for a while.
	h.app.workOutbox(ctx)
	if h.count(t) != 1 {
		t.Fatalf("two workers had one push: %d builds", h.count(t))
	}
	h.clock = h.clock.Add(pushLease)
	h.another(t).workOutbox(ctx)
	if h.count(t) != 2 || len(h.refused(t)) != 0 {
		t.Fatalf("two triggers started %d builds, refused %+v", h.count(t), h.refused(t))
	}
}

// pushlessStore cannot record pushes.
type pushlessStore struct {
	store.Store
	down bool
}

func (b *pushlessStore) InsertPush(ctx context.Context, push store.PushEvent) (bool, error) {
	if b.down {
		return false, errors.New("no connection")
	}
	return b.Store.InsertPush(ctx, push)
}

func TestUnrecordedPushIsNotAccepted(t *testing.T) {
	h := pushHarness(t)
	pushless := &pushlessStore{Store: h.store, down: true}
	h.app.store = pushless
	if got := h.push(t, "d1"); got != http.StatusInternalServerError {
		t.Fatalf("push = %d", got)
	}
	pushless.down = false
	if got := h.push(t, "d1"); got != http.StatusAccepted || h.count(t) != 1 {
		t.Fatalf("push again = %d with %d builds", got, h.count(t))
	}
}

func TestPushWaitsForGitHub(t *testing.T) {
	h, ctx := pushHarness(t), context.Background()
	h.github.accessErr = errors.New("502 Bad Gateway")
	h.push(t, "d1")
	h.app.workOutbox(ctx)
	if h.count(t) != 0 || len(h.refused(t)) != 0 {
		t.Fatalf("%d builds, refused %+v", h.count(t), h.refused(t))
	}
	h.github.accessErr = nil
	h.app.workOutbox(ctx)
	if h.count(t) != 0 {
		t.Fatal("the second try came at once")
	}
	h.clock = h.clock.Add(5 * time.Minute)
	h.app.workOutbox(ctx)
	if h.count(t) != 1 {
		t.Fatalf("%d builds after GitHub came back", h.count(t))
	}

	// Nobody expects a build of a push from yesterday.
	h.github.accessErr = errors.New("502 Bad Gateway")
	h.push(t, "d2")
	h.clock = h.clock.Add(pushWindow + time.Minute)
	h.app.workOutbox(ctx)
	h.github.accessErr = nil
	h.clock = h.clock.Add(time.Hour)
	h.app.workOutbox(ctx)
	if refused := h.refused(t); h.count(t) != 1 || len(refused) != 1 || refused[0].Code != cloudapi.CodeGitHubUnconfirmed {
		t.Fatalf("%d builds, refused %+v", h.count(t), refused)
	}
}

func TestWaitingPushIgnoresNewTriggers(t *testing.T) {
	h, ctx := pushHarness(t), context.Background()
	h.github.accessErr = errors.New("502 Bad Gateway")
	h.push(t, "d1")
	h.github.accessErr = nil
	h.clock = h.clock.Add(5 * time.Minute)
	h.trigger(t, "m*")
	h.app.workOutbox(ctx)
	if h.count(t) != 1 {
		t.Fatalf("%d builds of a push from before the second trigger", h.count(t))
	}
}

func TestRefusedPushIsNotTriedAgain(t *testing.T) {
	h, ctx := pushHarness(t), context.Background()
	h.github.accessErr = errors.Join(githubclient.ErrRefused, errors.New("404 Not Found"))
	h.push(t, "d1")
	h.github.accessErr = nil
	h.clock = h.clock.Add(time.Hour)
	h.app.workOutbox(ctx)
	if refused := h.refused(t); h.count(t) != 0 || len(refused) != 1 || refused[0].Code != cloudapi.CodeGitHubUnconfirmed {
		t.Fatalf("%d builds, refused %+v", h.count(t), refused)
	}
	if len(h.github.statuses) != 0 {
		t.Fatalf("a status without known access: %q", h.github.statuses)
	}

	// Alice can push, so GitHub shows that her push has no build.
	if err := h.store.SetWorkspacePlan(ctx, h.workspaceID, "free"); err != nil {
		t.Fatal(err)
	}
	var shown githubclient.CommitStatus
	h.github.onStatus = func(s githubclient.CommitStatus) error { shown = s; return nil }
	h.push(t, "d2")
	h.app.workOutbox(ctx)
	want := githubclient.CommitStatus{State: "error", Description: "No build was started. Open NSGo Cloud for the reason.", Context: "nsgo-cloud/linux_x64", TargetURL: "http://example.test/builds#triggers"}
	if shown != want {
		t.Fatalf("status = %+v", shown)
	}
	_, page := h.get(t, "/builds")
	if !strings.Contains(page, "Pushes without a build") || strings.Count(page, "need a paid plan") == 0 || !strings.Contains(page, "GitHub did not confirm access") {
		t.Fatal("the page does not say why pushes started no build")
	}
	events, _ := h.store.WorkspaceEvents(ctx, h.workspaceID, 0, 50)
	recorded := 0
	for _, event := range events {
		if event.Action == "build_refused" && event.Actor == githubActor {
			recorded++
		}
	}
	if recorded != 2 {
		t.Fatalf("%d refusals in the audit log", recorded)
	}
}

func TestViewersSeeRefusedPushes(t *testing.T) {
	h, ctx := pushHarness(t), context.Background()
	alice, _ := h.store.UserByLogin(ctx, "alice")
	team, err := h.store.CreateWorkspace(ctx, alice.ID, "Team", h.clock)
	if err != nil {
		t.Fatal(err)
	}
	bob := h.asUser(t, "bob", 2)
	user, _ := h.store.UserByLogin(ctx, "bob")
	invitation, err := h.store.Invite(ctx, store.Invitation{WorkspaceID: team.ID, GitHubID: 2, Role: store.RoleViewer, ExpiresAt: h.clock.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.AcceptInvitation(ctx, invitation.ID, user, -1, h.clock); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.CreateBuildTrigger(ctx, store.BuildTrigger{
		WorkspaceID: team.ID, RepositoryGitHubID: 101, UserID: alice.ID, RefKind: store.RefBranch, Pattern: "main", AppDir: ".", Target: "web", Pool: store.PoolPlatform, CreatedAt: h.clock,
	}); err != nil {
		t.Fatal(err)
	}
	h.push(t, "d1") // A team without a plan builds nothing.
	id := strconv.FormatInt(team.ID, 10)
	if got := bob.send(t, "/workspace/switch", url.Values{"workspace": {id}}); got != http.StatusSeeOther {
		t.Fatalf("select = %d", got)
	}
	if _, page := bob.get(t, "/builds"); !strings.Contains(page, "Pushes without a build") {
		t.Fatal("a viewer does not see why a push started no build")
	}
	if _, page := h.asUser(t, "mallory", 3).get(t, "/builds"); strings.Contains(page, "Pushes without a build") {
		t.Fatal("another person sees the refused pushes")
	}
}

func TestCommitStatusIsRetried(t *testing.T) {
	h, ctx := pushHarness(t), context.Background()
	fail := errors.New("502 Bad Gateway")
	h.github.onStatus = func(githubclient.CommitStatus) error { return fail }
	h.push(t, "d1")
	build := h.latest(t)
	h.app.endBuild(ctx, build.ID, store.BuildFailed, "")
	h.clock = h.clock.Add(time.Hour)
	h.app.workOutbox(ctx)
	h.app.workOutbox(ctx)
	if len(h.github.statuses) != 0 {
		t.Fatalf("statuses = %q", h.github.statuses)
	}
	fail = nil
	h.clock = h.clock.Add(5 * time.Minute)
	h.another(t).workOutbox(ctx)
	// Only the state that is true now is sent.
	if want := []string{"acme/one@c nsgo-cloud/linux_x64 failure"}; !slices.Equal(h.github.statuses, want) {
		t.Fatalf("statuses = %q", h.github.statuses)
	}

	for name, tc := range map[string]struct {
		err  error
		wait time.Duration
	}{
		"refused": {githubclient.ErrRefused, time.Hour},
		"a day":   {errors.New("502 Bad Gateway"), sendWindow + time.Minute},
	} {
		h.github.statuses, fail = nil, tc.err
		h.push(t, name)
		h.clock = h.clock.Add(tc.wait)
		h.app.workOutbox(ctx)
		fail = nil
		h.clock = h.clock.Add(time.Hour)
		h.app.workOutbox(ctx)
		if len(h.github.statuses) != 0 {
			t.Errorf("%s: statuses = %q", name, h.github.statuses)
		}
	}
}

func TestOlderStatusNeverReplacesANewerOne(t *testing.T) {
	h, ctx := pushHarness(t), context.Background()
	other := h.another(t)
	// The build ends, and both servers look for work, while the first state is on its way.
	once := false
	h.github.onStatus = func(githubclient.CommitStatus) error {
		if !once {
			once = true
			h.app.endBuild(ctx, h.latest(t).ID, store.BuildSucceeded, "")
			other.workOutbox(ctx)
		}
		return nil
	}
	h.push(t, "d1")
	if want := []string{"acme/one@c nsgo-cloud/linux_x64 pending", "acme/one@c nsgo-cloud/linux_x64 success"}; !slices.Equal(h.github.statuses, want) {
		t.Fatalf("statuses = %q", h.github.statuses)
	}

	// The first build of a commit ends after the second one.
	h.github.statuses = nil
	h.push(t, "d2")
	first := h.latest(t)
	h.push(t, "d3")
	h.app.endBuild(ctx, h.latest(t).ID, store.BuildSucceeded, "")
	h.app.endBuild(ctx, first.ID, store.BuildFailed, "")
	if last := h.github.statuses[len(h.github.statuses)-1]; !strings.HasSuffix(last, "success") {
		t.Fatalf("statuses = %q", h.github.statuses)
	}
}

func TestReadersPutNoStatusOnCommits(t *testing.T) {
	h, ctx := pushHarness(t), context.Background()
	repo := &h.github.repos["alice-token"][10][0]
	h.github.access = map[int64]githubclient.Access{1: githubclient.Read}
	allow := func(value string) int {
		return h.send(t, "/workspace/repositories/101/commit-statuses", url.Values{"allowed": {value}})
	}
	if got := allow("true"); got != http.StatusForbidden {
		t.Fatalf("a reader allowed statuses: %d", got)
	}
	h.push(t, "d1")
	h.start(t)
	h.app.endBuild(ctx, h.latest(t).ID, store.BuildFailed, "")
	if h.count(t) != 2 || len(h.github.statuses) != 0 {
		t.Fatalf("%d builds, statuses %q", h.count(t), h.github.statuses)
	}

	repo.Permissions.Push = true
	h.start(t)
	if want := []string{"acme/one@a nsgo-cloud/linux_x64 pending"}; !slices.Equal(h.github.statuses, want) {
		t.Fatalf("statuses = %q", h.github.statuses)
	}
	if got := allow("true"); got != http.StatusForbidden {
		t.Fatalf("a writer allowed statuses for everyone: %d", got)
	}
	repo.Permissions.Admin = true
	if got := allow("true"); got != http.StatusSeeOther {
		t.Fatalf("allow = %d", got)
	}
	if got := h.send(t, "/workspace/repositories/999/commit-statuses", url.Values{"allowed": {"false"}}); got != http.StatusNotFound {
		t.Fatalf("another repository = %d", got)
	}
	h.github.statuses = nil
	h.push(t, "d2")
	if len(h.github.statuses) != 1 {
		t.Fatalf("no status after an admin allowed it: %q", h.github.statuses)
	}
	if got := allow("false"); got != http.StatusSeeOther {
		t.Fatalf("stop = %d", got)
	}
	h.push(t, "d3")
	if len(h.github.statuses) != 1 {
		t.Fatalf("statuses = %q", h.github.statuses)
	}
	actions := ""
	events, _ := h.store.WorkspaceEvents(ctx, h.workspaceID, 0, 50)
	for _, event := range events {
		actions += event.Action + " "
	}
	if !strings.Contains(actions, "commit_statuses_allowed") || !strings.Contains(actions, "commit_statuses_stopped") {
		t.Fatalf("audit log = %s", actions)
	}
}
