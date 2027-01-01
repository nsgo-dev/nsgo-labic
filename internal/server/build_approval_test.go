package server

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/buildrunner"
	"github.com/nsgo-dev/nsgo-labic/internal/signing"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func (h *apiHarness) requireApproval(t *testing.T, required bool) {
	t.Helper()
	in, err := h.store.WorkspaceMember(t.Context(), h.team.ID, h.alice.ID)
	h.must(t, err)
	h.must(t, h.app.requireApproval(t.Context(), h.alice, in, "101", required))
}

// newApprovalHarness is a team whose builds of main wait for an approval.
func newApprovalHarness(t *testing.T) (*apiHarness, *cloudapi.Client) {
	t.Helper()
	h, client := newSigningHarness(t)
	h.requireApproval(t, true)
	return h, client
}

func decisionOn(build cloudapi.BuildDetail) cloudapi.Approval {
	return cloudapi.Approval{CommitSHA: build.CommitSHA, Target: build.Target, Channel: build.Channel}
}

func TestBuildsThatSignWaitForAnApproval(t *testing.T) {
	h, client := newApprovalHarness(t)
	build := h.startAPI(t, client, "main")
	if build.Status != cloudapi.BuildAwaitingApproval || build.Reason != awaitsApproval || !build.Rights.Approve || !slices.Equal(build.SignedWith, []string{"NSGO_KEY"}) {
		t.Fatalf("a build that signs = %+v", build)
	}
	if len(h.machines.launched) != 0 {
		t.Fatal("a build without its approval got a machine")
	}
	if other := h.startAPI(t, client, "next"); other.Status != cloudapi.BuildLaunching {
		t.Errorf("a build that does not sign = %s %q", other.Status, other.Reason)
	}
	if page, err := client.Builds(t.Context(), apiID(h.team.ID), cloudapi.BuildFilter{Status: []cloudapi.BuildStatus{cloudapi.BuildAwaitingApproval}}); err != nil || len(page.Items) != 1 || page.Items[0].ID != build.ID {
		t.Errorf("the builds that wait = %+v, %v", page, err)
	}

	// The time before the approval is not time in the queue.
	h.clock = h.clock.Add(buildQueueTimeout + time.Hour)
	h.must(t, h.app.MaintainBuilds(t.Context()))
	approved, err := client.ApproveBuild(t.Context(), build.ID, decisionOn(build))
	h.must(t, err)
	h.must(t, h.app.MaintainBuilds(t.Context()))
	if approved.Status != cloudapi.BuildLaunching || approved.ApprovedBy != "alice" || approved.Reason != "" {
		t.Fatalf("approved = %+v", approved)
	}
	if status, body := h.runnerSend(t, http.MethodPost, buildrunner.ClaimPath, h.machines.last(t).LaunchToken, claimBody("a")); status != http.StatusOK || !strings.Contains(body, "NSGO_KEY") {
		t.Errorf("claim after the approval = %d %s", status, body)
	}

	// One approval is for one build.
	again, err := client.RetryBuild(t.Context(), build.ID, cloudapi.RetryBuild{SameCommit: true}, cloudapi.NewIdempotencyKey())
	h.must(t, err)
	if again.Status != cloudapi.BuildAwaitingApproval {
		t.Errorf("the repeated build = %s", again.Status)
	}
	rejected, err := client.RejectBuild(t.Context(), again.ID, decisionOn(again))
	h.must(t, err)
	if rejected.Status != cloudapi.BuildCancelled || rejected.Reason != "Rejected by alice." || *rejected.Rejection != (cloudapi.Rejection{By: "alice"}) || rejected.BilledCredits != 0 {
		t.Errorf("rejected = %+v", rejected)
	}

	actions := []string{}
	events, err := client.Audit(t.Context(), apiID(h.team.ID), "")
	h.must(t, err)
	for _, event := range events.Items {
		if strings.Contains(event.Action, "approv") || event.Action == "build_rejected" {
			actions = append(actions, event.Actor+" "+event.Action+" "+event.Subject)
		}
	}
	if want := []string{"alice build_rejected " + buildSubject(idOf(again.ID)), "alice build_approved " + buildSubject(idOf(build.ID)), "alice signing_approval_required acme/one"}; !slices.Equal(actions, want) {
		t.Errorf("audit = %q, want %q", actions, want)
	}
}

