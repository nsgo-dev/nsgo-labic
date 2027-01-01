package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

// eventCase is a workspace with a trigger, a push of its repository, and a clock.
type eventCase struct {
	*testing.T
	st        Store
	ctx       context.Context
	now       time.Time
	user      User
	workspace Workspace
	trigger   BuildTrigger
	push      PushEvent
}

func newEventCase(t *testing.T, st Store) *eventCase {
	c := &eventCase{T: t, st: st, ctx: context.Background(), now: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	var err error
	c.user, err = st.UpsertUser(c.ctx, 501, "event-user", "", "")
	c.must(err)
	c.workspace, err = st.PersonalWorkspace(c.ctx, c.user.ID)
	c.must(err)
	c.trigger, err = st.CreateBuildTrigger(c.ctx, BuildTrigger{
		WorkspaceID: c.workspace.ID, RepositoryGitHubID: 7, UserID: c.user.ID, RefKind: RefTag, Pattern: "v*", AppDir: ".", Target: "web", Pool: PoolPlatform, CreatedAt: c.now,
	})
	c.must(err)
	c.push = PushEvent{
		DeliveryID: "d1", RepositoryGitHubID: 7, InstallationGitHubID: 10, Repository: "acme/app", Private: true, DefaultBranch: "main",
		RefKind: RefTag, Ref: "v1", CommitSHA: "abc", ReceivedAt: c.now,
	}
	return c
}

func (c *eventCase) must(err error) {
	c.Helper()
	if err != nil {
		c.Fatal(err)
	}
}

func (c *eventCase) build(change func(*Build)) (Build, error) {
	b := Build{
		WorkspaceID: c.workspace.ID, UserID: c.user.ID, RepositoryGitHubID: 7, InstallationGitHubID: 10, Repository: "acme/app", Ref: "v1", RefKind: RefTag, CommitSHA: "abc",
		AppDir: ".", Target: "web", HostOS: OSLinux, Pool: PoolPlatform, CreditsPerMinute: 1, RetentionDays: 7,
	}
	if change != nil {
		change(&b)
	}
	return c.st.CreateBuild(c.ctx, b, BuildLimits{Credits: -1, Builds: -1, MaxMinutes: 30}, MonthStart(c.now), c.now)
}

func (c *eventCase) builds() int {
	c.Helper()
	builds, err := c.st.BuildsByWorkspace(c.ctx, c.workspace.ID, BuildFilter{Limit: 100})
	c.must(err)
	return len(builds)
}

func TestMemoryPushEvents(t *testing.T)   { testPushEvents(t, NewMemory()) }
func TestPostgresPushEvents(t *testing.T) { testPushEvents(t, testStore(t)) }

func testPushEvents(t *testing.T, st Store) {
	c := newEventCase(t, st)
	// A delivery that another path recorded starts nothing.
	if _, err := st.InsertWebhookDelivery(c.ctx, "d0", "push", c.now); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"d0": false, "d1": true} {
		push := c.push
		push.DeliveryID = id
		if inserted, err := st.InsertPush(c.ctx, push); err != nil || inserted != want {
			t.Fatalf("insert %s = %v, %v", id, inserted, err)
		}
	}
	if inserted, err := st.InsertPush(c.ctx, c.push); err != nil || inserted {
		t.Fatalf("the same delivery again = %v, %v", inserted, err)
	}
	if known, err := st.HasWebhookDelivery(c.ctx, "d1"); err != nil || !known {
		t.Fatalf("the delivery was not recorded with its push: %v, %v", known, err)
	}

	claim := func(attempts int) {
		t.Helper()
		want := c.push
		want.Attempts = attempts
		got, err := st.ClaimPush(c.ctx, c.now, c.now.Add(time.Minute))
		c.must(err)
		got.ReceivedAt = got.ReceivedAt.UTC()
		if got != want {
			t.Fatalf("claimed %+v, want %+v", got, want)
		}
	}
	none := func(when string) {
		t.Helper()
		if _, err := st.ClaimPush(c.ctx, c.now, c.now.Add(time.Minute)); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s: %v", when, err)
		}
	}
	claim(1)
	none("a claimed push was claimed again")
	// The worker stopped.
	c.now = c.now.Add(time.Minute)
	claim(2)
	c.must(st.RetryPush(c.ctx, "d1", c.now.Add(5*time.Minute)))
	c.now = c.now.Add(4 * time.Minute)
	none("a push was claimed before its next try")
	c.now = c.now.Add(time.Minute)
	claim(3)
	c.must(st.FinishPush(c.ctx, "d1"))
	c.now = c.now.Add(time.Hour)
	none("a finished push came back")
}

