package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

// starts records what the app asks the server to start.
func (h *harness) starts() *[]cloudapi.StartBuild {
	var sent []cloudapi.StartBuild
	h.net.set(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/builds") {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			var b cloudapi.StartBuild
			if err := json.Unmarshal(body, &b); err != nil {
				return nil, err
			}
			sent = append(sent, b)
			r.Body = io.NopCloser(strings.NewReader(string(body)))
		}
		return nil, nil
	})
	return &sent
}

func TestStartFromFilteredRepository(t *testing.T) {
	h := start(t, setup{})
	h.wait("id:repository")
	h.choose("id:repository", "site")
	h.wait("id:clear-repository")
	h.newBuild()
	h.says("id:start-repository", "acme/site")
	h.Press("id:start-cancel")
	h.gone("id:start-page")
	h.Press("id:clear-repository")
	h.gone("id:clear-repository")
	h.wait(`text:/ #4$/`)
}

func TestStartWithManyTargets(t *testing.T) {
	h := start(t, setup{cloud: screenshotCloud()})
	h.newBuild()
	h.wait("id:start-platform")
	h.choose("id:start-platform", "Web")
	h.gone("id:start-channel")
	h.choose("id:start-platform", "iOS")
	h.wait("id:start-channel")
	h.says("id:start-platform", "iOS")
}

func TestStartBuild(t *testing.T) {
	h := start(t, setup{})
	sent := h.starts()
	h.newBuild()
	h.wait("id:start-channel")
	h.choose("id:start-repository", "acme/site")
	h.Press("id:target-linux_x64")
	h.gone("id:start-channel")
	h.Clear("id:start-ref")
	if h.Enabled("id:start-build") {
		t.Error("a build can start without a branch")
	}
	h.Type("id:start-ref", " feature/x ")
	h.Type("id:start-folder", "/apps/site/")
	h.Press("id:start-build")
	h.wait("id:build-page >> text:Queued")
	want := cloudapi.StartBuild{RepositoryID: "r2", Ref: "feature/x", Target: "linux_x64", AppDir: "apps/site"}
	if len(*sent) != 1 || (*sent)[0] != want {
		t.Errorf("sent %+v, want %+v", *sent, want)
	}
	h.Back()
	h.listed("5", "Queued", "feature/x", "ada")

	// The next run starts with the same choices.
	entries := map[string]string{}
	for _, key := range h.Storage().Keys() {
		entries[key], _ = h.Storage().GetItem(key)
	}
	later := start(t, setup{cloud: h.cloud, storage: entries})
	again := later.starts()
	later.wait(`text:/ #5$/`)
	later.newBuild()
	later.says("id:start-repository", "acme/site")
	later.until("the form is ready", func() bool { return later.Enabled("id:start-build") })
	later.Press("id:start-build")
	later.wait("id:build-page >> text:Queued")
	if len(*again) != 1 || (*again)[0] != want {
		t.Errorf("sent %+v, want %+v", *again, want)
	}
}

func TestStartForAStore(t *testing.T) {
	h := start(t, setup{})
	sent := h.starts()
	h.newBuild()
	h.wait("id:start-channel")
	h.Press("id:start-store")
	h.Press("id:start-build")
	h.wait("text:Android, app store")
	if len(*sent) != 1 || (*sent)[0].Channel != cloudapi.ChannelStore {
		t.Errorf("sent %+v", *sent)
	}
}

// TestStartAmongManyRepositories looks for a repository on its own page, as a menu would be too long.
func TestStartAmongManyRepositories(t *testing.T) {
	cloud := team()
	var many []cloudapi.Repository
	for i := range 20 {
		many = append(many, cloudapi.Repository{ID: fmt.Sprint("many", i), FullName: fmt.Sprint("ada/app", i)})
	}
	cloud.AddWorkspace(cloudapi.Workspace{WorkspaceRef: cloudapi.WorkspaceRef{ID: "w2", Name: "ada", Role: cloudapi.RoleOwner}}, many, []cloudapi.Target{{ID: "linux_x64", Name: "Linux", Pools: []cloudapi.Pool{cloudapi.PoolPlatform}}})
	h := start(t, setup{cloud: cloud})
	sent := h.starts()
	h.choose("id:workspace", "ada")
	h.newBuild()
	h.says("id:start-repository", "ada/app0")
	h.Press("id:start-repository")
	h.wait("id:repository-page")
	h.Type("id:repository-search", "nowhere")
	h.wait("id:repository-none")
	h.Clear("id:repository-search")
	h.Type("id:repository-search", "APP17")
	h.gone("id:repository-many3")
	h.Press("id:repository-many17")
	h.gone("id:repository-page")
	h.says("id:start-repository", "ada/app17")
	h.Press("id:start-build")
	h.wait("id:build-page")
	if len(*sent) != 1 || (*sent)[0].RepositoryID != "many17" {
		t.Errorf("sent %+v", *sent)
	}
}