func TestNobodyApprovesABuild(t *testing.T) {
	h, client := newApprovalHarness(t)
	build := h.startAPI(t, client, "main")
	h.clock = h.clock.Add(approvalTimeout - time.Minute)
	h.must(t, h.app.MaintainBuilds(t.Context()))
	if build, _ = client.Build(t.Context(), build.ID); build.Status != cloudapi.BuildAwaitingApproval {
		t.Fatalf("before the end of the time = %s %q", build.Status, build.Reason)
	}
	h.clock = h.clock.Add(2 * time.Minute)
	h.must(t, h.app.MaintainBuilds(t.Context()))
	if build, _ = client.Build(t.Context(), build.ID); build.Status != cloudapi.BuildCancelled || build.Reason != nobodyApproved || build.Rejection != nil || build.CancelledBy != "" {
		t.Errorf("after it = %+v", build)
	}
}

// TestApprovalAskedForAfterTheLaunch turns approvals on while a machine is on its way. It gets no credential, and the build waits.
func TestApprovalAskedForAfterTheLaunch(t *testing.T) {
	h, client := newSigningHarness(t)
	build := h.startAPI(t, client, "main")
	launch := h.machines.last(t)
	h.requireApproval(t, true)
	if status, body := h.runnerSend(t, http.MethodPost, buildrunner.ClaimPath, launch.LaunchToken, claimBody("a")); status != http.StatusUnauthorized || strings.Contains(body, "NSGO_KEY") {
		t.Fatalf("claim = %d %s", status, body)
	}
	if build, _ = client.Build(t.Context(), build.ID); build.Status != cloudapi.BuildAwaitingApproval {
		t.Fatalf("the build = %s %q", build.Status, build.Reason)
	}
	if !slices.Equal(h.machines.destroyed, []string{launch.RunnerID}) {
		t.Errorf("destroyed = %v, want %s", h.machines.destroyed, launch.RunnerID)
	}
	// Turning approvals off does not approve what waits.
	h.requireApproval(t, false)
	h.must(t, h.app.MaintainBuilds(t.Context()))
	if build, _ = client.Build(t.Context(), build.ID); build.Status != cloudapi.BuildAwaitingApproval {
		t.Errorf("the build after the switch = %s %q", build.Status, build.Reason)
	}
	if other := h.startAPI(t, client, "main"); other.Status != cloudapi.BuildLaunching {
		t.Errorf("a new build after the switch = %s %q", other.Status, other.Reason)
	}
}

func TestPushWaitsForAnApproval(t *testing.T) {
	h := pushHarness(t)
	h.saveSecrets(t, store.BuildSecret{Kind: buildrunner.SecretEnv, Name: "NSGO_KEY"})
	h.allowSigning(t, "main", "")
	h.must(t, h.store.SetSigningApproval(t.Context(), h.workspaceID, 101, true))
	h.push(t, "d1")
	h.app.workOutbox(t.Context())
	if build := h.latest(t); build.Status != store.BuildAwaitingApproval || len(h.machines.launched) != 0 {
		t.Errorf("a pushed build = %+v with %d machines", build, len(h.machines.launched))
	}
	if !slices.Equal(h.github.statuses, []string{"acme/one@c nsgo-cloud/linux_x64 pending"}) {
		t.Errorf("statuses = %q", h.github.statuses)
	}
}

