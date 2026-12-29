package server

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func pushOf(ref, commit string) map[string]any {
	payload := map[string]any{
		"ref": ref, "after": strings.Repeat("f", 40), "deleted": commit == "",
		"repository":   map[string]any{"id": 101, "full_name": "acme/one", "private": true},
		"installation": map[string]any{"id": 10},
	}
	if commit != "" {
		payload["head_commit"] = map[string]any{"id": commit}
	}
	return payload
}

func TestBuildOnPush(t *testing.T) {
	h := buildHarnessWith(t, "", "starter", func(b *config.Builds) { b.CommitStatus = true })
	ctx := context.Background()
	for name, form := range map[string]url.Values{
		"kind":    {"ref_kind": {"note"}, "pattern": {"v*"}},
		"pattern": {"ref_kind": {"tag"}, "pattern": {"[v"}},
		"target":  {"ref_kind": {"tag"}, "pattern": {"v*"}, "target": {"amiga"}},
		"channel": {"ref_kind": {"tag"}, "pattern": {"v*"}, "target": {"web"}, "channel": {"store"}},
	} {
		if resp := h.postForm(t, "/builds/triggers", h.form(t, form)); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("bad %s = %d", name, resp.StatusCode)
		}
	}
	for _, form := range []url.Values{
		{"ref_kind": {"tag"}, "pattern": {"v*"}, "target": {"windows_x64"}, "channel": {"store"}},
		{"ref_kind": {"branch"}, "pattern": {"main"}},
	} {
		if resp := h.postForm(t, "/builds/triggers", h.form(t, form)); resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("add trigger = %d", resp.StatusCode)
		}
	}
	if resp := h.postForm(t, "/builds/triggers", h.form(t, url.Values{"ref_kind": {"branch"}, "pattern": {"main"}})); resp.StatusCode != http.StatusConflict {
		t.Fatalf("the same trigger again = %d", resp.StatusCode)
	}

	delivery := 0
	count := func() int {
		builds, err := h.store.BuildsByWorkspace(ctx, h.workspaceID, store.BuildFilter{Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		return len(builds)
	}
	push := func(ref, commit string) int {
		t.Helper()
		before := count()
		delivery++
		if resp, _ := h.postWebhook(t, "push", "push-"+strconv.Itoa(delivery), pushOf(ref, commit)); resp.StatusCode != http.StatusAccepted {
			t.Fatalf("webhook = %d", resp.StatusCode)
		}
		return count() - before
	}
	commit := strings.Repeat("c", 40)
	for ref, want := range map[string]int{"refs/heads/dev": 0, "refs/heads/v1": 0, "refs/tags/main": 0, "refs/tags/v1/beta": 0, "refs/notes/v1": 0} {
		if got := push(ref, commit); got != want {
			t.Errorf("%s started %d builds", ref, got)
		}
	}
	if push("refs/heads/main", "") != 0 {
		t.Fatal("deleting a branch started a build")
	}
	if push("refs/tags/v1.0", commit) != 1 {
		t.Fatal("the tag did not start a build")
	}
	build := h.latest(t)
	if build.CommitSHA != commit || build.Ref != "v1.0" || build.RefKind != store.RefTag || build.Target != "windows_x64" || build.Channel != "store" || !build.OnPush || build.CreatedBy != "alice" {
		t.Fatalf("build = %+v", build)
	}
	h.app.endBuild(ctx, build.ID, store.BuildFailed, "secret detail")
	if want := []string{"acme/one@c nsgo-cloud/windows_x64-store pending", "acme/one@c nsgo-cloud/windows_x64-store failure"}; !slices.Equal(h.github.statuses, want) {
		t.Fatalf("statuses = %q", h.github.statuses)
	}
	// A repeated delivery starts nothing.
	before := count()
	h.postWebhook(t, "push", "push-"+strconv.Itoa(delivery), pushOf("refs/tags/v1.0", commit))
	if count() != before {
		t.Fatal("a repeated delivery started a build")
	}
	if push("refs/heads/main", commit) != 1 {
		t.Fatal("the branch did not start a build")
	}

	// The access of the trigger's maker is checked for every push.
	repos := h.github.repos["alice-token"][10]
	h.github.repos["alice-token"][10] = []githubclient.Repo{}
	if push("refs/heads/main", commit) != 0 {
		t.Fatal("a trigger outlived its maker's access")
	}
	h.github.repos["alice-token"][10] = repos
	if err := h.store.SetWorkspacePlan(ctx, h.workspaceID, "free"); err != nil {
		t.Fatal(err)
	}
	if push("refs/heads/main", commit) != 0 {
		t.Fatal("a push built a private repository on the free plan")
	}
	events, _ := h.store.WorkspaceEvents(ctx, h.workspaceID, 0, 50)
	reasons := ""
	for _, event := range events {
		if event.Action == "build_refused" && event.Actor == githubActor {
			reasons += event.Subject + "\n"
		}
	}
	if !strings.Contains(reasons, "cannot read the repository") || !strings.Contains(reasons, "need a paid plan") {
		t.Fatalf("refusals = %s", reasons)
	}

	triggers, _ := h.store.BuildTriggers(ctx, h.workspaceID)
	path := "/builds/triggers/" + strconv.FormatInt(triggers[0].ID, 10) + "/delete"
	if got := h.asUser(t, "mallory", 3).send(t, path, nil); got != http.StatusNotFound {
		t.Fatalf("mallory deleted a trigger: %d", got)
	}
	if got := h.send(t, path, nil); got != http.StatusSeeOther {
		t.Fatalf("delete = %d", got)
	}
}

func TestPushIsIgnoredWithoutBuilds(t *testing.T) {
	h := repoHarness(t, func(cfg *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	if resp, _ := h.postWebhook(t, "push", "p1", pushOf("refs/heads/main", strings.Repeat("c", 40))); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("webhook = %d", resp.StatusCode)
	}
}
