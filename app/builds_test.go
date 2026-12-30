package main

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/cloudapi/sandbox"
)

func TestBuildsList(t *testing.T) {
	h := start(t, setup{})
	h.wait("text:· #1 ·")
	if got := len(h.Query("id:build-row")); got != 4 {
		t.Errorf("%d rows, want 4", got)
	}
	h.wait("label:/^notes, Android, Running, /")
	h.wait("text:Failed · #3 · feature/sync · ada")
	if h.Exists("id:stale") || h.Exists("id:suspended") || h.Exists("id:workspace") {
		t.Error("a list in order has a notice or a choice of one workspace")
	}
}

func TestBuildsFilters(t *testing.T) {
	h := start(t, setup{})
	h.wait("text:· #1 ·")
	h.Press("id:filter-failed")
	h.gone("text:· #4 ·")
	h.wait("text:· #3 ·")
	if h.Exists("text:· #1 ·") {
		t.Error("a build that did not fail is listed")
	}
	h.Press("id:filter-mine")
	h.wait("text:· #4 ·")
	if h.Exists("text:· #1 ·") {
		t.Error("bob's build is among ada's")
	}
	h.wait(`label:"Repository: All repositories"`)
	h.Press("id:repository")
	h.wait("id:repository-r2")
	h.Press("id:repository-r2")
	h.wait("id:empty-filter")
	h.wait(`label:"Repository: site"`)
	h.Press("id:show-all")
	h.wait("text:· #1 ·")
	h.wait("text:· #4 ·")
}

func TestBuildsLoadMore(t *testing.T) {
	cloud := team()
	for i := range 40 {
		cloud.AddBuild(cloudapi.BuildDetail{Build: cloudapi.Build{Workspace: "w1", Number: int64(5 + i), Repository: "acme/notes", Ref: "main", Target: "linux_x64", Status: cloudapi.BuildSucceeded, CreatedBy: "ada", CreatedAt: today}})
	}
	h := start(t, setup{cloud: cloud})
	h.wait("text:· #44 ·")
	h.net.set(func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("before") != "" {
			return nil, errLost
		}
		return nil, nil
	})
	h.ScrollTo("id:builds-list", core.Point{Y: 5000})
	h.wait("id:load-more")
	h.net.set(nil)
	h.Press("id:load-more")
	h.gone("id:load-more")
	h.ScrollTo("id:builds-list", core.Point{Y: 5000})
	h.wait("text:· #1 ·")
}

func TestBuildsEmpty(t *testing.T) {
	bare := func(role cloudapi.Role, repositories ...cloudapi.Repository) *sandbox.Server {
		cloud := sandbox.New("ada")
		cloud.Now = func() time.Time { return today }
		cloud.AddWorkspace(cloudapi.Workspace{WorkspaceRef: cloudapi.WorkspaceRef{ID: "w1", Name: "acme", Role: role}}, repositories, nil)
		return cloud
	}
	repository := cloudapi.Repository{ID: "r1", FullName: "acme/notes"}
	t.Run("no builds", func(t *testing.T) {
		h := start(t, setup{cloud: bare(cloudapi.RoleDeveloper, repository)})
		h.wait("id:no-builds")
		h.Press("id:start-first")
		h.wait("id:start-page")
	})
	t.Run("a viewer", func(t *testing.T) {
		h := start(t, setup{cloud: bare(cloudapi.RoleViewer, repository)})
		h.wait("id:no-builds")
		if h.Exists("id:start-first") {
			t.Error("a viewer can start a build")
		}
	})
	t.Run("no repository", func(t *testing.T) {
		h := start(t, setup{cloud: bare(cloudapi.RoleDeveloper)})
		h.wait("id:no-repository")
		h.Press("id:open-web")
		h.until("the browser opens", func() bool { return len(h.OpenedURLs) == 1 })
		if h.OpenedURLs[0] != defaultServer+"/builds" {
			t.Errorf("opened %s", h.OpenedURLs[0])
		}
	})
	t.Run("no workspace", func(t *testing.T) {
		h := start(t, setup{cloud: sandbox.New("ada")})
		h.wait("id:no-workspace")
		h.Press("id:sign-out")
		h.wait("id:welcome")
	})
}

func TestBuildsLoadingAndErrors(t *testing.T) {
	h := start(t, setup{answer: func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}})
	h.wait("id:skeleton")
	h = start(t, setup{offline: true, answer: lost})
	h.wait("id:failure >> text:You are offline.")
	h.online(true)
	h.wait("text:· #4 ·")
	if h.Exists("id:stale") {
		t.Error("the list is marked old after it loaded again")
	}
}

func TestBuildsRetry(t *testing.T) {
	h := start(t, setup{})
	h.wait("text:· #4 ·")
	h.net.refuse("/builds", http.StatusInternalServerError, cloudapi.CodeInternal, "")
	h.Press("id:filter-mine")
	h.wait("id:failure >> text:The server had a problem (req-7).")
	h.net.set(nil)
	h.Press("id:retry")
	h.wait("text:· #4 ·")
}

