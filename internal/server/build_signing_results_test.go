package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/buildrunner"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/signing"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func (b *buildHarness) saveKeystore(t *testing.T) {
	t.Helper()
	form := url.Values{"kind": {signing.AndroidKeystore}, "password": {"store-password"}, "alias": {"release"}}
	if status, page := b.upload(t, form, jksFile("store-password")); status != http.StatusSeeOther {
		t.Fatalf("save keystore = %d %s", status, page)
	}
}

func buildPage(id int64) string { return fmt.Sprintf("/builds/%d", id) }

func TestStoreBuildsMustBeSigned(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	refused := func(when, says string, changes url.Values) {
		t.Helper()
		before := len(h.machines.launched)
		form := h.form(t, url.Values{"target": {"android_arm64"}, "channel": {"store"}})
		for key, value := range changes {
			form[key] = value
		}
		resp, page := h.postFormBody(t, "/builds", form)
		if resp.StatusCode != http.StatusConflict || !strings.Contains(page, "The packages cannot be signed: "+says) {
			t.Errorf("%s = %d without %q", when, resp.StatusCode, says)
		}
		if builds, _ := h.store.BuildsByWorkspace(context.Background(), h.workspaceID, store.BuildFilter{Limit: 5}); len(builds) != before || len(h.machines.launched) != before {
			t.Errorf("%s made a build", when)
		}
	}
	refused("no credentials", "save an Android keystore", nil)
	refused("required for a download", "save an Android keystore", url.Values{"channel": {""}, "signing": {"required"}})
	h.saveKeystore(t)
	refused("no rule", "no branch or tag of this repository may sign", nil)
	h.allowSigning(t, "main", "")
	refused("another branch", "the branch feature/x may not sign", url.Values{"ref": {"feature/x"}})

	for _, form := range []url.Values{
		{"target": {"android_arm64"}, "channel": {"store"}},
		{"target": {"android_arm64"}, "channel": {"store"}, "ref": {"feature/x"}, "signing": {"optional"}},
		{"target": {"android_arm64"}, "ref": {"feature/x"}},
		{"target": {"windows_x64"}, "channel": {"store"}},
		{"target": {"linux_x64"}, "signing": {"required"}},
	} {
		h.startTarget(t, form)
	}
}

// The credentials, the branches and the plan can change while a build waits for its machine.
func TestStoreBuildIsCheckedAgainByItsMachine(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		change func(t *testing.T, h *buildHarness)
		status int
		code   cloudapi.Code
		state  cloudapi.SigningState
		says   string
	}{
		"credential deleted": {func(t *testing.T, h *buildHarness) {
			secrets, err := h.store.BuildSecrets(ctx, h.workspaceID, 101)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := h.store.DeleteBuildSecret(ctx, h.workspaceID, secrets[0].ID); err != nil {
				t.Fatal(err)
			}
		}, http.StatusConflict, cloudapi.CodeSigningRequired, cloudapi.SigningMissing, "save an Android keystore"},
		"branch removed": {func(t *testing.T, h *buildHarness) { h.allowSigning(t, "", "v*") },
			http.StatusConflict, cloudapi.CodeSigningRequired, cloudapi.SigningRefNotAllowed, "the branch main may not sign"},
		"plan ended": {func(t *testing.T, h *buildHarness) {
			if err := h.store.SetWorkspacePlan(ctx, h.workspaceID, ""); err != nil {
				t.Fatal(err)
			}
		}, http.StatusPaymentRequired, cloudapi.CodePlanRequired, cloudapi.SigningPlanRequired, "signing needs a paid plan"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newBuildHarness(t, "", "starter")
			h.saveKeystore(t)
			h.allowSigning(t, "main", "")
			build := h.startTarget(t, url.Values{"target": {"android_arm64"}, "channel": {"store"}})
			tc.change(t, h)
			status, body := h.runnerSend(t, http.MethodPost, buildrunner.ClaimPath, h.machines.last(t).LaunchToken, claimBody("c"))
			var answer cloudapi.ErrorBody
			if err := json.Unmarshal([]byte(body), &answer); err != nil || status != tc.status || answer.Error == nil || answer.Error.Code != tc.code {
				t.Fatalf("claim = %d %s", status, body)
			}
			ended := h.latest(t)
			if ended.ID != build.ID || ended.Status != store.BuildError || ended.BilledCredits != 0 || ended.BilledMinutes != 0 || ended.Signing != tc.state {
				t.Fatalf("build = %+v", ended)
			}
			if _, page := h.get(t, buildPage(build.ID)); !strings.Contains(page, tc.says) || !strings.Contains(page, "No credits were charged.") {
				t.Fatal("the page does not say why the build ended")
			}
		})
	}
}

