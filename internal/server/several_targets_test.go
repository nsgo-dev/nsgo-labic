package server

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func targetsOf(builds []store.Build) []string {
	out := []string{}
	for _, b := range builds {
		out = append(out, b.Target)
	}
	slices.Sort(out)
	return out
}

func TestOneKeyStartsSeveralTargetsOnce(t *testing.T) {
	h := newAPIHarness(t, nil)
	other, team := h.second(t), apiID(h.team.ID)
	value, _ := h.token(t, h.alice, cloudapi.AppScopes...)
	clients := []*cloudapi.Client{h.api(value), other.api(value)}
	meta, err := clients[0].Meta(t.Context())
	h.must(t, err)
	if !slices.Contains(meta.Features, cloudapi.FeatureBatch) {
		t.Errorf("features = %v", meta.Features)
	}
	in, key := cloudapi.StartBuilds{RepositoryID: "101", Ref: "main", Targets: []string{"linux_x64", "windows_x64", "web"}}, cloudapi.NewIdempotencyKey()
	answers := make([]string, 6)
	var wait sync.WaitGroup
	for i := range answers {
		wait.Go(func() {
			builds, err := clients[i%2].StartBuilds(t.Context(), team, in, key)
			if err != nil {
				t.Error(err)
			}
			for _, b := range builds {
				answers[i] += b.ID + " " + b.Target + ";"
			}
		})
	}
	wait.Wait()
	builds := h.builds(t)
	if len(slices.Compact(answers)) != 1 || !slices.Equal(targetsOf(builds), []string{"linux_x64", "web", "windows_x64"}) {
		t.Fatalf("one key answers %v, and the workspace has builds for %v", answers, targetsOf(builds))
	}
	if builds[0].CommitSHA == "" || builds[0].CommitSHA != builds[1].CommitSHA || builds[1].CommitSHA != builds[2].CommitSHA {
		t.Errorf("the builds are of different commits")
	}

	// The key of several targets fits no request for one, and the other way round.
	_, err = clients[0].StartBuild(t.Context(), team, cloudapi.StartBuild{RepositoryID: "101", Ref: "main", Target: "linux_x64"}, key)
	wantCode(t, "one target with the key of several", err, cloudapi.CodeIdempotencyConflict)
	in.Targets = in.Targets[:2]
	_, err = clients[0].StartBuilds(t.Context(), team, in, key)
	wantCode(t, "other targets with the same key", err, cloudapi.CodeIdempotencyConflict)
}

// TestSeveralTargetsStartTogether asks for builds of which one is refused.
func TestSeveralTargetsStartTogether(t *testing.T) {
	h := newAPIHarness(t, nil)
	client, team := h.client(t, h.alice, cloudapi.AppScopes...), apiID(h.team.ID)
	in := cloudapi.StartBuilds{RepositoryID: "101", Ref: "main"}
	refused := func(what string, code cloudapi.Code, details string, targets ...string) {
		t.Helper()
		in.Targets = targets
		_, err := client.StartBuilds(t.Context(), team, in, cloudapi.NewIdempotencyKey())
		wantCode(t, what, err, code)
		if refused, ok := errors.AsType[*cloudapi.Error](err); ok && (refused.Field == "" || string(refused.Details) != details) {
			t.Errorf("%s: field %q, details %s, want %s", what, refused.Field, refused.Details, details)
		}
		if builds := h.builds(t); len(builds) != 0 {
			t.Fatalf("%s: %v were started", what, targetsOf(builds))
		}
	}
	refused("no target", cloudapi.CodeInvalidField, "")
	refused("a target twice", cloudapi.CodeInvalidField, "", "web", "web")
	refused("an unknown target", cloudapi.CodeTargetUnavailable, "", "web", "atari")
	refused("a target without a machine", cloudapi.CodeTargetUnavailable, `{"target":"ios"}`, "web", "ios")
	in.Channel = cloudapi.ChannelStore
	refused("a target without a store", cloudapi.CodeInvalidField, `{"target":"web"}`, "windows_x64", "web")
	in.Channel = ""

	// The plan has two builds left.
	h.must(t, h.store.SetWorkspacePlan(t.Context(), h.team.ID, "starter"))
	for range 148 {
		h.end(t, h.newBuild(t), store.BuildFailed)
	}
	in.Targets = []string{"linux_x64", "linux_arm64", "web"}
	_, err := client.StartBuilds(t.Context(), team, in, cloudapi.NewIdempotencyKey())
	wantCode(t, "more targets than builds left", err, cloudapi.CodeBuildsExhausted)
	if page := h.formFor(t, in.Targets); !strings.Contains(page, "Not all 3 builds fit, so none was started.") {
		t.Error("the page does not say that none was started")
	}
	in.Targets = in.Targets[:2]
	started, err := client.StartBuilds(t.Context(), team, in, cloudapi.NewIdempotencyKey())
	if err != nil || len(started) != 2 {
		t.Fatalf("the last two builds: %+v, %v", started, err)
	}
}

// formFor sends the form of the team for the targets and returns the page that answers.
func (h *apiHarness) formFor(t *testing.T, targets []string) string {
	t.Helper()
	h.send(t, "/workspace/switch", url.Values{"workspace": {apiID(h.team.ID)}})
	_, page := h.postFormBody(t, "/builds", h.form(t, url.Values{"target": targets}))
	return page
}

func TestFormStartsSeveralTargets(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	resp := h.postForm(t, "/builds", h.form(t, url.Values{"target": {"linux_x64", "web"}}))
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/builds#builds" {
		t.Fatalf("start = %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	builds, err := h.store.BuildsByWorkspace(t.Context(), h.workspaceID, store.BuildFilter{Limit: 10})
	if err != nil || !slices.Equal(targetsOf(builds), []string{"linux_x64", "web"}) {
		t.Fatalf("builds = %v, %v", targetsOf(builds), err)
	}
	// A refused form keeps every target that was chosen.
	resp, page := h.postFormBody(t, "/builds", h.form(t, url.Values{"target": {"linux_x64", "web"}, "ref": {"missing"}}))
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("a missing branch = %d", resp.StatusCode)
	}
	for _, want := range []string{`name="target" value="linux_x64" checked`, `name="target" value="web" checked`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page has no %s", want)
		}
	}
	if resp, page := h.postFormBody(t, "/builds", h.form(t, url.Values{"target": nil})); resp.StatusCode != http.StatusBadRequest || !strings.Contains(page, "Choose at least one target.") {
		t.Errorf("no target = %d", resp.StatusCode)
	}
}

func TestFormAddsATriggerForEachTarget(t *testing.T) {
	h := newBuildHarness(t, "", "enterprise")
	add := func(targets ...string) int {
		t.Helper()
		return h.postForm(t, "/builds/triggers", h.form(t, url.Values{"ref_kind": {"tag"}, "pattern": {"v*"}, "target": targets})).StatusCode
	}
	have := func(want ...string) {
		t.Helper()
		triggers, err := h.store.BuildTriggers(t.Context(), h.workspaceID)
		if err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, trigger := range triggers {
			got = append(got, trigger.Target)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("triggers for %v, want %v", got, want)
		}
	}
	if status := add("linux_x64", "web"); status != http.StatusSeeOther {
		t.Fatalf("add = %d", status)
	}
	have("linux_x64", "web")
	if status := add("windows_x64", "web"); status != http.StatusConflict {
		t.Fatalf("one that exists = %d", status)
	}
	have("linux_x64", "web")
	if status := add(); status != http.StatusBadRequest {
		t.Fatalf("no target = %d", status)
	}
}
