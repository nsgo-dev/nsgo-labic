package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/buildhost"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func (b *buildHarness) sync(t *testing.T, token string, req buildhost.SyncRequest) (int, buildhost.SyncResponse) {
	t.Helper()
	body, _ := json.Marshal(req)
	post, _ := http.NewRequest(http.MethodPost, b.server.URL+buildhost.SyncPath, bytes.NewReader(body))
	post.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(post)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out buildhost.SyncResponse
	if resp.StatusCode == http.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
	}
	return resp.StatusCode, out
}

func (b *buildHarness) mustSync(t *testing.T, token string, req buildhost.SyncRequest) buildhost.SyncResponse {
	t.Helper()
	status, resp := b.sync(t, token, req)
	if status != http.StatusOK {
		t.Fatalf("sync = %d", status)
	}
	return resp
}

func (b *buildHarness) platformHost(t *testing.T) (store.BuildHost, string) {
	t.Helper()
	token, hash, err := NewBuildHostToken()
	if err != nil {
		t.Fatal(err)
	}
	host, err := b.store.CreateBuildHost(context.Background(), store.BuildHost{Name: "mac-1", OS: store.OSMacOS}, hash, b.clock)
	if err != nil {
		t.Fatal(err)
	}
	return host, token
}

func (b *buildHarness) startTarget(t *testing.T, changes url.Values) store.Build {
	t.Helper()
	if resp := b.postForm(t, "/builds", b.form(t, changes)); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("start %v = %d", changes, resp.StatusCode)
	}
	return b.latest(t)
}

// iosTarget is the box for iOS builds. Provisioning profiles have their own.
const iosTarget = `name="target" value="ios"`

func TestPlatformHostRunsAppleBuilds(t *testing.T) {
	ctx := context.Background()
	h := newBuildHarness(t, "", "starter")
	if _, page := h.get(t, "/builds/new"); strings.Contains(page, iosTarget) {
		t.Fatal("iOS is offered without a Mac")
	}
	h.app.now = func() time.Time { return h.clock }
	host, token := h.platformHost(t)
	if _, page := h.get(t, "/builds/new"); !strings.Contains(page, iosTarget) || strings.Contains(page, `name="pool"`) {
		t.Fatal("iOS is not offered, or own hosts are")
	}
	first := h.startTarget(t, url.Values{"target": {"ios"}, "channel": {"store"}, "signing": {"optional"}})
	if first.HostOS != store.OSMacOS || first.Channel != "store" || first.CreditsPerMinute != 6 || first.Status != store.BuildQueued {
		t.Fatalf("build = %+v", first)
	}
	second := h.startTarget(t, url.Values{"target": {"macos_universal"}})
	if len(h.machines.launched) != 0 {
		t.Fatal("the launcher took an Apple build")
	}

	if status, _ := h.sync(t, "guess", buildhost.SyncRequest{Slots: 1}); status != http.StatusUnauthorized {
		t.Fatalf("unknown host = %d", status)
	}
	if status, _ := h.sync(t, token, buildhost.SyncRequest{Slots: maxHostSlots + 1}); status != http.StatusBadRequest {
		t.Fatalf("too many slots = %d", status)
	}
	resp := h.mustSync(t, token, buildhost.SyncRequest{Slots: 1})
	if len(resp.Launch) != 1 || resp.Launch[0].URL != "http://runner.test" || resp.Launch[0].MaxMinutes != first.MaxMinutes {
		t.Fatalf("sync = %+v", resp)
	}
	machine := resp.Launch[0]
	if _, err := h.store.ClaimBuild(ctx, hashToken(machine.LaunchToken), "session", h.clock); err != nil {
		t.Fatal(err)
	}
	if resp = h.mustSync(t, token, buildhost.SyncRequest{Slots: 1, Running: []string{machine.ID}}); len(resp.Launch)+len(resp.Stop) != 0 {
		t.Fatalf("a busy host got %+v", resp)
	}

	// Cancelling makes the host stop the machine. The slot stays taken until the
	// host reports that the machine is gone.
	if resp := h.postForm(t, "/builds/"+strconv.FormatInt(first.ID, 10)+"/cancel", h.form(t, nil)); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("cancel = %d", resp.StatusCode)
	}
	resp = h.mustSync(t, token, buildhost.SyncRequest{Slots: 1, Running: []string{machine.ID}})
	if len(resp.Stop) != 1 || resp.Stop[0] != machine.ID || len(resp.Launch) != 0 {
		t.Fatalf("after cancelling = %+v", resp)
	}
	resp = h.mustSync(t, token, buildhost.SyncRequest{Slots: 1, Ended: []string{machine.ID}})
	if len(resp.Launch) != 1 {
		t.Fatalf("after the machine ended = %+v", resp)
	}
	if done, err := h.store.BuildByID(ctx, h.workspaceID, first.ID); err != nil || !done.RunnerReleased {
		t.Fatalf("build = %+v, %v", done, err)
	}

	// A build gets another machine when its own ends without claiming it, and ends as a platform fault after the third.
	for attempt := 1; ; attempt++ {
		if again := h.mustSync(t, token, buildhost.SyncRequest{Slots: 1, Ended: []string{resp.Launch[0].ID}}); len(again.Launch) != 0 {
			t.Fatalf("no pause after attempt %d", attempt)
		}
		build, _ := h.store.BuildByID(ctx, h.workspaceID, second.ID)
		if attempt == maxBuildLaunches {
			if build.Status != store.BuildError || build.BilledCredits != 0 {
				t.Fatalf("build = %+v", build)
			}
			break
		}
		if build.Status != store.BuildQueued || build.HostID != 0 || build.LaunchAttempts != attempt {
			t.Fatalf("after attempt %d: %+v", attempt, build)
		}
		h.clock = h.clock.Add(5 * time.Minute)
		last := resp.Launch[0]
		if resp = h.mustSync(t, token, buildhost.SyncRequest{Slots: 1}); len(resp.Launch) != 1 || resp.Launch[0].ID == last.ID {
			t.Fatalf("after attempt %d the host got %+v", attempt, resp)
		}
		if _, err := h.store.ClaimBuild(ctx, hashToken(last.LaunchToken), "late", h.clock); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("an old machine claimed the build: %v", err)
		}
	}

	// An operator revokes a host in the database; maintenance ends its builds.
	third := h.startTarget(t, url.Values{"target": {"ios"}})
	h.mustSync(t, token, buildhost.SyncRequest{Slots: 1})
	if _, err := h.store.RevokeBuildHost(ctx, 0, host.ID, h.clock); err != nil {
		t.Fatal(err)
	}
	if status, _ := h.sync(t, token, buildhost.SyncRequest{Slots: 1}); status != http.StatusUnauthorized {
		t.Fatalf("revoked host = %d", status)
	}
	if err := h.app.MaintainBuilds(ctx); err != nil {
		t.Fatal(err)
	}
	if build, _ := h.store.BuildByID(ctx, h.workspaceID, third.ID); build.Status != store.BuildError || !build.RunnerReleased {
		t.Fatalf("build = %+v", build)
	}
}