func TestStartRefusals(t *testing.T) {
	h := start(t, setup{})
	h.newBuild()
	h.wait("id:start-channel")
	for code, says := range map[cloudapi.Code]string{
		cloudapi.CodeRefNotFound: "branch or tag does not exist", cloudapi.CodePlanRequired: "cannot build this", cloudapi.CodeBuildsExhausted: "no builds left this month",
		cloudapi.CodeRefAmbiguous: "A branch and a tag have this name", cloudapi.CodeTargetUnavailable: "No machine can build this target", cloudapi.CodeGitHubUnconfirmed: "GitHub did not confirm",
	} {
		h.net.refuse("/builds", http.StatusConflict, code, "")
		h.Press("id:start-build")
		h.wait("id:start-problem >> text:" + says)
		if h.Exists("text:$49") || h.Exists("text:Upgrade") {
			t.Errorf("%s: the app repeats what the server says about plans", code)
		}
	}
	// Changing the form takes the problem away.
	h.Type("id:start-ref", "2")
	h.gone("id:start-problem")
}

// TestStartOnce loses the answer of a started build. Pressing again must find that build rather than start another.
func TestStartOnce(t *testing.T) {
	h := start(t, setup{})
	h.newBuild()
	h.wait("id:start-channel")
	h.net.lose("/builds", true)
	h.Press("id:start-build")
	h.wait("id:start-problem >> text:will not start a second build")
	h.net.set(nil)
	h.Press("id:start-build")
	h.wait("id:build-page >> text:Queued")
	h.Back()
	h.wait(`text:/ #5$/`)
	if h.Exists(`text:/ #6$/`) {
		t.Error("a second build was started")
	}
}

// TestStartOnceAfterALimit meets a rate limit after the answer was lost. The limit says nothing about the first request, so the press after it must still find that build.
func TestStartOnceAfterALimit(t *testing.T) {
	h := start(t, setup{})
	h.newBuild()
	h.wait("id:start-channel")
	h.net.lose("/builds", true)
	h.Press("id:start-build")
	h.wait("id:start-problem >> text:will not start a second build")
	h.net.refuse("/builds", http.StatusTooManyRequests, cloudapi.CodeRateLimited, "")
	h.Press("id:start-build")
	h.wait("id:start-problem >> text:Too many requests")
	h.net.set(nil)
	h.Press("id:start-build")
	h.wait("id:build-page >> text:Queued")
	h.Back()
	h.wait(`text:/ #5$/`)
	if h.Exists(`text:/ #6$/`) {
		t.Error("a second build was started")
	}
}

// TestStartWithoutMachines says why nothing can start in a workspace no machine builds for.
func TestStartWithoutMachines(t *testing.T) {
	cloud := team()
	cloud.AddWorkspace(cloudapi.Workspace{WorkspaceRef: cloudapi.WorkspaceRef{ID: "w2", Name: "new", Role: cloudapi.RoleOwner}}, []cloudapi.Repository{{ID: "r3", FullName: "new/notes"}}, nil)
	h := start(t, setup{cloud: cloud, storage: map[string]string{cachePrefix + "of": cloud.User.ID + "@" + defaultServer, cachePrefix + "workspace": "w2"}})
	h.newBuild()
	h.wait("id:start-no-targets >> text:Connect one")
	if h.Enabled("id:start-build") {
		t.Error("a build can start with no machine for it")
	}
}

func TestStartOffline(t *testing.T) {
	h := start(t, setup{})
	h.newBuild()
	h.wait("id:start-channel")
	h.online(false)
	h.wait("id:start-page >> id:stale")
	if h.Enabled("id:start-build") {
		t.Error("a build can start without a connection")
	}
}

