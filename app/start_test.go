package main

import (
	"encoding/json"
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
