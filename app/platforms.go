package main

import (
	_ "embed"
	"strings"
	"sync"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/icons/lucide"
)

// The marks of Android, Linux and GitHub are from Simple Icons, whose license is beside them. They stay their owners' trademarks and only name what a build is for and who signs in.
var (
	//go:embed assets/android.svg
	androidSource []byte
	//go:embed assets/linux.svg
	linuxSource []byte
	//go:embed assets/windows.svg
	windowsSource []byte
	//go:embed assets/github.svg
	githubSource []byte

	androidSVG = sync.OnceValue(func() *core.SVG { return core.MustParseSVG(androidSource) })
	linuxSVG   = sync.OnceValue(func() *core.SVG { return core.MustParseSVG(linuxSource) })
	windowsSVG = sync.OnceValue(func() *core.SVG { return core.MustParseSVG(windowsSource) })
	githubSVG  = sync.OnceValue(func() *core.SVG { return core.MustParseSVG(githubSource) })
)

// platformOf is how the system a target such as "linux_arm64" is for shows: as an SF Symbol where Apple's system has one, and an icon elsewhere. Apple's systems show as their devices, as Apple's logo may not mark what others make.
func platformOf(target string) (symbol string, icon func() *core.SVG) {
	system, _, _ := strings.Cut(target, "_")
	switch system {
	case "ios":
		return "iphone", lucide.Smartphone
	case "macos":
		return "laptopcomputer", lucide.Laptop
	case "watchos":
		return "applewatch", lucide.Watch
	case "tvos":
		return "appletv.fill", lucide.Tv
	case "android":
		return "", androidSVG
	case "linux":
		return "", linuxSVG
	case "windows":
		return "", windowsSVG
	case "web":
		return "globe", lucide.Globe
	}
	return "questionmark.square", lucide.Box
}