// TestStartProposesTheDefaultBranch changes the repository before and after the user types a branch.
func TestStartProposesTheDefaultBranch(t *testing.T) {
	cloud := team()
	pools := []cloudapi.Pool{cloudapi.PoolPlatform}
	cloud.AddWorkspace(cloudapi.Workspace{WorkspaceRef: cloudapi.WorkspaceRef{ID: "w2", Name: "branches", Role: cloudapi.RoleOwner}},
		[]cloudapi.Repository{{ID: "r3", FullName: "branches/first", DefaultBranch: "develop"}, {ID: "r4", FullName: "branches/second", DefaultBranch: "trunk"}, {ID: "r5", FullName: "branches/third"}},
		[]cloudapi.Target{{ID: "linux_x64", Name: "Linux", Pools: pools}})
	h := start(t, setup{cloud: cloud, storage: map[string]string{cachePrefix + "of": cloud.User.ID + "@" + defaultServer, cachePrefix + "workspace": "w2"}})
	proposes := func(branch string) {
		t.Helper()
		h.until("the form proposes "+branch, func() bool { return h.Find("id:start-ref").Text == branch })
	}
	h.wait("id:no-builds")
	h.newBuild()
	h.wait("id:start-ref")
	proposes("develop")
	for name, branch := range map[string]string{"second": "trunk", "third": "main"} {
		h.choose("id:start-repository", "branches/"+name)
		proposes(branch)
	}
	h.Clear("id:start-ref")
	h.Type("id:start-ref", "mine")
	h.choose("id:start-repository", "branches/first")
	h.says("id:start-repository", "branches/first")
	proposes("mine")
	// The branch of another repository's default is one like any other here.
	h.Clear("id:start-ref")
	h.Type("id:start-ref", "main")
	proposes("main")
}

// TestStartRemembersTheBranch starts from the choices of the last build.
func TestStartRemembersTheBranch(t *testing.T) {
	for name, last := range map[string]string{"typed": "v1", "default": "develop"} {
		t.Run(name, func(t *testing.T) {
			cloud := team()
			cloud.AddWorkspace(cloudapi.Workspace{WorkspaceRef: cloudapi.WorkspaceRef{ID: "w2", Name: "branches", Role: cloudapi.RoleOwner}},
				[]cloudapi.Repository{{ID: "r3", FullName: "branches/first", DefaultBranch: "trunk"}, {ID: "r4", FullName: "branches/second", DefaultBranch: "develop"}},
				[]cloudapi.Target{{ID: "linux_x64", Name: "Linux", Pools: []cloudapi.Pool{cloudapi.PoolPlatform}}})
			h := start(t, setup{cloud: cloud, storage: map[string]string{cachePrefix + "of": cloud.User.ID + "@" + defaultServer, cachePrefix + "workspace": "w2",
				cachePrefix + "start/w2": `{"repository_id":"r4","ref":"` + last + `","target":"linux_x64"}`}})
			ref := func(want string) {
				t.Helper()
				h.until("the branch is "+want, func() bool { return h.Find("id:start-ref").Text == want })
			}
			h.wait("id:no-builds")
			h.newBuild()
			h.says("id:start-repository", "branches/second")
			ref(last)
			if last == "develop" {
				h.choose("id:start-repository", "branches/first")
				ref("trunk")
				return
			}
			h.Clear("id:start-ref")
			h.Type("id:start-ref", "v2")
			ref("v2")
		})
	}
}

