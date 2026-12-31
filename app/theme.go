package main

import (
	"github.com/nsgo-dev/nsgo/core"
)

// The app's own colors, past the roles that every theme of NSGo has.
var (
	// colorPage is the page of plain text, whose Background is the gray that groups of rows stand on.
	colorPage = core.ThemeColor("page")
	// A sheet's page and rows, which the system lifts off a dark page.
	colorSheet     = core.ThemeColor("sheet")
	colorSheetRows = core.ThemeColor("sheetRows")
)

func onIOS(cx *core.Scope) bool { return core.Untracked(cx, cx.Env().OS) == core.OSIOS }

// onGlass reports whether the system is iOS 26 or later, whose bars and buttons are glass and whose cards are rounder. NSGo takes an unknown version for a new one, and so does this.
func onGlass(cx *core.Scope) bool {
	v := core.Untracked(cx, cx.Env().OSVersion)
	return onIOS(cx) && (v.Major == 0 || v.Major >= 26)
}

// setTheme gives the app UIKit's own colors, by the names UIKit has for them, and the purple of the app's mark as its tint.
func setTheme(cx *core.Scope) {
	t := core.DefaultTheme()
	light, dark := &t.Light, &t.Dark
	// systemGroupedBackground, secondarySystemGroupedBackground, label, secondaryLabel and separator.
	light.Background, light.Surface, light.Text, light.TextMuted, light.Border = core.RGB(0xf2f2f7), core.RGB(0xffffff), core.RGB(0x000000), core.RGBA(0x3c3c43, 0.6), core.RGBA(0x3c3c43, 0.29)
	dark.Background, dark.Surface, dark.Text, dark.TextMuted, dark.Border = core.RGB(0x000000), core.RGB(0x1c1c1e), core.RGB(0xffffff), core.RGBA(0xebebf5, 0.6), core.RGBA(0x545458, 0.6)
	light.Accent, light.AccentHover, light.AccentPressed, light.AccentText = core.RGB(0x6d4aea), core.RGB(0x5f3ddb), core.RGB(0x5231c6), core.RGB(0xffffff)
	dark.Accent, dark.AccentHover, dark.AccentPressed, dark.AccentText = core.RGB(0xa78bfa), core.RGB(0xb7a0fb), core.RGB(0x957bdf), core.RGB(0x0b0b12)
	// systemGreen, systemRed and systemOrange.
	light.Success, light.Danger, light.Warning = core.RGB(0x34c759), core.RGB(0xff3b30), core.RGB(0xff9500)
	dark.Success, dark.Danger, dark.Warning = core.RGB(0x30d158), core.RGB(0xff453a), core.RGB(0xff9f0a)
	light.Selection, light.Focus = light.Accent.Faded(0.22), light.Accent.Faded(0.55)
	dark.Selection, dark.Focus = dark.Accent.Faded(0.22), dark.Accent.Faded(0.55)
	for name, c := range map[string][2]core.Color{
		// systemBackground, tertiaryLabel, separator and systemFill.
		"page": {core.RGB(0xffffff), core.RGB(0x000000)}, "faint": {core.RGBA(0x3c3c43, 0.3), core.RGBA(0xebebf5, 0.3)}, "line": {light.Border, dark.Border},
		"track": {core.RGBA(0x787880, 0.2), core.RGBA(0x787880, 0.36)}, "accentFill": {light.Accent, dark.Accent},
		// The grouped backgrounds of the elevated level.
		"sheet": {core.RGB(0xf2f2f7), core.RGB(0x1c1c1e)}, "sheetRows": {core.RGB(0xffffff), core.RGB(0x2c2c2e)},
	} {
		light.SetColor(name, c[0])
		dark.SetColor(name, c[1])
	}
	cx.SetTheme(t)
}