func TestMemoryTriggersRunOnce(t *testing.T)   { testTriggersRunOnce(t, NewMemory()) }
func TestPostgresTriggersRunOnce(t *testing.T) { testTriggersRunOnce(t, testStore(t)) }

func testTriggersRunOnce(t *testing.T, st Store) {
	c := newEventCase(t, st)
	pushed := func(b *Build) { b.DeliveryID, b.TriggerID, b.OnPush = "d1", c.trigger.ID, true }
	// Workers of two servers start the same trigger at the same moment.
	var wg sync.WaitGroup
	results := make([]error, 8)
	for i := range results {
		wg.Go(func() { _, results[i] = c.build(pushed) })
	}
	wg.Wait()
	started := 0
	for _, err := range results {
		if err == nil {
			started++
		} else if !errors.Is(err, ErrConflict) {
			t.Fatal(err)
		}
	}
	if started != 1 || c.builds() != 1 {
		t.Fatalf("one push started %d builds, %d stored", started, c.builds())
	}
	refusal := Refusal{Code: cloudapi.CodeNotFound, Reason: "gone"}
	if recorded, err := st.RefusePush(c.ctx, c.push, c.trigger, refusal, c.now); err != nil || recorded {
		t.Fatalf("a push with a build was refused: %v, %v", recorded, err)
	}
	if ran, err := st.TriggersRun(c.ctx, "d1"); err != nil || !slices.Equal(ran, []int64{c.trigger.ID}) {
		t.Fatalf("ran = %v, %v", ran, err)
	}

	// A quota that refuses the build leaves the trigger free for its refusal.
	next := c.push
	next.DeliveryID = "d2"
	_, err := st.CreateBuild(c.ctx, Build{WorkspaceID: c.workspace.ID, UserID: c.user.ID, DeliveryID: "d2", TriggerID: c.trigger.ID, CreditsPerMinute: 1}, BuildLimits{Builds: 0}, MonthStart(c.now), c.now)
	var quota *QuotaError
	if !errors.As(err, &quota) {
		t.Fatalf("no quota error: %v", err)
	}
	for i, want := range []bool{true, false} {
		if recorded, err := st.RefusePush(c.ctx, next, c.trigger, refusal, c.now); err != nil || recorded != want {
			t.Fatalf("refusal %d = %v, %v", i, recorded, err)
		}
	}
	if _, err := c.build(func(b *Build) { pushed(b); b.DeliveryID = "d2" }); !errors.Is(err, ErrConflict) {
		t.Fatalf("a refused push started a build: %v", err)
	}
	refused, err := st.RefusedPushes(c.ctx, c.workspace.ID, 10)
	c.must(err)
	if len(refused) != 1 || refused[0].Repository != "acme/app" || refused[0].Ref != "v1" || refused[0].RefKind != RefTag || refused[0].Target != "web" ||
		refused[0].Code != cloudapi.CodeNotFound || refused[0].Reason != "gone" || !refused[0].CreatedAt.Equal(c.now) {
		t.Fatalf("refused = %+v", refused)
	}
	if other, err := st.RefusedPushes(c.ctx, c.workspace.ID+1000, 10); err != nil || len(other) != 0 {
		t.Fatalf("another workspace sees %+v, %v", other, err)
	}
	c.must(st.PruneEvents(c.ctx, c.now, c.now.Add(time.Second)))
	if refused, _ := st.RefusedPushes(c.ctx, c.workspace.ID, 10); len(refused) != 0 {
		t.Fatalf("old refusals = %+v", refused)
	}
}