func TestApprovalMail(t *testing.T) {
	h, client := newApprovalHarness(t)
	mailer := mailHarness(t, h.buildHarness)
	bob := h.person(t, "bob", 2)
	h.join(t, h.team, bob, store.RoleDeveloper)
	h.confirm(t, "bob")
	build := h.startAPI(t, client, "main")
	for range 2 {
		h.must(t, h.app.MaintainBuilds(t.Context()))
		h.app.workOutbox(t.Context())
	}
	if len(mailer.sent) != 1 || mailer.sent[0].To != "alice@example.com" || mailer.sent[0].Subject != "Build "+build.ID+" waits for an approval: acme/one" || !strings.Contains(mailer.sent[0].Body, "/builds/"+build.ID+"\n") {
		t.Errorf("sent = %+v", mailer.sent)
	}
}

func TestApprovalForms(t *testing.T) {
	h, client := newSigningHarness(t)
	h.person(t, "bob", 2)
	bob := h.asUser(t, "bob", 2)
	user, err := h.store.UserByLogin(t.Context(), "bob")
	h.must(t, err)
	h.join(t, h.team, user, store.RoleDeveloper)
	toggle := func(who *harness, required string) int {
		return who.send(t, "/builds/signing-approval", url.Values{"workspace": {apiID(h.team.ID)}, "repository": {"101"}, "required": {required}})
	}
	if status := toggle(bob, "true"); status != http.StatusForbidden {
		t.Errorf("a developer turns approvals on = %d", status)
	}
	for _, who := range []*harness{h.harness, bob} {
		if status := who.send(t, "/workspace/switch", url.Values{"workspace": {apiID(h.team.ID)}}); status != http.StatusSeeOther {
			t.Fatalf("switch = %d", status)
		}
	}
	h.startAPI(t, client, "next") // The list has no filters before the first build.
	if _, page := h.get(t, "/builds"); !strings.Contains(page, "Cancelled") || strings.Contains(page, "Waiting for approval") {
		t.Error("the list offers a state that no build of the workspace can have")
	}
	if status := toggle(h.harness, "true"); status != http.StatusSeeOther {
		t.Fatalf("turn on = %d", status)
	}
	if _, page := h.get(t, "/builds"); !strings.Contains(page, "Waiting for approval") {
		t.Error("the list does not offer the builds that wait")
	}
	if _, page := h.get(t, "/signing"); !strings.Contains(page, `role="switch" aria-checked="true"`) {
		t.Error("the page does not show that approvals are on")
	}

	decide := func(who *harness, build cloudapi.BuildDetail, action string, changes url.Values) int {
		form := url.Values{"commit_sha": {build.CommitSHA}, "target": {build.Target}, "channel": {build.Channel}}
		for name, value := range changes {
			form[name] = value
		}
		return who.send(t, "/builds/"+build.ID+"/"+action, form)
	}
	build := h.startAPI(t, client, "main")
	if _, page := bob.get(t, "/builds/"+build.ID); !strings.Contains(page, "NSGO_KEY") || strings.Contains(page, "Approve and build") || !strings.Contains(page, "has to approve it") {
		t.Error("a developer does not see why the build waits, or may approve it")
	}
	if status := decide(bob, build, "approve", nil); status != http.StatusForbidden {
		t.Errorf("a developer approves = %d", status)
	}
	if _, page := h.get(t, "/builds/"+build.ID); !strings.Contains(page, "NSGO_KEY") || !strings.Contains(page, "Approve and build") || strings.Contains(page, "/builds/"+build.ID+"/cancel") {
		t.Error("the page of an admin does not ask for the decision alone")
	}
	if status := decide(h.harness, build, "approve", url.Values{"commit_sha": {"other"}}); status != http.StatusConflict {
		t.Errorf("an approval of another commit = %d", status)
	}
	if status := decide(h.harness, build, "reject", url.Values{"reason": {strings.Repeat("x", maxRejectionReason+1)}}); status != http.StatusBadRequest {
		t.Errorf("a long reason = %d", status)
	}
	if status := decide(h.harness, build, "approve", nil); status != http.StatusSeeOther {
		t.Errorf("approve = %d", status)
	}
	if _, page := h.get(t, "/builds/"+build.ID); !strings.Contains(page, "Approved by") {
		t.Error("the page does not say who approved the build")
	}
	build = h.startAPI(t, client, "main")
	if status := decide(h.harness, build, "reject", url.Values{"reason": {"Wrong branch: <use next>"}}); status != http.StatusSeeOther {
		t.Errorf("reject = %d", status)
	}
	if _, page := bob.get(t, "/builds/"+build.ID); !strings.Contains(page, "Rejected by alice: Wrong branch: &lt;use next&gt;") {
		t.Error("the page does not say why the build was rejected")
	}
	if got, _ := client.Build(t.Context(), build.ID); got.Rejection == nil || *got.Rejection != (cloudapi.Rejection{By: "alice", Reason: "Wrong branch: <use next>"}) {
		t.Errorf("rejection = %+v", got.Rejection)
	}
}

