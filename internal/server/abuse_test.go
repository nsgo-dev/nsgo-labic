package server

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func TestSuspendedWorkspaceDoesNotBuild(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	ctx := context.Background()
	h.start(t)
	h.start(t)
	queued := h.start(t)
	if err := h.store.SuspendWorkspace(ctx, h.workspaceID, "Unusual activity."); err != nil {
		t.Fatal(err)
	}
	if resp := h.postForm(t, "/builds", h.form(t, nil)); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("build = %d", resp.StatusCode)
	}
	h.app.cfg.Support = testSupport
	for _, path := range []string{"/builds", "/billing"} {
		if _, page := h.get(t, path); !strings.Contains(page, "Unusual activity.") || !strings.Contains(page, ">Contact support</a>") {
			t.Fatalf("%s does not lead a suspended workspace to support", path)
		}
	}
	if _, page := h.postFormBody(t, "/builds", h.form(t, nil)); strings.Count(page, ">Contact support</a>") != 2 {
		t.Fatal("the refusal does not lead to support")
	}
	if err := h.app.MaintainBuilds(ctx); err != nil {
		t.Fatal(err)
	}
	if open, _ := h.store.OpenBuilds(ctx); len(open) != 0 || len(h.machines.launched) != 2 || len(h.machines.destroyed) != 2 {
		t.Fatalf("open = %+v, launched %d, destroyed %d", open, len(h.machines.launched), len(h.machines.destroyed))
	}
	if build := h.latest(t); build.ID != queued.ID || build.Status != store.BuildCancelled {
		t.Fatalf("queued build = %+v", build)
	}
	if resp, page := h.get(t, "/builds"); resp.StatusCode != http.StatusOK || !strings.Contains(page, "Unusual activity.") {
		t.Fatalf("page = %d", resp.StatusCode)
	}
	if err := h.store.SuspendWorkspace(ctx, h.workspaceID, ""); err != nil {
		t.Fatal(err)
	}
	h.start(t)
}

func TestFreeBuildsNeedAnOldAccount(t *testing.T) {
	h := buildHarnessWith(t, "", "", func(b *config.Builds) { b.FreeAccountDays = 30 })
	h.app.now = func() time.Time { return h.clock }
	ctx := context.Background()
	h.github.repos["alice-token"][10][0].Private = false
	user, _ := h.store.UserByLogin(ctx, "alice")
	try := func() int { return h.postForm(t, "/builds", h.form(t, nil)).StatusCode }
	if got := try(); got != http.StatusForbidden {
		t.Fatalf("unknown age = %d", got)
	}
	for age, want := range map[int]int{29: http.StatusForbidden, 31: http.StatusSeeOther} {
		if err := h.store.SetGitHubCreatedAt(ctx, user.ID, h.clock.AddDate(0, 0, -age)); err != nil {
			t.Fatal(err)
		}
		if got := try(); got != want {
			t.Errorf("%d days = %d, want %d", age, got, want)
		}
	}
	if err := h.store.SetGitHubCreatedAt(ctx, user.ID, h.clock); err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetWorkspacePlan(ctx, h.workspaceID, "starter"); err != nil {
		t.Fatal(err)
	}
	if got := try(); got != http.StatusSeeOther {
		t.Fatalf("paid plan = %d", got)
	}
}

func TestFreeBuildsLeaveMachinesToPaidPlans(t *testing.T) {
	h := buildHarnessWith(t, "", "", func(b *config.Builds) { b.MaxRunners = 2 })
	ctx := context.Background()
	h.github.repos["alice-token"][10][0].Private = false
	other, err := h.store.CreateWorkspace(ctx, 1, "Other", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetWorkspacePlan(ctx, other.ID, "team"); err != nil {
		t.Fatal(err)
	}
	paid := url.Values{"workspace": {strconv.FormatInt(other.ID, 10)}}
	if resp := h.postForm(t, "/builds", h.form(t, paid)); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("paid build = %d", resp.StatusCode)
	}
	if free := h.start(t); free.Status != store.BuildQueued {
		t.Fatalf("the free build took the last machines: %s", free.Status)
	}
	h.postForm(t, "/builds", h.form(t, paid))
	if len(h.machines.launched) != 2 {
		t.Fatalf("launched = %d", len(h.machines.launched))
	}
}

func TestFormsAreLimited(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	h.app.formLimiter = newRateLimiter(1, 2, 10)
	for i, want := range []int{http.StatusBadRequest, http.StatusBadRequest, http.StatusTooManyRequests} {
		resp := h.postForm(t, "/builds", h.form(t, url.Values{"ref": {"--x"}}))
		if resp.StatusCode != want {
			t.Fatalf("request %d = %d", i, resp.StatusCode)
		}
		if want == http.StatusTooManyRequests && resp.Header.Get("Retry-After") == "" {
			t.Fatal("no Retry-After")
		}
	}
}

func TestFreePlanHasNoAppleBuilds(t *testing.T) {
	h := newBuildHarness(t, "", "")
	h.github.repos["alice-token"][10][0].Private = false
	h.platformHost(t)
	if _, page := h.get(t, "/builds/new"); strings.Contains(page, iosTarget) || !strings.Contains(page, `value="linux_x64"`) {
		t.Fatal("the free plan offers iOS, or no Linux")
	}
	if resp := h.postForm(t, "/builds", h.form(t, url.Values{"target": {"ios"}})); resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("iOS build = %d", resp.StatusCode)
	}
}