func TestMemoryCommitStatuses(t *testing.T)   { testCommitStatuses(t, NewMemory()) }
func TestPostgresCommitStatuses(t *testing.T) { testCommitStatuses(t, testStore(t)) }

func testCommitStatuses(t *testing.T, st Store) {
	c := newEventCase(t, st)
	reported := func(b *Build) { b.CommitStatus = "nsgo-cloud/web" }
	claim := func(build int64, state BuildStatus, attempts int) CommitStatus {
		t.Helper()
		s, err := st.ClaimCommitStatus(c.ctx, c.now, c.now.Add(time.Minute))
		c.must(err)
		if s.BuildID != build || s.State != state || s.Attempts != attempts || s.Repository != "acme/app" || s.CommitSHA != "abc" || s.Context != "nsgo-cloud/web" ||
			s.RepositoryGitHubID != 7 || s.InstallationGitHubID != 10 || s.Since.IsZero() {
			t.Fatalf("status = %+v, want build %d, %q, attempt %d", s, build, state, attempts)
		}
		return s
	}
	none := func(when string) {
		t.Helper()
		if s, err := st.ClaimCommitStatus(c.ctx, c.now, c.now.Add(time.Minute)); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s: %+v, %v", when, s, err)
		}
	}
	finish := func(id int64, status BuildStatus) {
		t.Helper()
		if _, changed, err := st.FinishBuild(c.ctx, id, status, "", c.now); err != nil || !changed {
			t.Fatalf("finish = %v, %v", changed, err)
		}
	}
	if _, err := c.build(nil); err != nil {
		t.Fatal(err)
	}
	none("a build without a context has a status")

	first, err := c.build(reported)
	c.must(err)
	pending := claim(first.ID, BuildQueued, 1)
	// The build ends while the first state is on its way. Nobody may send the result before that request is over.
	c.must(st.SetBuildSigning(c.ctx, first.ID, cloudapi.SigningSigned, nil))
	finish(first.ID, BuildSucceeded)
	none("two workers report one status")
	c.must(st.ReleaseCommitStatus(c.ctx, pending, nil))
	result := claim(first.ID, BuildSucceeded, 1)
	if pending.Signing != "" || result.Signing != cloudapi.SigningSigned {
		t.Fatalf("signing = %q and %q", pending.Signing, result.Signing)
	}
	later := c.now.Add(5 * time.Minute)
	c.must(st.ReleaseCommitStatus(c.ctx, result, &later))
	none("a failed status is due at once")
	c.now = later
	result = claim(first.ID, BuildSucceeded, 2)

	// A second build of the commit takes the place, also during the request for the first one.
	second, err := c.build(reported)
	c.must(err)
	none("two workers report one status")
	c.must(st.ReleaseCommitStatus(c.ctx, result, nil))
	c.must(st.ReleaseCommitStatus(c.ctx, claim(second.ID, BuildQueued, 1), nil))
	none("a status that GitHub has is due again")
	finish(second.ID, BuildFailed)
	// The worker stopped, so the claim ends by itself.
	claim(second.ID, BuildFailed, 1)
	c.now = c.now.Add(time.Minute)
	c.must(st.ReleaseCommitStatus(c.ctx, claim(second.ID, BuildFailed, 2), nil))

	// A refusal says less than the build of the same commit.
	refusal := Refusal{Code: cloudapi.CodeNotFound, Reason: "gone", CommitStatus: "nsgo-cloud/web"}
	if _, err := st.RefusePush(c.ctx, c.push, c.trigger, refusal, c.now); err != nil {
		t.Fatal(err)
	}
	none("a refusal replaced a result")
	c.must(st.PruneEvents(c.ctx, c.now, c.now.Add(time.Second)))
	again := c.push
	again.DeliveryID = "d2"
	if _, err := st.RefusePush(c.ctx, again, c.trigger, refusal, c.now); err != nil {
		t.Fatal(err)
	}
	refused := claim(0, "", 1)
	third, err := c.build(reported)
	c.must(err)
	c.must(st.ReleaseCommitStatus(c.ctx, refused, nil))
	claim(third.ID, BuildQueued, 1)
}

