package server

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/buildhost"
	"github.com/nsgo-dev/nsgo-labic/internal/buildrunner"
	"github.com/nsgo-dev/nsgo-labic/internal/signing"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// newSigningHarness is a team whose builds of main get a credential.
func newSigningHarness(t *testing.T) (*apiHarness, *cloudapi.Client) {
	t.Helper()
	h := newAPIHarness(t, nil)
	in, err := h.store.WorkspaceMember(t.Context(), h.team.ID, h.alice.ID)
	h.must(t, err)
	h.must(t, h.app.setBuildSecret(t.Context(), h.alice, in, "101", store.BuildSecret{Kind: buildrunner.SecretEnv, Name: "NSGO_KEY", Scope: signing.Scope{Systems: []string{"linux", "macos"}}}, "secret"))
	h.must(t, h.app.setSigningRules(t.Context(), h.alice, in, "101", "main", ""))
	return h, h.client(t, h.alice, cloudapi.AppScopes...)
}

func (h *apiHarness) startAPI(t *testing.T, client *cloudapi.Client, ref string) cloudapi.BuildDetail {
	t.Helper()
	build, err := client.StartBuild(t.Context(), apiID(h.team.ID), cloudapi.StartBuild{RepositoryID: "101", Ref: ref, Target: "linux_x64"}, cloudapi.NewIdempotencyKey())
	h.must(t, err)
	return build
}

func (h *apiHarness) pause(t *testing.T, client *cloudapi.Client, paused bool) {
	t.Helper()
	got, err := client.SetSigning(t.Context(), apiID(h.team.ID), cloudapi.Signing{Paused: paused})
	h.must(t, err)
	workspace, err := client.Workspace(t.Context(), apiID(h.team.ID))
	h.must(t, err)
	if got.Paused != paused || workspace.SigningPaused != paused {
		t.Fatalf("pause %v = %+v, workspace %v", paused, got, workspace.SigningPaused)
	}
}

func TestPausedSigningHoldsBuildsThatSign(t *testing.T) {
	h, client := newSigningHarness(t)
	h.pause(t, client, true)
	h.pause(t, client, true)

	held := h.startAPI(t, client, "main")
	if held.Status != cloudapi.BuildQueued || held.Reason != signingPaused || !held.Rights.Cancel {
		t.Fatalf("a build that signs = %s %q", held.Status, held.Reason)
	}
	if _, page := h.get(t, "/builds/"+held.ID); !strings.Contains(page, signingPaused) {
		t.Error("the page does not say why the build waits")
	}
	if other := h.startAPI(t, client, "next"); other.Status != cloudapi.BuildLaunching || other.Reason != "" {
		t.Errorf("a build that does not sign = %s %q", other.Status, other.Reason)
	}

	// The time in the queue does not count, and starts again after the pause.
	h.clock = h.clock.Add(buildQueueTimeout + time.Hour)
	h.must(t, h.app.MaintainBuilds(t.Context()))
	if held, _ = client.Build(t.Context(), held.ID); held.Status != cloudapi.BuildQueued {
		t.Fatalf("the held build after hours = %s %q", held.Status, held.Reason)
	}
	h.pause(t, client, false)
	if held, _ = client.Build(t.Context(), held.ID); held.Status != cloudapi.BuildLaunching || held.Reason != "" {
		t.Errorf("the build after the pause = %s %q", held.Status, held.Reason)
	}

	actions := []string{}
	events, err := client.Audit(t.Context(), apiID(h.team.ID), "")
	h.must(t, err)
	for _, event := range events.Items {
		if strings.HasPrefix(event.Action, "signing_") {
			actions = append(actions, event.Actor+" "+event.Action)
		}
	}
	if !slices.Equal(actions, []string{"alice signing_resumed", "alice signing_paused"}) {
		t.Errorf("audit = %v", actions)
	}
}

// TestHeldBuildsAreNotAhead counts only the builds that take a machine before a waiting one.
func TestHeldBuildsAreNotAhead(t *testing.T) {
	h, client := newSigningHarness(t)
	h.pause(t, client, true)
	h.startAPI(t, client, "main")
	h.app.cfg.Builds.MaxRunners = 1
	h.startAPI(t, client, "next")
	if waiting := h.startAPI(t, client, "next"); waiting.Reason != "All build machines for this target are busy. This build is next." {
		t.Errorf("a build behind one that is held = %s %q", waiting.Status, waiting.Reason)
	}
}

// TestPausedSigningAsksWhatTheBuildGets starts a build during the pause whose target gets none of the saved values.
func TestPausedSigningAsksWhatTheBuildGets(t *testing.T) {
	h, client := newSigningHarness(t)
	secrets, err := h.store.BuildSecrets(t.Context(), h.team.ID, 101)
	h.must(t, err)
	_, err = h.store.SetBuildSecretScope(t.Context(), h.team.ID, secrets[0].ID, signing.Scope{Systems: []string{"windows"}})
	h.must(t, err)
	h.pause(t, client, true)
	if build := h.startAPI(t, client, "main"); build.Status != cloudapi.BuildLaunching || build.Reason != "" {
		t.Errorf("a build that gets no credential = %s %q", build.Status, build.Reason)
	}
}