func TestBuildShowsHowItSigned(t *testing.T) {
	h := buildHarnessWith(t, "", "starter", func(b *config.Builds) { b.CommitStatus = true })
	h.app.now = func() time.Time { return h.clock }
	// GitHub shows results of people who can push.
	h.github.repos["alice-token"][10][0].Permissions.Push = true
	h.saveKeystore(t)
	h.allowSigning(t, "main", "")
	// The variable reaches the build and is not what signs it.
	if status := h.send(t, "/builds/secrets", h.form(t, url.Values{"kind": {"env"}, "name": {"NSGO_OTHER"}, "value": {"other-value"}, "systems": {"android"}})); status != http.StatusSeeOther {
		t.Fatalf("save variable = %d", status)
	}
	session := strings.Repeat("c", 32)
	fingerprint := strings.Repeat("ab", 32)
	run := func(ref string, signer *buildrunner.Signer) (store.Build, buildrunner.Spec) {
		t.Helper()
		h.startTarget(t, url.Values{"target": {"android_arm64"}, "ref": {ref}})
		launch := h.machines.last(t).LaunchToken
		status, body := h.runnerSend(t, http.MethodPost, buildrunner.ClaimPath, launch, claimBody("c"))
		var spec buildrunner.Spec
		if err := json.Unmarshal([]byte(body), &spec); err != nil || status != http.StatusOK {
			t.Fatalf("claim = %d %s", status, body)
		}
		if got := h.runnerPost(t, buildrunner.StartPath, launch, claimBody("c")); got != http.StatusNoContent {
			t.Fatalf("start = %d", got)
		}
		announce := func(signer *buildrunner.Signer) (int, string) {
			upload, _ := json.Marshal(buildrunner.Upload{Name: "app.apk", Size: 7, SHA256: hashToken("package"), Signer: signer})
			return h.runnerSend(t, http.MethodPost, buildrunner.UploadPath, session, string(upload))
		}
		for _, bad := range []*buildrunner.Signer{{Name: "X", SHA256: "AB"}, {Name: strings.Repeat("x", maxSignerName+1), SHA256: fingerprint}} {
			if got, _ := announce(bad); got != http.StatusBadRequest {
				t.Fatalf("an invalid signer = %d", got)
			}
		}
		if got, body := announce(signer); got != http.StatusOK {
			t.Fatalf("announce = %d %s", got, body)
		}
		if got, body := h.runnerSend(t, http.MethodPut, buildrunner.ArtifactPath+"?name=app.apk", session, "package"); got >= 300 {
			t.Fatalf("send = %d %s", got, body)
		}
		if got := h.runnerPost(t, buildrunner.FinishPath, session, `{"succeeded": true}`); got != http.StatusNoContent {
			t.Fatalf("finish = %d", got)
		}
		return h.latest(t), spec
	}
	detail := func(build store.Build) cloudapi.BuildDetail {
		t.Helper()
		out, err := h.app.buildDetail(context.Background(), build, store.RoleOwner)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	signed, spec := run("main", &buildrunner.Signer{Name: "Example\x00 Ltd", SHA256: fingerprint})
	if len(spec.Signing) != 1 || len(spec.Secrets) != 1 || len(spec.Notes) != 0 {
		t.Fatalf("spec has %d credentials, %d values, notes %q", len(spec.Signing), len(spec.Secrets), spec.Notes)
	}
	if signed.Signing != cloudapi.SigningSigned || !slices.Equal(signed.SignedWith, []string{"Android keystore: JKS keystore, alias release"}) {
		t.Fatalf("signing = %q with %q", signed.Signing, signed.SignedWith)
	}
	got := detail(signed)
	if len(got.Packages) != 1 || got.Packages[0].Signer == nil || *got.Packages[0].Signer != (cloudapi.Signer{Name: "Example Ltd", SHA256: fingerprint}) || got.Signing != cloudapi.SigningSigned {
		t.Fatalf("detail = %+v", got)
	}
	_, page := h.get(t, buildPage(signed.ID))
	for _, want := range []string{"Android keystore: JKS keystore, alias release", "<dt>Signed by</dt><dd>Example Ltd</dd>", fingerprint} {
		if !strings.Contains(page, want) {
			t.Errorf("the page does not show %q", want)
		}
	}

	other, spec := run("feature/x", nil)
	if len(spec.Signing)+len(spec.Secrets) != 0 || len(spec.Notes) != 1 || !strings.Contains(spec.Notes[0], "the branch feature/x may not sign") {
		t.Fatalf("spec has %d credentials, %d values, notes %q", len(spec.Signing), len(spec.Secrets), spec.Notes)
	}
	got = detail(other)
	if other.Signing != cloudapi.SigningRefNotAllowed || len(other.SignedWith) != 0 || got.SignedWith == nil || got.Packages[0].Signer != nil {
		t.Fatalf("detail = %+v", got)
	}
	if _, page := h.get(t, buildPage(other.ID)); !strings.Contains(page, "This branch, tag or commit may not sign") || strings.Contains(page, "Signed by") {
		t.Error("the page does not say why the build had no credentials")
	}
	if _, page := h.get(t, "/builds"); !strings.Contains(page, `<span class="sr">Signed</span>`) || !strings.Contains(page, `<span class="lacks">May not sign</span>`) {
		t.Error("the list does not show which builds sign")
	}
	want := []string{"The packages are ready and signed.", "The packages are ready. The build had no signing credentials."}
	if finished := slices.DeleteFunc(slices.Clone(h.github.statusTexts), func(text string) bool { return !strings.HasPrefix(text, "The packages") }); !slices.Equal(finished, want) {
		t.Errorf("commit statuses = %q", finished)
	}
}

func TestSigningPolicyIsKept(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	form := url.Values{"target": {"android_arm64"}, "channel": {"store"}, "signing": {"optional"}}
	first := h.startTarget(t, form)
	h.app.endBuild(context.Background(), first.ID, store.BuildCancelled, "")
	if got := h.send(t, buildPage(first.ID)+"/retry", nil); got != http.StatusSeeOther {
		t.Fatalf("build again = %d", got)
	}
	if again := h.latest(t); again.ID == first.ID || again.SigningPolicy != cloudapi.SigningOptional {
		t.Fatalf("again = %+v", again)
	}

	trigger := func(pattern string, changes url.Values) {
		t.Helper()
		changes["ref_kind"], changes["pattern"] = []string{"tag"}, []string{pattern}
		if resp := h.postForm(t, "/builds/triggers", h.form(t, changes)); resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("add trigger = %d", resp.StatusCode)
		}
	}
	trigger("v*", form)
	trigger("w*", url.Values{"target": {"android_arm64"}, "channel": {"store"}})
	if _, page := h.get(t, "/triggers"); !strings.Contains(page, "Signing not required") {
		t.Fatal("the page does not show the policy of the trigger")
	}
	before := h.latest(t).ID
	h.postWebhook(t, "push", "push-w", pushOf("refs/tags/w1", strings.Repeat("c", 40)))
	if h.latest(t).ID != before {
		t.Fatal("a trigger for a store built without a signature")
	}
	if _, page := h.get(t, "/triggers"); !strings.Contains(page, "Pushes without a build") || !strings.Contains(page, "The packages cannot be signed") {
		t.Fatal("the page does not say why the push started no build")
	}
	h.postWebhook(t, "push", "push-v", pushOf("refs/tags/v1", strings.Repeat("c", 40)))
	if build := h.latest(t); build.ID == before || build.SigningPolicy != cloudapi.SigningOptional {
		t.Fatalf("build = %+v", build)
	}
}