// TestTwoAdminsDecide lets the first decision stand.
func TestTwoAdminsDecide(t *testing.T) {
	h, client := newApprovalHarness(t)
	bob := h.person(t, "bob", 2)
	h.join(t, h.team, bob, store.RoleAdmin)
	other := h.client(t, bob, cloudapi.AppScopes...)
	build := h.startAPI(t, client, "main")
	_, err := client.ApproveBuild(t.Context(), build.ID, decisionOn(build))
	h.must(t, err)
	if _, err := other.ApproveBuild(t.Context(), build.ID, decisionOn(build)); cloudapi.CodeOf(err) != cloudapi.CodeApprovalMismatch {
		t.Errorf("a second approval = %v", err)
	}
	if _, err := other.RejectBuild(t.Context(), build.ID, decisionOn(build)); cloudapi.CodeOf(err) != cloudapi.CodeApprovalMismatch {
		t.Errorf("a rejection of an approved build = %v", err)
	}
	plain := h.startAPI(t, client, "next")
	if _, err := client.ApproveBuild(t.Context(), plain.ID, decisionOn(plain)); cloudapi.CodeOf(err) != cloudapi.CodeApprovalMismatch {
		t.Errorf("an approval that nobody asked for = %v", err)
	}
}

// TestApprovalStartsTheWait counts the wait for a machine from the approval, so that days before it raise no alarm.
func TestApprovalStartsTheWait(t *testing.T) {
	h, client := newApprovalHarness(t)
	h.app.cfg.MetricsListen = ":9090"
	h.machines.launchErr = http.ErrServerClosed
	build := h.startAPI(t, client, "main")
	h.clock = h.clock.Add(48 * time.Hour)
	if text := scrape(t, h.app); !strings.Contains(text, `labic_builds_open{os="linux",status="awaiting_approval"} 1`) || !strings.Contains(text, `labic_build_queue_oldest_seconds{os="linux"} 0`) {
		t.Errorf("metrics of a build that waits for its approval = %s", text)
	}
	approval := h.clock
	_, err := client.ApproveBuild(t.Context(), build.ID, decisionOn(build))
	h.must(t, err)
	h.clock = h.clock.Add(90 * time.Second)
	if text := scrape(t, h.app); !strings.Contains(text, `labic_build_queue_oldest_seconds{os="linux"} 90`) {
		t.Errorf("metrics after the approval = %s", text)
	}
	if queue, err := h.app.operatorQueue(t.Context()); err != nil || queue.Waiting != 1 || !queue.OldestWaitSince.Equal(approval) {
		t.Errorf("queue = %+v, %v", queue, err)
	}
}

// TestApproverSeesPartsThatCannotSign asks for a target whose certificate is there and whose profile is not. The machine gets the certificate all the same.
func TestApproverSeesPartsThatCannotSign(t *testing.T) {
	h, client := newApprovalHarness(t)
	h.platformHost(t)
	h.must(t, h.store.SetBuildSecret(t.Context(), store.BuildSecret{
		WorkspaceID: h.team.ID, RepositoryGitHubID: 101, Kind: signing.AppleCertificate, Name: signing.Distribution, Detail: "Apple Distribution: Acme", Ciphertext: []byte("x"), UpdatedAt: h.clock,
	}))
	build, err := client.StartBuild(t.Context(), apiID(h.team.ID), cloudapi.StartBuild{RepositoryID: "101", Ref: "main", Target: "ios", Signing: cloudapi.SigningOptional}, cloudapi.NewIdempotencyKey())
	h.must(t, err)
	if build.Status != cloudapi.BuildAwaitingApproval || build.Signing == cloudapi.SigningSigned || !slices.Contains(build.SignedWith, "Apple certificate: Apple Distribution: Acme") {
		t.Errorf("waiting = %s, signing %s with %q", build.Status, build.Signing, build.SignedWith)
	}
}

