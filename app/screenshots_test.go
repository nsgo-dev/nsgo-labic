package main

import (
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
)

// TestScreenshots walks through the main screens in both languages, light and dark. Under nsgo test -target it saves a picture of each. A phone shows one app a test process, so all of it is one run.
func TestScreenshots(t *testing.T) {
	h := start(t, setup{os: core.OSAndroid, cloud: demoCloud(func() time.Time { return today })})
	shot := func(string) {}
	each := func(walk func()) {
		for _, language := range []string{"en", "zh-Hans"} {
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
				shot = func(name string) {
					h.Advance(400 * time.Millisecond)
					h.Screenshot(language + "/" + look + "/" + name)
				}
				walk()
			}
		}
	}
	each(func() {
		h.tab(0)
		h.wait("text:· #1282 ·")
		shot("builds")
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
		h.tab(1)
		h.wait("id:start-channel")
		shot("start")
		h.tab(usageTab)
		h.wait("id:left-builds")
		shot("usage")
		h.tab(settingsTab)
		h.wait("id:appearance")
		shot("settings")
	})
	h.Press("id:sign-out")
	h.Answer(1)
	each(func() {
		h.wait("id:sign-in")
		shot("welcome")
		h.Press("id:pair")
		h.wait("id:pair-page")
		shot("pair")
		h.Back()
	})
}
