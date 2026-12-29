package main

import (
	"time"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/ui"

	"github.com/nsgo-dev/nsgo-labic/app/locales"
)

const pad core.Points = 16

func background(cx *core.Scope) func() core.Style {
	colors := ui.ColorsOf(cx)
	return func() core.Style { return core.Style{Background: colors.Background()} }
}

// page is a page of a stack.
type page struct {
	title    string
	testID   string
	back     func()
	trailing []core.Node
	symbols  func() []core.HeaderSymbol
	search   *core.HeaderSearch
}

// scrolling is the page with children in a column that scrolls under the header and keeps clear of the tab bar and the keyboard.
func (p page) scrolling(cx *core.Scope, refresh func(), refreshing func() bool, children ...core.Node) base.NavPage {
	var scroll core.Ref
	return p.with(cx, &scroll, core.Scroll{
		Ref: &scroll, TestID: p.testID + "-scroll", Style: core.Style{FlexGrow: 1}, OnRefresh: refresh, Refreshing: refreshing,
		Behavior: core.ScrollBehavior{KeyboardDismissMode: core.KeyboardDismissOnDrag, KeyboardShouldPersistTaps: core.KeyboardTapsHandled},
		Children: []core.Node{core.View{
			Style: core.Style{Width: core.Pct(100), MaxWidth: core.Pt(720), AlignSelf: core.AlignCenter},
			StyleFunc: func() core.Style {
				return core.Style{
					Gap: 20, Padding: core.Edges{Top: pad, Right: pad, Bottom: pad + ui.TabBarInset(cx), Left: pad},
					PaddingEnv: core.EnvEdges{Right: core.EnvSafeArea, Bottom: core.EnvKeyboard, Left: core.EnvSafeArea},
				}
			},
			Children: children,
		}},
	})
}

// with is the page with content that scrolls by itself in scroll.
func (p page) with(cx *core.Scope, scroll *core.Ref, content ...core.Node) base.NavPage {
	m := locales.For(cx)
	return ui.NavPage(cx, base.NavPage{Title: p.title, TestID: p.testID, Children: content},
		ui.NavHeader{OnBack: p.back, BackLabel: m.Back(), Trailing: p.trailing, Symbols: p.symbols, Search: p.search, Scroll: scroll})
}

func icon(svg func() *core.SVG, size core.Points, color core.Color) core.Node {
	return core.Icon{SVGFunc: svg, Style: core.Style{Width: core.Pt(size), Height: core.Pt(size), Color: color, FlexShrink: core.NoShrink}}
}

// message fills the room of what could not be shown, such as an empty list or a page that did not load.
type message struct {
	icon   func() *core.SVG
	title  string
	body   string
	testID string
	action core.Node
}

func (e message) Render(*core.Scope) core.Node {
	children := []core.Node{icon(e.icon, 36, ui.ColorFaint), core.Text{Content: e.title, Role: core.RoleHeader, Style: rowTitle.Merge(core.Style{TextAlign: core.TextAlignCenter})}}
	if e.body != "" {
		children = append(children, core.Text{Content: e.body, Style: rowSub.Merge(core.Style{TextAlign: core.TextAlignCenter, FontSize: 14, LineHeight: 20})})
	}
	if e.action != nil {
		children = append(children, core.View{Style: core.Style{Margin: core.Edges{Top: 8}}, Children: []core.Node{e.action}})
	}
	return core.View{TestID: e.testID, Style: core.Style{AlignItems: core.AlignCenter, Gap: 8, Padding: core.Symmetric(56, 24)}, Children: children}
}

// notice is a line about the state of what it stands above.
type notice struct {
	icon   func() *core.SVG
	color  core.Color
	text   func() string
	testID string
	action core.Node
}

func (n notice) Render(*core.Scope) core.Node {
	children := []core.Node{icon(n.icon, 16, n.color),
		core.Text{ContentFunc: n.text, LiveRegion: core.LiveRegionPolite, Style: core.Style{FontSize: 13, LineHeight: 18, FlexGrow: 1, FlexShrink: core.Shrink(1), MinWidth: core.Pt(0)}}}
	if n.action != nil {
		children = append(children, n.action)
	}
	return core.View{TestID: n.testID, Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 10, Padding: core.Symmetric(10, 12), CornerRadius: 10, Background: ui.ColorInset}, Children: children}
}

// skeleton stands for rows on their way.
func skeleton(rows int) core.Node {
	children := make([]core.Node, rows)
	for i := range children {
		children[i] = core.HStack(core.Style{Gap: 12, AlignItems: core.AlignCenter, Padding: core.Symmetric(12, 0)},
			ui.SkeletonBlock{Width: core.Pt(20), Height: core.Pt(20), Round: true, Index: i},
			core.VStack(core.Style{Gap: 6, FlexGrow: 1},
				ui.SkeletonBlock{Width: core.Pct(55), Height: core.Pt(14), Index: i},
				ui.SkeletonBlock{Width: core.Pct(75), Height: core.Pt(11), Index: i}))
	}
	return core.View{TestID: "skeleton", Children: children}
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

// guarded shows a value once it is known, a skeleton before, and what went wrong if it never arrived. Above an old value it says how old it is.
func (h *home) guarded(cx *core.Scope, stands func() state, retry func(), rows int, show func(cx *core.Scope) core.Node) core.Node {
	m := locales.For(cx)
	return core.Group{
		h.stale(cx, stands, retry),
		core.Show{When: func() bool { return stands().known }, Then: show, Else: func(cx *core.Scope) core.Node {
			return core.Show{When: func() bool { return stands().err != nil && !stands().loading }, Then: func(cx *core.Scope) core.Node {
				return h.failure(cx, stands().err, retry)
			}, Else: func(*core.Scope) core.Node {
				return core.View{Label: m.Loading(), Children: []core.Node{skeleton(rows)}}
			}}
		}},
	}
}

func (h *home) failure(cx *core.Scope, err error, retry func()) core.Node {
	m := locales.For(cx)
	e := message{icon: lucide.CloudOff, title: m.LoadFailed(), body: describe(m, err), testID: "failure"}
	if !core.Untracked(cx, h.online) {
		e.icon, e.title, e.body = lucide.WifiOff, m.Offline(), m.OfflineBody()
	}
	if retry != nil {
		e.action = ui.Button{Text: m.Retry(), Variant: ui.ButtonSecondary, TestID: "retry", OnPress: retry}
	}
	return e
}

// stale says that a value shown is not current, and why.
func (h *home) stale(cx *core.Scope, stands func() state, retry func()) core.Node {
	m := locales.For(cx)
	return core.Show{When: func() bool { s := stands(); return s.known && (s.err != nil || !h.online()) }, Then: func(cx *core.Scope) core.Node {
		n := notice{icon: lucide.CloudOff, color: core.ColorWarning, testID: "stale", text: func() string {
			s := stands()
			why := m.Offline()
			if h.online() && s.err != nil {
				why = describe(m, s.err)
			}
			return why + " " + m.Updated(ago(cx, h.clock.Get(), s.at))
		}}
		if retry != nil {
			n.action = ui.Button{Text: m.Retry(), Variant: ui.ButtonGhost, Size: ui.SizeSmall, TestID: "stale-retry", OnPress: retry, Disabled: func() bool { return !h.online() },
				Busy: func() bool { return stands().loading }}
		}
		return n
	}}
}
