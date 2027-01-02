package main

import (
	"time"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/ui"

	"github.com/nsgo-dev/nsgo-labic/app/locales"
)

// pad is the margin at the sides of a page of text, UIKit's for the window's width, so the content lines up with the system's titles.
func pad(cx *core.Scope) core.Points {
	if cx.Env().Window().Width >= 414 {
		return 20
	}
	return 16
}

// onSheet says that a scope is on a sheet, whose page the system draws lighter in the dark.
var onSheet = core.NewKey("onSheet", false)

// group is related rows of a list. iOS draws it, on a sheet too, and elsewhere it stands on a card.
func group(cx *core.Scope, rows ...core.Node) ui.FormSection {
	s := ui.FormSection{Children: rows}
	switch {
	case onIOS(cx):
	case onSheet.Use(cx):
		s.CardStyle.Background = colorSheetRows
	default:
		s.CardStyle.Background = core.ColorSurface
	}
	return s
}

// mainButton makes a page's most important buttons as wide as the page.
var mainButton = core.Style{Width: core.Pct(100)}

// centered is for the texts of a view that centers them. Without the limit such a text is as wide as its longest word, and a long one, as the name of a server, leaves the window at both sides.
var centered = core.Style{TextAlign: core.TextAlignCenter, MaxWidth: core.Pct(100)}

func background(cx *core.Scope) func() core.Style {
	colors := ui.ColorsOf(cx)
	return func() core.Style { return core.Style{Background: colors.Background()} }
}

// page is a page of a stack.
type page struct {
	title string
	// titleFunc is a title that is not known from the start, in the place of title.
	titleFunc func() string
	testID    string
	back      func()
	leading   []core.Node
	trailing  []core.Node
	// symbols are what iOS shows for trailing, in the same order and number.
	symbols func() []core.HeaderSymbol
	search  *core.HeaderSearch
	// inline is a first page with its title in the bar, such as a sheet's.
	inline bool
	// plain is a page of text without groups of rows.
	plain bool
	// more loads what follows the end of the list, which loadingMore says is on its way.
	more        func()
	loadingMore func() bool
}

// large reports whether the page starts with iOS's large title.
func (p page) large(cx *core.Scope) bool { return p.back == nil && !p.inline && onIOS(cx) }

// scrolling is the page as a list of children: groups of rows and what stands between them.
func (p page) scrolling(cx *core.Scope, refresh func(), refreshing func() bool, children ...core.Node) base.NavPage {
	var list core.Ref
	return p.with(cx, &list, ui.FormList{
		Ref: &list, TestID: p.testID + "-scroll", OnRefresh: refresh, Refreshing: refreshing, OnLoadMore: p.more, LoadingMore: p.loadingMore,
		Behavior:     core.ScrollBehavior{KeyboardDismissMode: core.KeyboardDismissOnDrag, KeyboardShouldPersistTaps: core.KeyboardTapsHandled},
		ContentStyle: core.Style{Width: core.Pct(100), MaxWidth: core.Pt(720), AlignSelf: core.AlignCenter},
		Children:     children,
	})
}

// alone is a page outside the tabs, with nothing before or after it.
func alone(cx *core.Scope, p page, children ...core.Node) core.Node {
	return base.NewNav(cx, route{}).Stack(core.Style{FlexGrow: 1}, func(cx *core.Scope, _ route, _ func() int) base.NavPage {
		return p.scrolling(cx, nil, nil, children...)
	})
}

