package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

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

func TestStartBuild(t *testing.T) {
	h := start(t, setup{})
	sent := h.starts()
	h.tab(1)
	h.wait("id:start-channel")
	h.Press("id:start-repository")
	h.Press("text:acme/site")
	h.Press("id:start-target")
	h.Press("text:Linux x64")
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
	h.wait("text:Queued · #5 · feature/x · ada")

	// The next run starts with the same choices.
	entries := map[string]string{}
	for _, key := range h.Storage().Keys() {
		entries[key], _ = h.Storage().GetItem(key)
	}
	later := start(t, setup{cloud: h.cloud, storage: entries})
	again := later.starts()
	later.wait("text:· #5 ·")
	later.tab(1)
	later.wait("id:start-repository >> text:acme/site")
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
	h.tab(1)
	h.Press("id:start-store")
	h.Press("id:start-build")
	h.wait("text:Android, app store")
	if len(*sent) != 1 || (*sent)[0].Channel != cloudapi.ChannelStore {
		t.Errorf("sent %+v", *sent)
	}
}

func TestStartRefusals(t *testing.T) {
	h := start(t, setup{})
	h.tab(1)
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
	h.tab(1)
	h.wait("id:start-channel")
	h.net.lose("/builds", true)
	h.Press("id:start-build")
	h.wait("id:start-problem >> text:will not start a second build")
	h.net.set(nil)
	h.Press("id:start-build")
	h.wait("id:build-page >> text:Queued")
	h.Back()
	h.wait("text:· #5 ·")
	if h.Exists("text:· #6 ·") {
		t.Error("a second build was started")
	}
}

// TestStartOnceAfterALimit meets a rate limit after the answer was lost. The limit says nothing about the first request, so the press after it must still find that build.
func TestStartOnceAfterALimit(t *testing.T) {
	h := start(t, setup{})
	h.tab(1)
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
	h.wait("text:· #5 ·")
	if h.Exists("text:· #6 ·") {
		t.Error("a second build was started")
	}
}

func TestStartOffline(t *testing.T) {
	h := start(t, setup{})
	h.tab(1)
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
	h.tab(1)
	h.wait("id:start-ref")
	proposes("develop")
	for name, branch := range map[string]string{"second": "trunk", "third": "main"} {
		h.Press("id:start-repository")
		h.Press("text:branches/" + name)
		proposes(branch)
	}
	h.Clear("id:start-ref")
	h.Type("id:start-ref", "mine")
	h.Press("id:start-repository")
	h.Press("text:branches/first")
	h.wait("id:start-repository >> text:branches/first")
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
			h.tab(1)
			h.wait("id:start-repository >> text:branches/second")
			ref(last)
			if last == "develop" {
				h.Press("id:start-repository")
				h.Press("text:branches/first")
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
		name string
		pool cloudapi.Pool
	}{{"iOS", cloudapi.PoolSelf}, {"Linux x64", ""}} {
		h.tab(1)
		h.Press("id:start-target")
		h.Press(fmt.Sprintf("id:start-target-%d", i))
		h.wait("id:start-target >> text:" + want.name)
		h.Press("id:start-build")
		h.wait("id:build-page >> text:Queued")
		if len(*sent) != i+1 || (*sent)[i].Pool != want.pool {
			t.Errorf("%s: sent %+v", want.name, *sent)
		}
	}
}