func TestMemoryStatusChoice(t *testing.T)   { testStatusChoice(t, NewMemory()) }
func TestPostgresStatusChoice(t *testing.T) { testStatusChoice(t, testStore(t)) }

func testStatusChoice(t *testing.T, st Store) {
	c := newEventCase(t, st)
	if err := st.SetCommitStatuses(c.ctx, c.workspace.ID, 7, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a repository that is not here = %v", err)
	}
	repo := WorkspaceRepository{WorkspaceID: c.workspace.ID, GitHubID: 7, InstallationGitHubID: 10, FullName: "acme/app", CommitStatuses: true}
	allowed := func() bool {
		t.Helper()
		repos, err := st.WorkspaceRepositories(c.ctx, c.workspace.ID)
		c.must(err)
		return repos[0].CommitStatuses
	}
	c.must(st.SaveWorkspaceRepository(c.ctx, repo))
	if allowed() {
		t.Fatal("saving a repository allowed statuses")
	}
	c.must(st.SetCommitStatuses(c.ctx, c.workspace.ID, 7, true))
	repo.CommitStatuses = false
	c.must(st.SaveWorkspaceRepository(c.ctx, repo))
	if !allowed() {
		t.Fatal("saving a repository forgot the choice of its admin")
	}
}

func TestMemoryEmailAddress(t *testing.T)   { testEmailAddress(t, NewMemory()) }
func TestPostgresEmailAddress(t *testing.T) { testEmailAddress(t, testStore(t)) }

func testEmailAddress(t *testing.T, st Store) {
	c := newEventCase(t, st)
	address := func() UserEmail {
		t.Helper()
		e, err := st.UserEmail(c.ctx, c.user.ID)
		c.must(err)
		return e
	}
	confirm := func(code string, want bool) {
		t.Helper()
		if ok, err := st.ConfirmEmail(c.ctx, c.user.ID, code, 3, c.now); err != nil || ok != want {
			t.Fatalf("confirm %q = %v, %v", code, ok, err)
		}
	}
	if _, err := st.UserEmail(c.ctx, c.user.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no address = %v", err)
	}
	confirm("", false)
	c.must(st.SetPendingEmail(c.ctx, c.user.ID, "a@example.com", "one", c.now.Add(time.Minute)))
	if e := address(); e.Address != "" || e.Pending != "a@example.com" || !e.BuildMail || !e.WorkspaceMail {
		t.Fatalf("pending = %+v", e)
	}
	confirm("two", false)
	confirm("one", true)
	confirm("one", false)
	confirm("", false)
	c.must(st.SetMailChoices(c.ctx, c.user.ID, false, true))
	// The old address stays until the new one is confirmed.
	c.must(st.SetPendingEmail(c.ctx, c.user.ID, "b@example.com", "three", c.now.Add(time.Minute)))
	if e := address(); e != (UserEmail{Address: "a@example.com", Pending: "b@example.com", WorkspaceMail: true}) {
		t.Fatalf("change = %+v", e)
	}
	for range 3 {
		confirm("wrong", false)
	}
	confirm("three", false) // Too many tries.
	c.must(st.SetPendingEmail(c.ctx, c.user.ID, "b@example.com", "four", c.now.Add(time.Minute)))
	c.now = c.now.Add(time.Minute)
	confirm("four", false) // Too late.
	c.must(st.DeleteUserEmail(c.ctx, c.user.ID))
	if err := st.SetMailChoices(c.ctx, c.user.ID, true, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("choices without an address = %v", err)
	}
}

func TestMemoryNotifications(t *testing.T)   { testNotifications(t, NewMemory()) }
func TestPostgresNotifications(t *testing.T) { testNotifications(t, testStore(t)) }

