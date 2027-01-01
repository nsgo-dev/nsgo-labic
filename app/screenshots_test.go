package main

import (
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/cloudapi/sandbox"
)

// target is the phone of nsgo test -target, and an iPhone in a test without one.
func target() core.OS {
	if runtime.GOOS == "android" {
		return core.OSAndroid
	}
	return core.OSIOS
}

// screens goes through the app and calls shot on each of its screens. The harness has screenshotCloud.
func (h *harness) screens(shot func(name string)) {
	h.t.Helper()
	h.tab(0)
	h.listed("1282")
	shot("builds")
	h.tab(1)
	h.wait("id:repo-11")
	shot("repositories")
	h.tab(0)
	h.openBuild("1284")
	h.wait("id:live >> text:link weather")
	shot("build-running")
	h.Back()
	h.openBuild("1283")
	h.wait("id:excerpt")
	shot("build-failed")
	h.Press("id:excerpt")
	h.wait("text:conflictOf")
	shot("log")
	h.Back()
	h.wait("id:build-page")
	h.Back()
	h.openBuild("1282")
	h.wait("text:Notes-1.8.2-arm64.apk")
	shot("build-succeeded")
	h.Back()
	h.newBuild()
	h.wait("id:start-channel")
	shot("start")
	h.Press("id:start-cancel")
	h.gone("id:start-page")
	h.tab(releasesTab)
	h.wait("id:releases-page")
	shot("releases")
	h.openUsage()
	h.wait("id:left-builds")
	shot("usage")
	h.Back()
	h.wait("id:notify-ended")
	shot("settings")
	h.Press("id:devices")
	h.wait("id:devices-page >> text:/^(This device|本机|このデバイス)$/")
	shot("devices")
	h.Back()
	h.Press("id:delete")
	h.wait("id:delete-account")
	shot("delete")
	h.Back()

	// A workspace without builds, and one without machines whose only build waits for an approval.
	h.tab(0)
	h.choose("id:workspace", "ada")
	h.wait("id:no-builds")
	shot("builds-empty")
	h.filter(3)
	h.wait("id:empty-filter")
	shot("builds-filter")
	h.choose("id:workspace", "new")
	h.openBuild("7")
	h.wait("id:approve")
	shot("build-approval")
	h.Back()
	h.newBuild()
	h.wait("id:start-no-targets")
	shot("start-no-machine")
	h.Press("id:start-cancel")
	h.gone("id:start-page")
	h.choose("id:workspace", "acme")
}

// signedOutScreens is screens for whoever is not signed in.
func (h *harness) signedOutScreens(shot func(name string)) {
	h.t.Helper()
	h.wait("id:sign-in")
	shot("welcome")
	h.Press("id:pair")
	h.wait("id:pair-page")
	shot("pair")
	h.Back()
}

// screenshotCloud is the demo's server with a workspace that nothing can build for.
func screenshotCloud() *sandbox.Server {
	cloud := demoCloud(func() time.Time { return today })
	cloud.PushPlatforms = []string{"ios", "android"}
	cloud.AddWorkspace(cloudapi.Workspace{WorkspaceRef: cloudapi.WorkspaceRef{ID: "3", Name: "new", Role: cloudapi.RoleOwner}}, []cloudapi.Repository{{ID: "31", FullName: "new/notes"}}, nil)
	cloud.AddBuild(cloudapi.BuildDetail{
		Build:      cloudapi.Build{Number: 7, Workspace: "3", Repository: "new/notes", Ref: "v1.8.3", CommitSHA: "4e8a07c1d9", Target: "ios", Channel: cloudapi.ChannelStore, Status: cloudapi.BuildAwaitingApproval, CreatedBy: "lin", CreatedAt: today.Add(-4 * time.Minute)},
		SignedWith: []string{"Apple certificate: Apple Distribution: New GmbH (7Q4XK2M9TD)", "Profile: iOS app: Notes App Store", "NOTES_SYNC_KEY"},
	})
	return cloud
}

// TestScreenshots walks through the main screens in every language, light and dark. Under nsgo test -target it saves a picture of each. A phone shows one app a test process, so all of it is one run.
func TestScreenshots(t *testing.T) {
	h := start(t, setup{os: target(), cloud: screenshotCloud(), options: []nsgotest.Option{nsgotest.Push()}})
	each := func(walk func(shot func(string))) {
		for _, language := range []string{"en", "zh-Hans", "ja"} {
			for _, dark := range []bool{false, true} {
				h.setup.locale, h.setup.dark = language, dark
				h.SetEnvironment(h.setup.environment())
				look := "light"
				if dark {
					look = "dark"
				}
				if err := h.Storage().SetItem("appearance", persisted(look)); err != nil {
					t.Fatal(err)
				}
				walk(func(name string) {
					h.Advance(400 * time.Millisecond)
					h.Screenshot(language + "/" + look + "/" + name)
				})
			}
		}
	}
	each(h.screens)
	h.tab(settingsTab)
	h.Press("id:sign-out")
	h.Answer(1)
	each(h.signedOutScreens)
}

// TestLargestText walks through the screens with the largest text of iOS on a large and a small phone. No text may leave the window at its sides, and no icon the room it has beside one.
func TestLargestText(t *testing.T) {
	for _, size := range []core.Size{{Width: 414, Height: 896}, {Width: 375, Height: 667}} {
		for _, language := range []string{"en", "zh-Hans", "ja"} {
			t.Run(fmt.Sprint(size.Width, " ", language), func(t *testing.T) {
				h := start(t, setup{cloud: screenshotCloud(), size: size, scale: 3.1, locale: language, version: core.OSVersion{Major: 18}, options: []nsgotest.Option{nsgotest.Push(), nsgotest.TextEngine(nsgotest.PlatformTextEngine())}})
				fits := func(name string) {
					h.Advance(400 * time.Millisecond)
					var look func(n *nsgotest.LayoutNode)
					look = func(n *nsgotest.LayoutNode) {
						if n.Hidden {
							return
						}
						if left, right := n.Frame.Origin.X, n.Frame.Origin.X+n.Frame.Size.Width; n.View.Kind == nsgotest.KindText && n.View.Text != "" && (left < -1 || right > size.Width+1) {
							t.Errorf("%s: %q goes from %v to %v", name, n.View.Text, left, right)
						}
						for _, child := range n.Children {
							if a, b := n.Frame, child.Frame; child.View.Kind == nsgotest.KindCanvas && (b.Origin.X < a.Origin.X-1 || b.Origin.X+b.Size.Width > a.Origin.X+a.Size.Width+1) {
								t.Errorf("%s: an icon %v points wide has room for %v", name, b.Size.Width, a.Size.Width)
							}
							look(child)
						}
					}
					look(h.LayoutTree())
				}
				h.screens(fits)
				h.tab(settingsTab)
				h.Press("id:sign-out")
				h.Answer(1)
				h.signedOutScreens(fits)
			})
		}
	}
}
