package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"

	"github.com/nsgo-dev/nsgo-labic/app/locales"
	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/cloudapi/sandbox"
)

func TestBuildsList(t *testing.T) {
	h := start(t, setup{})
	h.wait(`text:/ #1$/`)
	if got := len(h.Query("id:build-row")); got != 4 {
		t.Errorf("%d rows, want 4", got)
	}
	h.wait("label:/^notes #4, Android, main, Running, .*, ada$/")
	h.listed("3", "Failed", "feature/sync", "ada")
	if h.Exists("id:stale") || h.Exists("id:suspended") || h.Exists("id:workspace") {
		t.Error("a list in order has a notice or a choice of one workspace")
	}
}

func TestBuildsFilters(t *testing.T) {
	h := start(t, setup{})
	h.wait(`text:/ #1$/`)
	h.filter(3)
	h.gone(`text:/ #4$/`)
	h.wait(`text:/ #3$/`)
	if h.Exists(`text:/ #1$/`) {
		t.Error("a build that did not fail is listed")
	}
	h.filter(1)
	h.wait(`text:/ #4$/`)
	if h.Exists(`text:/ #1$/`) {
		t.Error("bob's build is among ada's")
	}
	h.wait(`label:"Repository: All repositories"`)
	h.choose("id:repository", "site")
	h.wait("id:empty-filter")
	h.wait(`label:"Repository: site"`)
	h.Press("id:show-all")
	h.wait(`text:/ #1$/`)
	h.wait(`text:/ #4$/`)
}

func TestBuildsLoadMore(t *testing.T) {
	cloud := team()
	for i := range 40 {
		cloud.AddBuild(cloudapi.BuildDetail{Build: cloudapi.Build{Workspace: "w1", Number: int64(5 + i), Repository: "acme/notes", Ref: "main", Target: "linux_x64", Status: cloudapi.BuildSucceeded, CreatedBy: "ada", CreatedAt: today}})
	}
	h := start(t, setup{cloud: cloud})
	h.wait(`text:/ #44$/`)
	h.net.set(func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("before") != "" {
			return nil, errLost
		}
		return nil, nil
	})
	h.ScrollTo("id:builds-page-scroll", core.Point{Y: 5000})
	h.wait("id:load-more")
	h.net.set(nil)
	h.Press("id:load-more")
	h.gone("id:load-more")
	h.ScrollTo("id:builds-page-scroll", core.Point{Y: 5000})
	h.wait(`text:/ #1$/`)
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
	h.wait("id:loading")
	h = start(t, setup{offline: true, answer: lost})
	h.wait("id:failure >> text:You are offline.")
	h.online(true)
	h.wait(`text:/ #4$/`)
	if h.Exists("id:stale") {
		t.Error("the list is marked old after it loaded again")
	}
}

func TestBuildsRetry(t *testing.T) {
	h := start(t, setup{})
	h.wait(`text:/ #4$/`)
	h.net.refuse("/builds", http.StatusInternalServerError, cloudapi.CodeInternal, "")
	h.filter(1)
	h.wait("id:failure >> text:The server had a problem (req-7).")
	h.net.set(nil)
	h.Press("id:retry")
	h.wait(`text:/ #4$/`)
}

func TestBuildsSavedForOffline(t *testing.T) {
	h := start(t, setup{})
	h.wait(`text:/ #4$/`)
	entries := map[string]string{}
	h.until("the builds are saved", func() bool {
		for _, key := range h.Storage().Keys() {
			entries[key], _ = h.Storage().GetItem(key)
		}
		return entries[cachePrefix+"builds/w1"] != "" && entries[cachePrefix+"me"] != "" && entries[cachePrefix+"workspace/w1"] != ""
	})

	later := start(t, setup{cloud: h.cloud, storage: entries, offline: true, answer: lost})
	later.wait(`text:/ #4$/`)
	later.wait("id:stale >> text:You are offline. Updated ")
	later.openBuild("2")
	later.wait("id:build-page >> id:stale")
	if later.Exists("id:again") {
		t.Error("a build can be repeated without a connection")
	}
}

func TestBuildsFollowUnfinished(t *testing.T) {
	h := start(t, setup{})
	h.listed("4", "Running")
	h.cloud.UpdateBuild("b4", func(b *cloudapi.BuildDetail) { b.Status = cloudapi.BuildSucceeded })
	h.Advance(listEvery)
	h.listed("4", "Succeeded")
	before := h.net.count(http.MethodGet, "/builds")
	h.Advance(3 * listEvery)
	if after := h.net.count(http.MethodGet, "/builds"); after != before {
		t.Errorf("%d more requests after every build ended", after-before)
	}
}

func TestBuildsPullToRefresh(t *testing.T) {
	h := start(t, setup{})
	h.listed("4", "Running")
	h.cloud.UpdateBuild("b4", func(b *cloudapi.BuildDetail) { b.Status = cloudapi.BuildFailed })
	h.PullToRefresh("id:builds-page-scroll")
	h.listed("4", "Failed")
}