// with is the page with content that scrolls by itself in scroll.
func (p page) with(cx *core.Scope, scroll *core.Ref, content ...core.Node) base.NavPage {
	m := locales.For(cx)
	nav := base.NavPage{Title: p.title, TitleFunc: p.titleFunc, TestID: p.testID, Children: content, HeaderLargeTitle: p.large(cx)}
	if onSheet.Use(cx) {
		nav.Style.Background = colorSheet
	}
	if p.plain {
		nav.Style.Background = colorPage
	}
	// Buttons on glass stand out by themselves.
	if !onGlass(cx) {
		nav.HeaderStyle.TintColor = core.ColorAccent
	}
	return ui.NavPage(cx, nav,
		ui.NavHeader{OnBack: p.back, BackLabel: m.Back(), Leading: p.leading, Trailing: p.trailing, Symbols: p.symbols, Search: p.search, Scroll: scroll})
}

// pageRoom is the height between a page's header and what covers its end, less what stands above, for a message to be in the middle of. Lists and pages that refresh give their content no height of their own.
func pageRoom(cx *core.Scope, above core.Points) func() core.Points {
	env := cx.Env()
	insets := core.InsetsFunc(cx)
	return func() core.Points {
		in := insets()
		return max(env.Window().Height-in.Top-max(in.Bottom, ui.TabBarInset(cx), env.KeyboardHeight())-above-32, 0)
	}
}

// glyph is an SF Symbol on Apple's platforms and its Lucide counterpart elsewhere.
func glyph(name string, svg func() *core.SVG, size core.Points, color core.Color) core.Icon {
	return core.Icon{SVGFunc: svg, Symbol: &core.Symbol{Name: name}, Style: core.Style{FontSize: size, Color: color, FlexShrink: core.NoShrink}}
}

// stateRow is a row that starts with a build's state as a symbol. The words beside it say the same.
func stateRow(look func() statusLook) ui.FormRow {
	return ui.FormRow{Icon: func() *core.SVG { return look().icon() }, SymbolFunc: func() string { return look().symbol }, IconColorFunc: func() core.Color { return look().color }, IconVariant: ui.FormRowIconPlain}
}

// message fills the room of what could not be shown, such as an empty list or a page that did not load.
type message struct {
	symbol string
	icon   func() *core.SVG
	title  string
	body   string
	testID string
	action core.Node
	// room is the height the message is in the middle of, such as pageRoom's. Without one it takes its own.
	room func() core.Points
}

func (e message) Render(*core.Scope) core.Node {
	middle := centered
	children := []core.Node{glyph(e.symbol, e.icon, 52, core.ColorTextMuted), core.Text{Content: e.title, Role: core.RoleHeader, Style: core.Style{FontSize: 22, LineHeight: 28, FontWeight: ui.Bold, Margin: core.Edges{Top: 14}}.Merge(middle)}}
	if e.body != "" {
		children = append(children, core.Text{Content: e.body, Style: core.Style{FontSize: 17, LineHeight: 22, Color: core.ColorTextMuted, Margin: core.Edges{Top: 3}}.Merge(middle)})
	}
	if e.action != nil {
		children = append(children, core.View{Style: core.Style{Margin: core.Edges{Top: 16}}, Children: []core.Node{e.action}})
	}
	return core.View{TestID: e.testID, Style: core.Style{AlignItems: core.AlignCenter, JustifyContent: core.JustifyCenter, Padding: core.Symmetric(24, 24)}, StyleFunc: func() core.Style {
		if e.room == nil {
			return core.Style{}
		}
		return core.Style{MinHeight: core.Pt(e.room())}
	}, Children: children}
}

// notice is a line about the state of what it stands above.
type notice struct {
	symbol string
	icon   func() *core.SVG
	color  core.Color
	text   func() string
	testID string
	action core.Node
	// bare is a notice within a row.
	bare bool
}

func (n notice) Render(cx *core.Scope) core.Node {
	if !n.bare {
		cx.Announce(core.Untracked(cx, n.text))
		return group(cx, ui.FormRow{Icon: n.icon, Symbol: n.symbol, IconColor: n.color, IconVariant: ui.FormRowIconPlain, TitleFunc: n.text, Control: n.action, TestID: n.testID})
	}
	children := []core.Node{glyph(n.symbol, n.icon, 18, n.color),
		core.Text{ContentFunc: n.text, LiveRegion: core.LiveRegionPolite, Style: core.Style{FontSize: 15, LineHeight: 20, FlexGrow: 1, FlexShrink: core.Shrink(1), MinWidth: core.Pt(0)}}}
	if n.action != nil {
		children = append(children, n.action)
	}
	return core.View{TestID: n.testID, Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 10}, Children: children}
}