func testNotifications(t *testing.T, st Store) {
	c := newEventCase(t, st)
	team, err := st.CreateWorkspace(c.ctx, c.user.ID, "Team", c.now)
	c.must(err)
	people := map[string]int64{"owner": c.user.ID}
	for i, role := range []Role{RoleAdmin, RoleDeveloper} {
		user, err := st.UpsertUser(c.ctx, int64(510+i), string(role), "", "")
		c.must(err)
		invitation, err := st.Invite(c.ctx, Invitation{WorkspaceID: team.ID, GitHubID: user.GitHubID, Role: role, ExpiresAt: c.now.Add(time.Hour)})
		c.must(err)
		_, err = st.AcceptInvitation(c.ctx, invitation.ID, user, -1, c.now)
		c.must(err)
		people[string(role)] = user.ID
	}
	confirm := func(role string) {
		t.Helper()
		c.must(st.SetPendingEmail(c.ctx, people[role], role+"@example.com", "code", c.now.Add(time.Minute)))
		if ok, err := st.ConfirmEmail(c.ctx, people[role], "code", 1, c.now); err != nil || !ok {
			t.Fatalf("confirm = %v, %v", ok, err)
		}
	}
	queue := func(user int64, event string) {
		t.Helper()
		c.must(st.QueueNotification(c.ctx, Notification{WorkspaceID: team.ID, UserID: user, Event: event, Subject: "Subject", Body: "Body"}, c.now))
	}
	take := func() []Notification {
		t.Helper()
		out := []Notification{}
		for {
			n, err := st.ClaimNotification(c.ctx, c.now, c.now.Add(time.Minute))
			if errors.Is(err, ErrNotFound) {
				return out
			}
			c.must(err)
			out = append(out, n)
		}
	}
	names := func(list []Notification) []string {
		out := []string{}
		for _, n := range list {
			out = append(out, n.Address+" "+n.Event)
		}
		slices.Sort(out)
		return out
	}
	expect := func(what string, list []Notification, want ...string) {
		t.Helper()
		if got := names(list); !slices.Equal(got, want) {
			t.Fatalf("%s: got %q, want %q", what, got, want)
		}
	}

	queue(0, "credits")
	c.must(st.SetPendingEmail(c.ctx, people["owner"], "owner@example.com", "code", c.now.Add(time.Minute)))
	queue(0, "credits")
	expect("an address that nobody confirmed got mail", take())

	for role := range people {
		confirm(role)
	}
	c.must(st.SetMailLanguage(c.ctx, people["admin"], "ja"))
	c.must(st.SetMailLanguage(c.ctx, c.user.ID+1000, "ja"))
	// Two servers find the event at once.
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if err := st.QueueNotification(c.ctx, Notification{WorkspaceID: team.ID, Event: "credits", Subject: "Subject", Body: "Body"}, c.now); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	queue(people["developer"], "build:1")
	queue(c.user.ID+1000, "build:2")
	first := take()
	expect("first", first, "admin@example.com credits", "developer@example.com build:1", "owner@example.com credits")
	if n := first[0]; n.Subject != "Subject" || n.Body != "Body" || n.Attempts != 1 || !n.CreatedAt.Equal(c.now) || n.WorkspaceID != team.ID {
		t.Fatalf("message = %+v", n)
	}
	// One is sent, one is tried again, and the process that had the last one stopped.
	at := func(address string) Notification {
		return first[slices.IndexFunc(first, func(n Notification) bool { return n.Address == address })]
	}
	if at("admin@example.com").Language != "ja" || at("owner@example.com").Language != "" {
		t.Fatalf("languages = %+v", first)
	}
	c.must(st.EndNotification(c.ctx, at("owner@example.com").ID, true, c.now))
	c.must(st.RetryNotification(c.ctx, at("admin@example.com").ID, c.now.Add(time.Hour)))
	c.now = c.now.Add(time.Minute)
	expect("lease", take(), "developer@example.com build:1")
	c.now = c.now.Add(time.Hour)
	// Nobody gets what they turned off or may not see any more, even when it was recorded before.
	c.must(st.SetMemberRole(c.ctx, team.ID, people["admin"], RoleViewer))
	c.must(st.SetMailChoices(c.ctx, people["developer"], false, true))
	expect("choices", take())
	c.must(st.SetMailChoices(c.ctx, people["developer"], true, true))
	expect("choice changed back", take(), "developer@example.com build:1")
	c.must(st.RemoveMember(c.ctx, team.ID, people["developer"]))
	c.now = c.now.Add(time.Hour)
	expect("former member", take())
	c.must(st.SetMemberRole(c.ctx, team.ID, people["admin"], RoleAdmin))
	c.must(st.PruneEvents(c.ctx, c.now, c.now.Add(-24*time.Hour)))
	expect("given up", take())
	queue(0, "credits")
	expect("sent or given up before", take())
}