func TestSuspendedWorkspace(t *testing.T) {
	h := start(t, setup{})
	h.cloud.UpdateWorkspace("w1", func(w *cloudapi.Workspace) { w.Suspended = "payment" })
	h.wait(`text:/ #4$/`)
	h.PullToRefresh("id:builds-page-scroll")
	h.wait("id:suspended")
	h.newBuild()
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
	h.wait(`text:/ #4$/`)
	if h.Exists("id:new-build") {
		t.Error("a viewer is offered a new build")
	}
	h.tab(usageTab)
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
	h.wait(`text:/ #4$/`)
	h.wait(`label:"Workspace, acme"`)
	h.choose("id:workspace", "ada")
	h.wait(`text:/ #77$/`)
	if h.Exists(`text:/ #4$/`) {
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

func TestGroupsOf(t *testing.T) {
	m := locales.In("en")
	at := func(number int64, status cloudapi.BuildStatus, created time.Time) cloudapi.Build {
		return cloudapi.Build{ID: fmt.Sprint(number), Number: number, Status: status, CreatedAt: created}
	}
	utc := func(day, hour, minute int) time.Time { return time.Date(2026, 12, day, hour, minute, 0, 0, time.UTC) }
	builds := []cloudapi.Build{
		at(9, cloudapi.BuildSucceeded, utc(29, 0, 10)), at(8, cloudapi.BuildRunning, utc(28, 23, 55)), at(7, cloudapi.BuildFailed, utc(28, 23, 50)),
		at(6, cloudapi.BuildSucceeded, utc(27, 16, 0)), at(5, cloudapi.BuildCancelled, utc(20, 12, 0)), at(4, cloudapi.BuildSucceeded, time.Date(2025, 12, 28, 12, 0, 0, 0, time.UTC)),
	}
	tokyo := time.FixedZone("UTC+9", 9*3600)
	for name, test := range map[string]struct {
		now     time.Time
		grouped bool
		want    string
	}{
		"before midnight":      {utc(28, 23, 59), true, "Active 8; Today 9 7; Yesterday 6; Dec 20 5; Dec 28, 2025 4"},
		"after midnight":       {utc(29, 0, 11), true, "Active 8; Today 9; Yesterday 7; Dec 27 6; Dec 20 5; Dec 28, 2025 4"},
		"where it is later":    {utc(29, 0, 11).In(tokyo), true, "Active 8; Today 9 7; Yesterday 6; Dec 20 5; Dec 28, 2025 4"},
		"without the groups":   {utc(29, 0, 11), false, " 9 8 7 6 5 4"},
		"a clock that is late": {utc(20, 13, 0), true, "Active 8; Today 9 7 6 5; Dec 28, 2025 4"},
	} {
		var got []string
		for _, g := range groupsOf(m, "en", builds, test.now, test.grouped) {
			words := g.title
			for _, b := range g.builds {
				words += " " + b.ID
			}
			got = append(got, words)
		}
		if got := strings.Join(got, "; "); got != test.want {
			t.Errorf("%s: got %q, want %q", name, got, test.want)
		}
	}
	if got := groupsOf(m, "en", nil, today, true); len(got) != 0 {
		t.Errorf("no builds make %d groups", len(got))
	}
}

// TestBuildsAtMidnight leaves the list open until the next day.
func TestBuildsAtMidnight(t *testing.T) {
	cloud := team()
	h := start(t, setup{cloud: cloud, next: cloud.Transport(), now: time.Date(2026, 12, 29, 23, 58, 0, 0, time.UTC)})
	h.wait("id:builds-group >> text:Today")
	h.wait("id:builds-group >> text:Active")
	h.Advance(4 * time.Minute)
	h.wait("id:builds-group >> text:Yesterday")
	h.gone("id:builds-group >> text:Today")
	h.wait("id:builds-group >> text:Active")
}

// TestBuildMenu presses a build long. What it offers is what its page and the filter do.
func TestBuildMenu(t *testing.T) {
	h := start(t, setup{})
	h.listed("1")
	h.LongPress("text:/ #1$/")
	h.ChoosePopup("Show only site")
	h.gone("text:/ #4$/")
	h.wait("text:/ #1$/")
	h.wait(`label:"Repository: site"`)
	h.LongPress("text:/ #1$/")
	for _, item := range h.PopupMenu {
		if strings.HasPrefix(item.Label, "Show only") {
			t.Error("the menu offers the filter that is on")
		}
	}
	h.ChoosePopup("Log")
	h.wait("id:log-page")
	h.Back()
	h.wait("id:build-page")
}

// TestDaysWithoutTitles filters by failed builds, which stand in one group. An older one says its day.
func TestDaysWithoutTitles(t *testing.T) {
	cloud := team()
	for i, at := range []time.Time{today.AddDate(0, 0, -1), today.AddDate(0, 0, -9)} {
		cloud.AddBuild(cloudapi.BuildDetail{Build: cloudapi.Build{ID: fmt.Sprint("old", i), Workspace: "w1", Number: int64(11 + i), Repository: "acme/notes", Ref: "main", Target: "linux_x64", Status: cloudapi.BuildFailed, CreatedBy: "ada", CreatedAt: at}})
	}
	h := start(t, setup{cloud: cloud})
	h.listed("12", "9:30")
	h.filter(3)
	h.listed("11", "Yesterday")
	h.listed("12", "Dec 20")
	h.listed("3", "1 hr. ago")
}

// TestBuildMenuOnAndroid presses a build long and then shortly, which opens it.
func TestBuildMenuOnAndroid(t *testing.T) {
	h := start(t, setup{os: core.OSAndroid})
	h.listed("1")
	h.LongPress("text:/ #1$/")
	h.Press("text:Show only site")
	h.gone("text:/ #4$/")
	h.gone("text:Show only site")
	if h.Exists("id:build-page") {
		t.Error("a long press opened the build too")
	}
	h.openBuild("1")
}

// TestStaleInBothLanguages reads what went wrong and when the builds were loaded as two sentences.
func TestStaleInBothLanguages(t *testing.T) {
	h := start(t, setup{locale: "zh-Hans"})
	h.wait(`text:/ #4$/`)
	h.net.set(lost)
	h.PullToRefresh("id:builds-page-scroll")
	h.wait("text:/^无法连接服务器。上次更新：/")
	h.setup.locale = "en"
	h.SetEnvironment(h.setup.environment())
	h.wait("text:/^The server cannot be reached. Updated /")
}