func TestSelfHostedBuilds(t *testing.T) {
	ctx := context.Background()
	h := newBuildHarness(t, "", "starter")
	add := url.Values{"name": {"office-mac"}, "os": {"macos"}}
	if resp := h.postForm(t, "/workspace/hosts", h.form(t, add)); resp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("add a host on Starter = %d", resp.StatusCode)
	}
	if err := h.store.SetWorkspacePlan(ctx, h.workspaceID, "enterprise"); err != nil {
		t.Fatal(err)
	}
	if resp := h.postForm(t, "/workspace/hosts", h.form(t, url.Values{"name": {"x"}, "os": {"plan9"}})); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown system = %d", resp.StatusCode)
	}
	resp, body := h.postFormBody(t, "/workspace/hosts", h.form(t, add))
	match := regexp.MustCompile(`<pre class="code" id="host-token">([^<\s]+)</pre>`).FindStringSubmatch(body)
	if resp.StatusCode != http.StatusOK || match == nil {
		t.Fatalf("add a host = %d, no token on the page", resp.StatusCode)
	}
	token := match[1]
	if _, page := h.get(t, "/workspace"); strings.Contains(page, token) || !strings.Contains(page, "office-mac") {
		t.Fatal("the token is shown again, or the host is not listed")
	}

	// The platform has no Mac, so only the workspace's own hosts can build iOS.
	if resp := h.postForm(t, "/builds", h.form(t, url.Values{"target": {"ios"}})); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("platform iOS build = %d", resp.StatusCode)
	}
	build := h.startTarget(t, url.Values{"target": {"ios"}, "pool": {"self"}})
	if build.Pool != store.PoolSelf || build.CreditsPerMinute != 0 {
		t.Fatalf("build = %+v", build)
	}
	_, platform := h.platformHost(t)
	if resp := h.mustSync(t, platform, buildhost.SyncRequest{Slots: 1}); len(resp.Launch) != 0 {
		t.Fatal("a platform host took a self-hosted build")
	}
	launched := h.mustSync(t, token, buildhost.SyncRequest{Slots: 1})
	if len(launched.Launch) != 1 || launched.Launch[0].URL != h.cfg.BaseURL {
		t.Fatalf("sync = %+v", launched)
	}

	hosts, err := h.store.BuildHosts(ctx, h.workspaceID)
	if err != nil || len(hosts) != 1 {
		t.Fatalf("hosts = %+v, %v", hosts, err)
	}
	if resp := h.postForm(t, "/workspace/hosts/"+strconv.FormatInt(hosts[0].ID, 10)+"/revoke", h.form(t, nil)); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("revoke = %d", resp.StatusCode)
	}
	if got := h.latest(t); got.Status != store.BuildError || !got.RunnerReleased {
		t.Fatalf("build = %+v", got)
	}
}

func TestStoreChannelNeedsAStoreTarget(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	for _, form := range []url.Values{
		{"target": {"web"}, "channel": {"store"}},
		{"target": {"linux_x64"}, "channel": {"steam"}},
	} {
		if resp := h.postForm(t, "/builds", h.form(t, form)); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%v = %d", form, resp.StatusCode)
		}
	}
}