func TestMemoryBuildsToReport(t *testing.T)   { testBuildsToReport(t, NewMemory()) }
func TestPostgresBuildsToReport(t *testing.T) { testBuildsToReport(t, testStore(t)) }

func testBuildsToReport(t *testing.T, st Store) {
	c := newEventCase(t, st)
	end := func(status BuildStatus, minutes int) Build {
		t.Helper()
		b, err := c.build(nil)
		c.must(err)
		if minutes > 0 {
			token := strconv.FormatInt(b.ID, 10)
			_, err = st.LaunchNextBuild(c.ctx, c.workspace.ID, Launch{WorkspaceMax: 5, PlatformMax: 50, TokenHash: token, RunnerSuffix: "aa"}, c.now)
			c.must(err)
			_, err = st.ClaimBuild(c.ctx, token, "session-"+token, c.now.Add(-time.Duration(minutes)*time.Minute))
			c.must(err)
		}
		b, _, err = st.FinishBuild(c.ctx, b.ID, status, "", c.now)
		c.must(err)
		return b
	}
	due := func(want ...int64) {
		t.Helper()
		builds, err := st.UnreportedBuilds(c.ctx, c.now.Add(-time.Hour))
		c.must(err)
		got := []int64{}
		for _, b := range builds {
			got = append(got, b.ID)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("builds = %v, want %v", got, want)
		}
	}
	end(BuildFailed, 0)
	due()
	c.now = c.now.Add(time.Minute)
	c.must(st.SetPendingEmail(c.ctx, c.user.ID, "a@example.com", "code", c.now.Add(time.Minute)))
	_, err := st.ConfirmEmail(c.ctx, c.user.ID, "code", 1, c.now)
	c.must(err)
	due() // What failed before the address was there is no news.
	if charged, err := st.ChargedWorkspaces(c.ctx, c.now.Add(-time.Hour)); err != nil || len(charged) != 0 {
		t.Fatalf("charged = %v, %v", charged, err)
	}
	failed, broken := end(BuildFailed, 5), end(BuildError, 0)
	end(BuildSucceeded, 0)
	end(BuildCancelled, 0)
	due(failed.ID, broken.ID)
	c.must(st.QueueNotification(c.ctx, Notification{WorkspaceID: c.workspace.ID, UserID: c.user.ID, Event: BuildEvent(failed.ID)}, c.now))
	due(broken.ID)
	c.must(st.SetMailChoices(c.ctx, c.user.ID, false, true))
	due()
	c.must(st.SetMailChoices(c.ctx, c.user.ID, true, true))
	if charged, err := st.ChargedWorkspaces(c.ctx, c.now.Add(-time.Hour)); err != nil || !slices.Equal(charged, []int64{c.workspace.ID}) {
		t.Fatalf("charged = %v, %v", charged, err)
	}
	c.now = c.now.Add(time.Hour)
	due()
	if charged, _ := st.ChargedWorkspaces(c.ctx, c.now.Add(-time.Hour)); len(charged) != 0 {
		t.Fatalf("charged later = %v", charged)
	}

	for name, days := range map[string]int{"past": 0, "soon": 7, "late": 31, "never": -1} {
		secret := BuildSecret{WorkspaceID: c.workspace.ID, RepositoryGitHubID: 7, Kind: "file", Name: name, Ciphertext: []byte("x"), UpdatedAt: c.now}
		if days >= 0 {
			at := c.now.AddDate(0, 0, days)
			secret.ExpiresAt = &at
		}
		c.must(st.SetBuildSecret(c.ctx, secret))
	}
	secrets, err := st.ExpiringBuildSecrets(c.ctx, c.now, c.now.AddDate(0, 0, 30))
	c.must(err)
	if len(secrets) != 1 || secrets[0].Name != "soon" {
		t.Fatalf("expiring = %+v", secrets)
	}
}
