package server

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func TestOperatorSignIn(t *testing.T) {
	h := newAPIHarness(t, func(b *config.Builds) { b.Operators = []int64{1} })
	page := func(user *harness, scopes ...cloudapi.Scope) int {
		resp, _ := user.get(t, signInPath(cloudapi.NewAuthorization(cloudapi.ClientApp, "Phone", scopes), cloudapi.AppRedirect))
		return resp.StatusCode
	}
	if status := page(h.harness, cloudapi.ScopeRead, cloudapi.ScopeOperator); status != http.StatusBadRequest {
		t.Errorf("operator beside read = %d", status)
	}
	if status := page(h.asUser(t, "bob", 2), cloudapi.ScopeOperator); status != http.StatusBadRequest {
		t.Errorf("operator for somebody else = %d", status)
	}
	token := h.signInApp(t, "Phone", cloudapi.ScopeOperator)
	if !token.ExpiresAt.Equal(h.clock.Add(12 * time.Hour)) {
		t.Fatalf("the token ends at %s", token.ExpiresAt)
	}
	client := h.api(token.Token)
	_, err := client.Me(t.Context())
	wantCode(t, "read with the operator's token", err, cloudapi.CodeForbiddenScope)
	if me, err := h.client(t, h.alice, cloudapi.ScopeRead).Me(t.Context()); err != nil || !me.Operator {
		t.Errorf("me = %+v, %v", me, err)
	}

	// Use does not make it longer.
	h.clock = h.clock.Add(11 * time.Hour)
	_, err = client.OperatorHealth(t.Context())
	h.must(t, err)
	h.app.cfg.Builds.Operators = nil
	_, err = client.OperatorHealth(t.Context())
	wantCode(t, "a former operator", err, cloudapi.CodeNotFound)
	h.app.cfg.Builds.Operators = []int64{1}
	h.clock = h.clock.Add(time.Hour)
	_, err = client.OperatorHealth(t.Context())
	wantCode(t, "after 12 hours", err, cloudapi.CodeUnauthenticated)
}

func TestOperatorStopsAndResumes(t *testing.T) {
	h := newAPIHarness(t, func(b *config.Builds) { b.Operators = []int64{2} })
	olga := h.person(t, "olga", 2)
	operator, customer := h.client(t, olga, cloudapi.ScopeOperator), h.client(t, h.alice, cloudapi.AppScopes...)
	ctx, team := t.Context(), apiID(h.team.ID)
	in := cloudapi.StartBuild{RepositoryID: "101", Ref: "main", Target: "linux_x64"}

	h.must(t, operator.SetLaunches(ctx, cloudapi.Launches{Stopped: true, Reason: "We replace a disk."}))
	waiting, err := customer.StartBuild(ctx, team, in, cloudapi.NewIdempotencyKey())
	if err != nil || waiting.Status != cloudapi.BuildQueued || waiting.Reason != "We replace a disk." {
		t.Fatalf("a build while launches are stopped = %s %q, %v", waiting.Status, waiting.Reason, err)
	}
	health, err := operator.OperatorHealth(ctx)
	if err != nil || !health.Database || !health.LaunchesStopped || health.LaunchFailures != 0 {
		t.Errorf("health = %+v, %v", health, err)
	}
	queue, err := operator.OperatorQueue(ctx)
	if err != nil || queue.Waiting != 1 || queue.OldestWaitSince == nil || !queue.OldestWaitSince.Equal(h.clock) {
		t.Errorf("queue = %+v, %v", queue, err)
	}
	h.must(t, operator.SetLaunches(ctx, cloudapi.Launches{}))
	h.must(t, h.app.MaintainBuilds(ctx))
	if waiting, _ = customer.Build(ctx, waiting.ID); waiting.Status != cloudapi.BuildLaunching {
		t.Errorf("the build after launches started = %s", waiting.Status)
	}

	h.must(t, operator.SuspendWorkspace(ctx, team, "Unusual activity."))
	if workspace, err := customer.Workspace(ctx, team); err != nil || workspace.Suspended != "Unusual activity." {
		t.Errorf("suspended = %+v, %v", workspace, err)
	}
	_, err = customer.StartBuild(ctx, team, in, cloudapi.NewIdempotencyKey())
	wantCode(t, "a build of a suspended workspace", err, cloudapi.CodeWorkspaceSuspended)
	h.must(t, operator.ResumeWorkspace(ctx, team, "Checked."))
	if _, err = customer.StartBuild(ctx, team, in, cloudapi.NewIdempotencyKey()); err != nil {
		t.Errorf("a build after that: %v", err)
	}
	events, err := customer.Audit(ctx, team, "")
	h.must(t, err)
	seen := map[string]string{}
	for _, event := range events.Items {
		if event.Actor == "olga" {
			t.Errorf("customers see the operator's name: %+v", event)
		}
		seen[event.Action] = event.Actor + " " + event.Subject
	}
	if seen["workspace_suspended"] != "operator Unusual activity." || seen["workspace_resumed"] != "operator Checked." {
		t.Errorf("audit = %v", seen)
	}

	wantCode(t, "another workspace", operator.SuspendWorkspace(ctx, "999", "x"), cloudapi.CodeNotFound)
	for what, err := range map[string]error{
		"suspend without a reason": operator.SuspendWorkspace(ctx, team, " "),
		"a long reason":            operator.SuspendWorkspace(ctx, team, strings.Repeat("ä", 501)),
		"a NUL in the reason":      operator.SuspendWorkspace(ctx, team, "a\x00b"),
		"stop without a reason":    operator.SetLaunches(ctx, cloudapi.Launches{Stopped: true}),
	} {
		wantCode(t, what, err, cloudapi.CodeInvalidField)
	}
}

// TestOperatorActivity counts the minutes of this month's builds in all workspaces.
func TestOperatorActivity(t *testing.T) {
	h := newAPIHarness(t, func(b *config.Builds) { b.Operators = []int64{1} })
	customer, operator := h.client(t, h.alice, cloudapi.AppScopes...), h.client(t, h.alice, cloudapi.ScopeOperator)
	run := func(minutes int) {
		t.Helper()
		build := h.startAPI(t, customer, "main")
		_, err := h.store.ClaimBuild(t.Context(), hashToken(h.machines.last(t).LaunchToken), hashToken(build.ID), h.clock)
		h.must(t, err)
		h.clock = h.clock.Add(time.Duration(minutes) * time.Minute)
		h.app.endBuild(t.Context(), idOf(build.ID), store.BuildSucceeded, "")
	}
	want := func(minutes int64) {
		t.Helper()
		if activity, err := operator.OperatorActivity(t.Context()); err != nil || activity.Minutes != minutes {
			t.Errorf("activity = %+v, %v, want %d minutes", activity, err, minutes)
		}
	}
	run(3)
	run(2)
	want(5)
	h.clock = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	operator = h.client(t, h.alice, cloudapi.ScopeOperator)
	want(0)
	run(4)
	want(4)
}