// TestHeldBuildWaitsItsWholeTime takes a build back that was created long before.
func TestHeldBuildWaitsItsWholeTime(t *testing.T) {
	h, client := newSigningHarness(t)
	mailer := mailHarness(t, h.buildHarness)
	h.pause(t, client, true)
	build := h.startAPI(t, client, "main")
	h.clock = h.clock.Add(approvalTimeout + 24*time.Hour)
	h.requireApproval(t, true)
	h.pause(t, client, false)
	if status, _ := h.runnerSend(t, http.MethodPost, buildrunner.ClaimPath, h.machines.last(t).LaunchToken, claimBody("a")); status != http.StatusUnauthorized {
		t.Fatalf("claim = %d", status)
	}
	h.clock = h.clock.Add(time.Minute)
	h.must(t, h.app.MaintainBuilds(t.Context()))
	h.app.workOutbox(t.Context())
	if build, _ = client.Build(t.Context(), build.ID); build.Status != cloudapi.BuildAwaitingApproval {
		t.Errorf("the build after a minute = %s %q", build.Status, build.Reason)
	}
	if got := mailer.take(); len(got) != 1 {
		t.Errorf("mail = %q", got)
	}
}

// TestLateRejection rejects with what was read before somebody else approved the build.
func TestLateRejection(t *testing.T) {
	h, client := newApprovalHarness(t)
	build := h.startAPI(t, client, "main")
	read, err := h.store.BuildByID(t.Context(), h.team.ID, idOf(build.ID))
	h.must(t, err)
	_, err = client.ApproveBuild(t.Context(), build.ID, decisionOn(build))
	h.must(t, err)
	h.must(t, h.app.rejectBuild(t.Context(), h.alice, read, ""))
	h.clock = h.clock.Add(time.Minute)
	if refused, err := h.app.refuseBuild(t.Context(), read.ID, nobodyApproved); refused || err != nil {
		t.Errorf("the end of the time = %v, %v", refused, err)
	}
	if build, _ = client.Build(t.Context(), build.ID); build.Status != cloudapi.BuildLaunching || build.Rejection != nil {
		t.Errorf("the approved build = %s %q", build.Status, build.Reason)
	}
}

func TestRejectionReasonIsText(t *testing.T) {
	h, client := newApprovalHarness(t)
	build := h.startAPI(t, client, "main")
	for _, reason := range []string{"a\x00b", "a\xffb"} {
		_, _, err := h.app.decideBuild(t.Context(), h.alice, build.ID, cloudapi.Approval{CommitSHA: build.CommitSHA, Target: build.Target, Reason: reason}, false)
		if cloudapi.CodeOf(err) != cloudapi.CodeInvalidField {
			t.Errorf("reason %q = %v", reason, err)
		}
	}
}

// TestFilterStaysWhileBuildsWait turns approvals off while a build waits.
func TestFilterStaysWhileBuildsWait(t *testing.T) {
	h, client := newApprovalHarness(t)
	h.startAPI(t, client, "main")
	h.requireApproval(t, false)
	if status := h.send(t, "/workspace/switch", url.Values{"workspace": {apiID(h.team.ID)}}); status != http.StatusSeeOther {
		t.Fatalf("switch = %d", status)
	}
	if _, page := h.get(t, "/builds"); !strings.Contains(page, `href="/builds?status=awaiting_approval"`) {
		t.Error("the list does not offer the builds that wait")
	}
}