// TestStartOnOwnMachines builds a target that only the workspace's own machines offer. The server refuses it for the machines of NSGo Cloud.
func TestStartOnOwnMachines(t *testing.T) {
	cloud := team()
	cloud.AddWorkspace(cloudapi.Workspace{WorkspaceRef: cloudapi.WorkspaceRef{ID: "w2", Name: "macs", Role: cloudapi.RoleOwner}}, []cloudapi.Repository{{ID: "r3", FullName: "macs/notes"}},
		[]cloudapi.Target{{ID: "ios", Name: "iOS", Pools: []cloudapi.Pool{cloudapi.PoolSelf}}, {ID: "linux_x64", Name: "Linux", Pools: []cloudapi.Pool{cloudapi.PoolPlatform, cloudapi.PoolSelf}}})
	h := start(t, setup{cloud: cloud, storage: map[string]string{cachePrefix + "of": cloud.User.ID + "@" + defaultServer, cachePrefix + "workspace": "w2"}})
	sent := h.starts()
	h.wait("id:no-builds")
	for i, want := range []struct {
		id   string
		pool cloudapi.Pool
	}{{"ios", cloudapi.PoolSelf}, {"linux_x64", ""}, {"linux_x64", cloudapi.PoolSelf}} {
		h.newBuild()
		h.Press("id:target-" + want.id)
		h.until(want.id+" is chosen", func() bool { return h.Find("id:target-" + want.id).Props.Checked })
		if want.id == "linux_x64" {
			h.wait("id:start-pool")
			if want.pool == cloudapi.PoolSelf {
				h.choose("id:start-pool", "Your build hosts")
			}
		}
		h.Press("id:start-build")
		h.wait("id:build-page >> text:Queued")
		if len(*sent) != i+1 || (*sent)[i].Pool != want.pool {
			t.Errorf("%s: sent %+v", want.id, *sent)
		}
		h.Back()
	}
}

// TestCloseWhileItStarts closes the sheet before the server answers. The build starts all the same, and the user stays where they are.
func TestCloseWhileItStarts(t *testing.T) {
	h := start(t, setup{})
	h.newBuild()
	h.wait("id:start-channel")
	release := make(chan struct{})
	h.net.set(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPost {
			<-release
		}
		return nil, nil
	})
	h.Press("id:start-build")
	h.until("the request is on its way", func() bool { return h.net.count(http.MethodPost, "/builds") == 1 })
	if h.Enabled("id:start-build") {
		t.Error("the same build can start twice")
	}
	h.Press("id:start-cancel")
	h.gone("id:start-page")
	close(release)
	h.listed("5", "Queued")
	h.Advance(time.Second)
	if h.Exists("id:build-page") {
		t.Error("the build opened although its sheet was closed")
	}
	h.newBuild()
	h.wait("id:start-channel")
	h.until("the form can start another", func() bool { return h.Enabled("id:start-build") })
}

// TestStartWithoutMachinesLeft comes back to a workspace whose last machine is gone. The target of the last build must not start another.
func TestStartWithoutMachinesLeft(t *testing.T) {
	cloud := team()
	cloud.AddWorkspace(cloudapi.Workspace{WorkspaceRef: cloudapi.WorkspaceRef{ID: "w2", Name: "new", Role: cloudapi.RoleOwner}}, []cloudapi.Repository{{ID: "r3", FullName: "new/notes"}}, nil)
	h := start(t, setup{cloud: cloud, storage: map[string]string{cachePrefix + "of": cloud.User.ID + "@" + defaultServer, cachePrefix + "workspace": "w2",
		cachePrefix + "start/w2": `{"repository_id":"r3","ref":"main","target":"linux_x64"}`}})
	h.newBuild()
	h.wait("id:start-no-targets")
	h.until("the form has the last choices", func() bool { return h.Find("id:start-ref").Text == "main" })
	if h.Enabled("id:start-build") {
		t.Error("a build can start with no machine for it")
	}
}

// TestFailureAfterClosing closes the sheet before the server refuses the build. The user hears of it, and a build that may have started is asked for again.
func TestFailureAfterClosing(t *testing.T) {
	h := start(t, setup{})
	begin := func(answer func(*http.Request) (*http.Response, error)) {
		t.Helper()
		release := make(chan struct{})
		h.net.set(func(r *http.Request) (*http.Response, error) {
			if r.Method != http.MethodPost {
				return nil, nil
			}
			<-release
			return answer(r)
		})
		before := h.net.count(http.MethodPost, "/builds")
		h.Press("id:start-build")
		h.until("the request is on its way", func() bool { return h.net.count(http.MethodPost, "/builds") > before })
		h.Press("id:start-cancel")
		h.gone("id:start-page")
		close(release)
	}
	told := func(why string) func() bool {
		return func() bool {
			a := h.Alerts()
			return len(a) == 1 && a[0].Title == "New build" && strings.Contains(a[0].Message, why)
		}
	}

	h.newBuild()
	h.wait("id:start-channel")
	h.Clear("id:start-ref")
	h.Type("id:start-ref", "gone")
	begin(func(r *http.Request) (*http.Response, error) {
		return response(r, http.StatusConflict, `{"error":{"code":"ref_not_found","message":"no"}}`), nil
	})
	h.until("the user hears why", told("does not exist"))
	h.newBuild()
	h.until("the form starts again", func() bool { return h.Find("id:start-ref").Text == "main" && !h.Exists("id:start-problem") })

	h.Clear("id:start-ref")
	h.Type("id:start-ref", "feature/x")
	begin(func(r *http.Request) (*http.Response, error) {
		if _, err := h.net.next.RoundTrip(r); err != nil {
			return nil, err
		}
		return nil, errLost
	})
	h.until("the user hears that nobody knows", told("will not start a second build"))
	h.net.set(nil)
	h.newBuild()
	h.wait("id:start-problem")
	h.Press("id:start-build")
	h.wait("id:build-page >> text:Queued")
	h.wait("text:feature/x")
	h.Back()
	h.listed("5")
	if h.Exists(`text:/ #6$/`) {
		t.Error("a second build was started")
	}
}