func TestVariablesReachOnlyTheirTargets(t *testing.T) {
	ctx := context.Background()
	h := newBuildHarness(t, "", "starter")
	h.allowSigning(t, "main", "")
	// This is how a value from before there was a choice looks.
	old, err := sealSecret(ctx, h.app.buildVault, store.BuildSecret{WorkspaceID: h.workspaceID, RepositoryGitHubID: 101, Kind: "env", Name: "NSGO_OLD", UpdatedAt: h.clock}, []byte("old-value"))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetBuildSecret(ctx, old); err != nil {
		t.Fatal(err)
	}
	save := func(name, value string, changes url.Values) {
		t.Helper()
		form := h.form(t, url.Values{"kind": {"env"}, "name": {name}, "value": {value}})
		for key, value := range changes {
			form[key] = value
		}
		if got := h.send(t, "/builds/secrets", form); got != http.StatusSeeOther {
			t.Fatalf("save %s = %d", name, got)
		}
	}
	save("NSGO_UPDATES_KEY", "updates-key", url.Values{"systems": {"linux", "windows"}, "packages": {"direct"}})
	save("NSGO_PLAY_SERVICE_ACCOUNT", "play", url.Values{"systems": {"android"}})

	check := func(target, channel string, want ...string) {
		t.Helper()
		spec, used, err := h.app.buildSpec(ctx, store.Build{WorkspaceID: h.workspaceID, RepositoryGitHubID: 101, InstallationGitHubID: 10, Target: target, Channel: channel, RefKind: store.RefBranch, Ref: "main", SigningPolicy: cloudapi.SigningOptional})
		if err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, secret := range spec.Secrets {
			got = append(got, secret.Name)
		}
		slices.Sort(got)
		slices.Sort(used)
		if !slices.Equal(got, want) || !slices.Equal(used, want) {
			t.Errorf("%s %s gets %q and records %q, want %q", target, channel, got, used, want)
		}
	}
	check("linux_x64", "", "NSGO_OLD", "NSGO_UPDATES_KEY")
	check("windows_x64", "store", "NSGO_OLD")
	check("android_arm64", "", "NSGO_OLD", "NSGO_PLAY_SERVICE_ACCOUNT")
	check("web", "", "NSGO_OLD")

	_, page := h.get(t, "/signing")
	for _, want := range []string{"<b>Every target</b>, narrow it", "Linux, Windows, direct downloads only", "No build reads it, only the upload to a store.", "NSGO_PLAY_SERVICE_ACCOUNT, too short to hide in logs"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page does not show %q", want)
		}
	}

	secrets, err := h.store.BuildSecrets(ctx, h.workspaceID, 101)
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(secrets, func(secret store.BuildSecret) bool { return secret.Name == "NSGO_OLD" })
	path := fmt.Sprintf("/builds/secrets/%d/targets", secrets[at].ID)
	if resp, page := h.postFormBody(t, path, h.form(t, url.Values{"systems": nil})); resp.StatusCode != http.StatusBadRequest || !strings.Contains(page, "Choose the targets whose builds need the value.") {
		t.Fatalf("no targets = %d", resp.StatusCode)
	}
	if got := h.send(t, path, h.form(t, url.Values{"systems": {"web"}})); got != http.StatusSeeOther {
		t.Fatalf("narrow = %d", got)
	}
	check("linux_x64", "", "NSGO_UPDATES_KEY")
	check("web", "", "NSGO_OLD")
	events, err := h.store.WorkspaceEvents(ctx, h.workspaceID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(events, func(event store.WorkspaceEvent) bool {
		return event.Action == "build_secret_targets_changed" && event.Subject == "NSGO_OLD: Web"
	}) {
		t.Fatalf("the audit log has no change of targets: %+v", events)
	}
}

func TestOnlyFinishedBuildsAreCalledSigned(t *testing.T) {
	for _, tc := range []struct {
		status  cloudapi.BuildStatus
		signing cloudapi.SigningState
		want    string
	}{
		{cloudapi.BuildQueued, "", "-"},
		{cloudapi.BuildRunning, cloudapi.SigningSigned, "has credentials"},
		{cloudapi.BuildFailed, cloudapi.SigningSigned, "has credentials"},
		{cloudapi.BuildSucceeded, cloudapi.SigningSigned, "signed"},
		{cloudapi.BuildSucceeded, cloudapi.SigningNotNeeded, "not needed"},
		{cloudapi.BuildError, cloudapi.SigningExpired, "no credentials"},
	} {
		if got := (buildRow{Build: cloudapi.Build{Status: tc.status, Signing: tc.signing}}).SigningText(); got != tc.want {
			t.Errorf("%s with %q = %q, want %q", tc.status, tc.signing, got, tc.want)
		}
	}
}