func TestBuildsSavedForOffline(t *testing.T) {
	h := start(t, setup{})
	h.wait("text:· #4 ·")
	entries := map[string]string{}
	h.until("the builds are saved", func() bool {
		for _, key := range h.Storage().Keys() {
			entries[key], _ = h.Storage().GetItem(key)
		}
		return entries[cachePrefix+"builds/w1"] != "" && entries[cachePrefix+"me"] != "" && entries[cachePrefix+"workspace/w1"] != ""
	})

	later := start(t, setup{cloud: h.cloud, storage: entries, offline: true, answer: lost})
	later.wait("text:· #4 ·")
	later.wait("id:stale >> text:You are offline. Updated ")
	later.openBuild("2")
	later.wait("id:build-page >> id:stale")
	if later.Exists("id:again") {
		t.Error("a build can be repeated without a connection")
	}
}

func TestBuildsFollowUnfinished(t *testing.T) {
	h := start(t, setup{})
	h.wait("text:Running · #4 ·")
	h.cloud.UpdateBuild("b4", func(b *cloudapi.BuildDetail) { b.Status = cloudapi.BuildSucceeded })
	h.Advance(listEvery)
	h.wait("text:Succeeded · #4 ·")
	before := h.net.count(http.MethodGet, "/builds")
	h.Advance(3 * listEvery)
	if after := h.net.count(http.MethodGet, "/builds"); after != before {
		t.Errorf("%d more requests after every build ended", after-before)
	}
}

func TestBuildsPullToRefresh(t *testing.T) {
	h := start(t, setup{})
	h.wait("text:Running · #4 ·")
	h.cloud.UpdateBuild("b4", func(b *cloudapi.BuildDetail) { b.Status = cloudapi.BuildFailed })
	h.PullToRefresh("id:builds-list")
	h.wait("text:Failed · #4 ·")
}

func TestSuspendedWorkspace(t *testing.T) {
	h := start(t, setup{})
	h.cloud.UpdateWorkspace("w1", func(w *cloudapi.Workspace) { w.Suspended = "payment" })
	h.wait("text:· #4 ·")
	h.PullToRefresh("id:builds-list")
	h.wait("id:suspended")
	h.tab(1)
	h.wait("id:start-suspended")
	if h.Enabled("id:start-build") {
		t.Error("a suspended workspace can start a build")
	}
}

func TestViewerCannotStart(t *testing.T) {
	cloud := sandbox.New("ada")
	cloud.Now = func() time.Time { return today }
	addTeam(cloud, cloudapi.RoleViewer)
	h := start(t, setup{cloud: cloud})
	h.wait("text:· #4 ·")
	h.tab(1)
	h.wait("id:usage-page")
	h.tab(0)
	h.openBuild("4")
	h.wait("text:91ab44d")
	if h.Exists("id:cancel") || h.Exists("id:again") {
		t.Error("a viewer can change a build")
	}
}

func TestWorkspaceSwitch(t *testing.T) {
	cloud := team()
	cloud.AddWorkspace(cloudapi.Workspace{WorkspaceRef: cloudapi.WorkspaceRef{ID: "w2", Name: "ada", Personal: true, Role: cloudapi.RoleOwner}}, []cloudapi.Repository{{ID: "r9", FullName: "ada/hello"}}, nil)
	cloud.AddBuild(cloudapi.BuildDetail{Build: cloudapi.Build{Workspace: "w2", Number: 77, Repository: "ada/hello", Ref: "main", Target: "web", Status: cloudapi.BuildSucceeded, CreatedBy: "ada", CreatedAt: today}})
	h := start(t, setup{cloud: cloud})
	h.wait("text:· #4 ·")
	h.wait(`label:"Workspace: acme"`)
	h.Press("id:workspace")
	h.wait("id:workspace-w2")
	h.Press("id:workspace-w2")
	h.wait("text:· #77 ·")
	if h.Exists("text:· #4 ·") {
		t.Error("the builds of the other workspace are still listed")
	}
	if id, _ := h.Storage().GetItem(cachePrefix + "workspace"); id != "w2" {
		t.Errorf("the choice is saved as %q", id)
	}
}

func TestMergeBuilds(t *testing.T) {
	page := func(next string, numbers ...int64) cloudapi.Page[cloudapi.Build] {
		p := cloudapi.Page[cloudapi.Build]{Next: next}
		for _, n := range numbers {
			p.Items = append(p.Items, cloudapi.Build{Number: n})
		}
		return p
	}
	for name, test := range map[string]struct{ before, answer, want cloudapi.Page[cloudapi.Build] }{
		"first load":        {page(""), page("7", 9, 8, 7), page("7", 9, 8, 7)},
		"one page":          {page("7", 9, 8, 7), page("8", 10, 9, 8), page("7", 10, 9, 8, 7)},
		"keeps older pages": {page("3", 9, 8, 7, 6, 5, 4, 3), page("8", 10, 9, 8), page("3", 10, 9, 8, 7, 6, 5, 4, 3)},
		"a gap":             {page("3", 5, 4, 3), page("8", 10, 9, 8), page("8", 10, 9, 8)},
		"the whole list":    {page("3", 5, 4, 3), page("", 6), page("", 6)},
		"nothing":           {page("3", 5, 4, 3), page(""), page("")},
	} {
		if got := mergeBuilds(test.before, test.answer); fmt.Sprint(got) != fmt.Sprint(test.want) {
			t.Errorf("%s: got %v, want %v", name, got, test.want)
		}
	}
}