// TestSheetInTheDark holds the cards of the sheet, notices included, apart from its page. iOS colors its own list.
func TestSheetInTheDark(t *testing.T) {
	h := start(t, setup{os: core.OSAndroid, dark: true})
	h.newBuild()
	h.wait("id:start-channel")
	h.net.refuse("/builds", http.StatusConflict, cloudapi.CodeRefNotFound, "")
	h.Press("id:start-build")
	h.wait("id:start-problem")
	sheet := h.Find("id:start-page").Style.Background
	for _, row := range []string{"id:start-build", "id:start-problem", "id:target-linux_x64"} {
		if card := h.Find(row).Parent.Style.Background; card == sheet || card == 0 {
			t.Errorf("%s stands on %v in a page of %v", row, card, sheet)
		}
	}
}

// TestBackOnTheSheet goes back from the repositories to the form, and from the form to the builds.
func TestBackOnTheSheet(t *testing.T) {
	cloud := team()
	var many []cloudapi.Repository
	for i := range 20 {
		many = append(many, cloudapi.Repository{ID: fmt.Sprint("many", i), FullName: fmt.Sprint("ada/app", i)})
	}
	cloud.AddWorkspace(cloudapi.Workspace{WorkspaceRef: cloudapi.WorkspaceRef{ID: "w2", Name: "ada", Role: cloudapi.RoleOwner}}, many, []cloudapi.Target{{ID: "linux_x64", Name: "Linux", Pools: []cloudapi.Pool{cloudapi.PoolPlatform}}})
	h := start(t, setup{os: core.OSAndroid, cloud: cloud, storage: map[string]string{cachePrefix + "of": cloud.User.ID + "@" + defaultServer, cachePrefix + "workspace": "w2"}})
	h.newBuild()
	h.wait(`label:"Repository: ada/app0"`)
	h.Press("id:start-repository")
	h.wait("id:repository-page")
	h.Back()
	h.gone("id:repository-page")
	h.wait("id:start-page")
	h.Back()
	h.gone("id:start-page")
	h.wait("id:builds-page")
}

// TestEndsAboveTheHomeIndicator scrolls pages without a tab bar to their ends.
func TestEndsAboveTheHomeIndicator(t *testing.T) {
	size := core.Size{Width: 375, Height: 360}
	h := start(t, setup{size: size, safe: core.Edges{Top: 47, Bottom: 34}, version: core.OSVersion{Major: 18}})
	longLog(h.cloud, 200, 120)
	h.wait("id:builds-page-scroll")
	h.PullToRefresh("id:builds-page-scroll")
	above := func(selector string) {
		t.Helper()
		h.until(selector+" is above the home indicator", func() bool {
			found := h.Query(selector)
			return len(found) == 1 && found[0].WindowFrame().Origin.Y+found[0].WindowFrame().Size.Height <= size.Height-34
		})
	}
	h.newBuild()
	h.wait("id:start-channel")
	h.Scroll("id:start-page-scroll", 5000)
	above("id:start-build")
	h.Press("id:start-cancel")
	h.gone("id:start-page")
	h.openLog("5")
	h.wait(`text:"line 200"`)
	above("id:log-state")
	h.Type("id:log-search", "line")
	h.until("only what was found shows", func() bool { return !h.Exists("id:log-state") })
	above(`text:"line 200"`)
}