// trouble is a notice about what went wrong.
func trouble(testID string, text func() string) notice {
	return notice{symbol: "exclamationmark.circle.fill", icon: lucide.CircleAlert, color: core.ColorDanger, testID: testID, text: text}
}

// loading turns in the middle of the room of what is on its way.
func loading(cx *core.Scope, room func() core.Points) core.Node {
	return core.View{TestID: "loading", Style: core.Style{AlignItems: core.AlignCenter, JustifyContent: core.JustifyCenter}, StyleFunc: func() core.Style { return core.Style{MinHeight: core.Pt(room())} },
		Children: []core.Node{busySign(locales.For(cx).Loading())}}
}

// busySign turns while something is under way.
func busySign(label string) core.Node {
	return ui.Spinner{Variant: ui.SpinnerSpokes, Size: 20, Label: label}
}

// state is how a remote value stands, whatever its type.
type state struct {
	known, loading bool
	at             time.Time
	err            error
}

func (r *remote[T]) stands() state {
	l := r.get()
	return state{known: l.known, loading: l.loading, at: l.at, err: l.err}
}

// guarded shows a value once it is known, a turning sign before, and what went wrong if it never arrived. Above an old value it says how old it is.
func (h *home) guarded(cx *core.Scope, stands func() state, retry func(), show func(cx *core.Scope) core.Node) core.Node {
	return core.Group{
		h.stale(cx, stands, retry),
		core.Show{When: func() bool { return stands().known }, Then: show, Else: func(cx *core.Scope) core.Node {
			return core.Show{When: func() bool { return stands().err != nil && !stands().loading }, Then: func(cx *core.Scope) core.Node {
				return h.failure(cx, stands().err, retry)
			}, Else: func(cx *core.Scope) core.Node {
				return loading(cx, pageRoom(cx, 0))
			}}
		}},
	}
}

func (h *home) failure(cx *core.Scope, err error, retry func()) core.Node {
	m := locales.For(cx)
	e := message{symbol: "exclamationmark.icloud", icon: lucide.CloudOff, title: m.LoadFailed(), body: describe(m, err), testID: "failure", room: pageRoom(cx, 0)}
	if !core.Untracked(cx, h.online) {
		e.symbol, e.icon, e.title, e.body = "wifi.slash", lucide.WifiOff, m.Offline(), m.OfflineBody()
	}
	if retry != nil {
		e.action = ui.Button{Text: m.Retry(), Variant: ui.ButtonTinted, TestID: "retry", OnPress: retry}
	}
	return e
}

// stale says that a value shown is not current, and why.
func (h *home) stale(cx *core.Scope, stands func() state, retry func()) core.Node {
	m := locales.For(cx)
	return core.Show{When: func() bool { s := stands(); return s.known && (s.err != nil || !h.online()) }, Then: func(cx *core.Scope) core.Node {
		n := notice{symbol: "wifi.slash", icon: lucide.WifiOff, color: core.ColorWarning, testID: "stale", text: func() string {
			s := stands()
			why := m.Offline()
			if h.online() && s.err != nil {
				why = describe(m, s.err)
			}
			return sentences(why, m.Updated(since(cx, h.clock.Get(), s.at)))
		}}
		if retry != nil {
			n.action = ui.Button{Text: m.Retry(), Variant: ui.ButtonTinted, Size: ui.SizeSmall, TestID: "stale-retry", OnPress: retry, Disabled: func() bool { return !h.online() },
				Busy: func() bool { return stands().loading }}
		}
		return n
	}}
}