// TestQueueTimeoutDuringASigningPause ends a build that waits for a machine alone, although signing is paused.
func TestQueueTimeoutDuringASigningPause(t *testing.T) {
	h, client := newSigningHarness(t)
	h.pause(t, client, true)
	h.machines.launchErr = http.ErrServerClosed
	plain, signs := h.startAPI(t, client, "next"), h.startAPI(t, client, "main")
	h.clock = h.clock.Add(buildQueueTimeout + time.Minute)
	h.must(t, h.app.MaintainBuilds(t.Context()))
	if plain, _ = client.Build(t.Context(), plain.ID); plain.Status != cloudapi.BuildError {
		t.Errorf("a build that does not sign = %s %q", plain.Status, plain.Reason)
	}
	if signs, _ = client.Build(t.Context(), signs.ID); signs.Status != cloudapi.BuildQueued {
		t.Errorf("a build that signs = %s %q", signs.Status, signs.Reason)
	}
}

// TestSigningPausedAfterTheLaunch pauses while a machine is on its way. It gets no credential, and the build waits.
func TestSigningPausedAfterTheLaunch(t *testing.T) {
	h, client := newSigningHarness(t)
	build := h.startAPI(t, client, "main")
	launch := h.machines.last(t)
	h.pause(t, client, true)
	if status, body := h.runnerSend(t, http.MethodPost, buildrunner.ClaimPath, launch.LaunchToken, claimBody("a")); status != http.StatusUnauthorized || strings.Contains(body, "NSGO_KEY") {
		t.Fatalf("claim = %d %s", status, body)
	}
	if build, _ = client.Build(t.Context(), build.ID); build.Status != cloudapi.BuildQueued || build.Reason != signingPaused {
		t.Fatalf("the build = %s %q", build.Status, build.Reason)
	}
	if !slices.Equal(h.machines.destroyed, []string{launch.RunnerID}) {
		t.Errorf("destroyed = %v, want %s", h.machines.destroyed, launch.RunnerID)
	}
	h.pause(t, client, false)
	again := h.machines.last(t)
	if again.RunnerID == launch.RunnerID {
		t.Fatal("the build got no other machine after the pause")
	}
	if status, body := h.runnerSend(t, http.MethodPost, buildrunner.ClaimPath, again.LaunchToken, claimBody("b")); status != http.StatusOK || !strings.Contains(body, "NSGO_KEY") {
		t.Errorf("claim after the pause = %d %s", status, body)
	}
}

func TestSigningPauseForm(t *testing.T) {
	h, client := newSigningHarness(t)
	form := func(user *harness, paused string) int {
		return user.send(t, "/builds/signing-pause", url.Values{"workspace": {apiID(h.team.ID)}, "paused": {paused}})
	}
	if status := form(h.harness, "true"); status != http.StatusSeeOther {
		t.Fatalf("pause = %d", status)
	}
	if status := h.send(t, "/workspace/switch", url.Values{"workspace": {apiID(h.team.ID)}}); status != http.StatusSeeOther {
		t.Fatalf("switch = %d", status)
	}
	if _, page := h.get(t, "/signing"); !strings.Contains(page, "Resume signing") {
		t.Error("the page does not show the pause")
	}
	h.person(t, "bob", 2)
	bob := h.asUser(t, "bob", 2)
	user, err := h.store.UserByLogin(t.Context(), "bob")
	h.must(t, err)
	h.join(t, h.team, user, store.RoleDeveloper)
	if status := form(bob, "false"); status != http.StatusForbidden {
		t.Errorf("a developer resumes = %d", status)
	}
	if workspace, _ := client.Workspace(t.Context(), apiID(h.team.ID)); !workspace.SigningPaused {
		t.Error("a developer ended the pause")
	}
	if status := form(h.harness, "false"); status != http.StatusSeeOther {
		t.Fatalf("resume = %d", status)
	}
	if _, page := h.get(t, "/signing"); !strings.Contains(page, "Pause signing") {
		t.Error("the page still shows the pause")
	}
}

// TestPausedSigningHoldsBuildsOfAHost asks for work as a build host while signing is paused.
func TestPausedSigningHoldsBuildsOfAHost(t *testing.T) {
	h, client := newSigningHarness(t)
	_, host := h.platformHost(t)
	h.mustSync(t, host, buildhost.SyncRequest{Slots: 1})
	h.pause(t, client, true)
	build, err := client.StartBuild(t.Context(), apiID(h.team.ID), cloudapi.StartBuild{RepositoryID: "101", Ref: "main", Target: "macos_universal"}, cloudapi.NewIdempotencyKey())
	if err != nil || build.Reason != signingPaused {
		t.Fatalf("started = %+v, %v", build, err)
	}
	if got := h.mustSync(t, host, buildhost.SyncRequest{Slots: 1}); len(got.Launch) != 0 {
		t.Fatalf("a host got a build that signs: %+v", got)
	}
	h.pause(t, client, false)
	if got := h.mustSync(t, host, buildhost.SyncRequest{Slots: 1}); len(got.Launch) != 1 {
		t.Fatalf("the host after the pause got %+v", got)
	}
}
