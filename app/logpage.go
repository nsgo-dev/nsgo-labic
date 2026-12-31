package main

import (
	"context"
	"slices"
	"strings"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/mobile"
	"github.com/nsgo-dev/nsgo/ui"

	"github.com/nsgo-dev/nsgo-labic/app/locales"
	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

// tailLines is how many lines the log opens with.
const tailLines = 300

// logPage is a build's log. It opens at the end and follows it while the build runs.
type logPage struct {
	owner
	h     *shell
	id    string
	feed  *logFeed
	query *core.Signal[string]
	// searching is whether the list shows what the user looks for.
	searching bool
	wrap      *core.Persisted[bool]
	away      *core.Signal[bool]
	earlier   *remote[cloudapi.LogPage]
	// whole is set once the first line of the log is loaded.
	whole *core.Signal[bool]
	list  *core.Ref
}

func newLogPage(cx *core.Scope, h *shell, id string) *logPage {
	p := &logPage{owner: ownerOf(cx), h: h, id: id, list: &core.Ref{}, feed: newLogFeed(cx, h, id, tailLines), earlier: newRemote[cloudapi.LogPage](cx, h.a, h.s), query: core.NewSignal(cx, ""),
		wrap: core.NewPersisted(cx, "wrap", true, core.PersistOptions{}), away: core.NewSignal(cx, false), whole: core.NewSignal(cx, false)}
	p.open()
	return p
}

func (p *logPage) open() {
	p.feed.open(func(l cloudapi.LogPage) {
		p.whole.Set(len(l.Lines) < tailLines)
		if !p.searching {
			p.list.ScrollToEnd(false)
		}
	})
}

func (p *logPage) loadEarlier() {
	lines := p.feed.lines.GetUntracked()
	if len(lines) == 0 || p.whole.GetUntracked() || p.earlier.now().loading {
		return
	}
	first := lines[0].ID
	p.earlier.load(func(ctx context.Context) (cloudapi.LogPage, error) {
		return p.h.s.client.Logs(ctx, p.id, cloudapi.LogQuery{Before: first})
	}, func(l cloudapi.LogPage) {
		if len(l.Lines) == 0 {
			p.whole.Set(true)
			return
		}
		p.feed.lines.Update(func(lines []cloudapi.LogLine) []cloudapi.LogLine { return slices.Concat(l.Lines, lines) })
	})
}

// shown is the lines on the page: all, or the ones that hold what the user looks for.
func (p *logPage) shown() []cloudapi.LogLine {
	lines, query := p.feed.lines.Get(), strings.ToLower(strings.TrimSpace(p.query.Get()))
	if query == "" {
		return lines
	}
	var found []cloudapi.LogLine
	for _, line := range lines {
		if strings.Contains(strings.ToLower(line.Text), query) {
			found = append(found, line)
		}
	}
	return found
}

func (p *logPage) view(cx *core.Scope, back func()) base.NavPage {
	m := locales.For(cx)
	shown := core.NewMemoFunc(cx, p.shown, func(_, _ []cloudapi.LogLine) bool { return false })
	at := func(r core.ListRow) cloudapi.LogLine {
		if lines, i := shown.Get(), r.Index(); i >= 0 && i < len(lines) {
			return lines[i]
		}
		return cloudapi.LogLine{}
	}
	header := page{title: m.Log(), plain: true, testID: "log-page", back: back, trailing: []core.Node{p.menu(cx, shown.GetUntracked)},
		symbols: func() []core.HeaderSymbol { return []core.HeaderSymbol{{Name: "ellipsis.circle", Label: m.More()}} },
		search:  &core.HeaderSearch{TextFunc: p.query.Get, Placeholder: m.FindInLog(), OnChange: p.query.Set, OnCancel: func() { p.query.Set("") }, TestID: "log-search"}}
	cx.Effect(func() { p.search(p.query.Get() != "") })
	insets := core.InsetsFunc(cx)
	return header.with(cx, p.list, core.View{Style: ui.FillRest, Children: []core.Node{
		core.List{
			Ref: p.list, TestID: "log-lines", MaintainVisibleContentPosition: &core.VisibleContentPosition{AutoscrollToBottomThreshold: 1}, EstimatedSize: 17, OnLoadMoreAtStart: p.loadEarlier,
			Count: func() int { return len(shown.Get()) }, Key: func(i int) any { return shown.Get()[i].ID },
			OnScroll: func(e core.ScrollEvent) {
				// A log shorter than its list starts below the header, at a negative offset, with nothing after it.
				p.away.Set(e.ContentSize.Height > e.Size.Height && e.ContentSize.Height-e.Size.Height-e.Offset.Y > 80)
			},
			StyleFunc: func() core.Style {
				return core.Style{FlexGrow: 1, Padding: core.Edges{Top: 10, Bottom: 20 + insets().Bottom}, PaddingEnv: core.EnvEdges{Right: core.EnvSafeArea, Bottom: core.EnvKeyboard, Left: core.EnvSafeArea}}
			},
			Header: p.header(cx), Empty: core.Dynamic(p.empty), Footer: p.footer(cx),
			Row: func(cx *core.Scope, r core.ListRow) core.Node {
				text := func() string { return plainLine(at(r).Text) }
				wrong := core.NewMemo(cx, func() bool { return isError(text()) })
				line := func(lines int) core.Node {
					return core.Text{MaxLines: lines, ContentFunc: text, Style: logType, StyleFunc: func() core.Style {
						if wrong.Get() {
							return core.Style{Color: core.ColorDanger}
						}
						return core.Style{}
					}}
				}
				return core.View{TestID: "log-line", OnPress: func(core.PressEvent) { p.jump(core.Untracked(cx, func() string { return at(r).ID })) },
					OnLongPress: func(core.PressEvent) { p.copy(core.Untracked(cx, text)) }, NoFocus: true, StyleFunc: func() core.Style { return core.Style{Padding: core.Symmetric(1.5, pad(cx))} },
					Children: []core.Node{core.Show{When: p.wrap.Get, Then: func(*core.Scope) core.Node { return line(0) }, Else: func(*core.Scope) core.Node { return line(1) }}}}
			},
		},
	}})
}

// lastError is the last loaded line that says what went wrong, or -1.
func (p *logPage) lastError() int {
	lines := p.feed.lines.Get()
	for i := len(lines) - 1; i >= 0; i-- {
		if isError(lines[i].Text) {
			return i
		}
	}
	return -1
}

// search shows what the user looks for from its start, and the end of the log once they stop.
func (p *logPage) search(on bool) {
	if !on && !p.searching {
		return
	}
	p.searching = on
	p.cx.AfterFunc(0, func() {
		if on {
			// The room under the header is before the first line, so the offset stops at the start.
			p.list.ScrollToIndexAt(0, 0, 10_000, false)
		} else {
			p.list.ScrollToEnd(false)
		}
	})
}

// jump shows a found line among the others.
func (p *logPage) jump(id string) {
	if p.query.GetUntracked() == "" {
		return
	}
	p.searching = false
	p.query.Set("")
	p.scrollTo(slices.IndexFunc(p.feed.lines.GetUntracked(), func(l cloudapi.LogLine) bool { return l.ID == id }))
}

func (p *logPage) scrollTo(index int) {
	if index >= 0 {
		p.cx.AfterFunc(0, func() { p.list.ScrollToIndexAt(index, 0.3, 0, false) })
	}
}

func (p *logPage) copy(text string) {
	p.cx.SetClipboard(text)
	mobile.PlayHaptic(p.cx, core.HapticSuccess)
	p.cx.Announce(locales.For(p.cx).Copied())
}

func (p *logPage) menu(cx *core.Scope, shown func() []cloudapi.LogLine) core.Node {
	m := locales.For(cx)
	return ui.Menu{Label: m.More(), TestID: "log-menu", Trigger: ui.Button{Icon: lucide.Ellipsis, Label: m.More(), Variant: ui.ButtonGhost}, Children: []core.Node{
		ui.MenuItem{Text: m.JumpToError(), Icon: lucide.OctagonAlert, TestID: "log-error", Disabled: func() bool { return p.lastError() < 0 }, OnSelect: func() {
			p.searching = false
			p.query.Set("")
			p.scrollTo(core.Untracked(cx, p.lastError))
		}},
		ui.MenuItem{Text: m.JumpToEnd(), Icon: lucide.ArrowDownToLine, TestID: "log-end", Disabled: func() bool { return p.query.Get() != "" || !p.away.Get() }, OnSelect: func() { p.list.ScrollToEnd(true) }},
		ui.MenuSeparator{},
		ui.MenuItem{Text: m.WrapLines(), Icon: lucide.TextWrap, TestID: "log-wrap", Checked: p.wrap.Get, OnSelect: func() { set(p.wrap, !p.wrap.GetUntracked()) }},
		ui.MenuItem{Text: m.CopyLines(), Icon: lucide.Copy, TestID: "log-copy", OnSelect: func() {
			var all strings.Builder
			for _, line := range shown() {
				all.WriteString(plainLine(line.Text))
				all.WriteByte('\n')
			}
			p.copy(all.String())
		}},
	}}
}

func (p *logPage) header(cx *core.Scope) core.Node {
	m := locales.For(cx)
	return core.Show{When: func() bool { return len(p.feed.lines.Get()) > 0 && !p.whole.Get() && p.query.Get() == "" }, Then: func(*core.Scope) core.Node {
		return ui.Button{Text: m.LoadEarlier(), Variant: ui.ButtonGhost, Size: ui.SizeSmall, TestID: "log-earlier", Style: core.Style{AlignSelf: core.AlignCenter, Margin: core.Edges{Bottom: 8}},
			Busy: func() bool { return p.earlier.get().loading }, OnPress: p.loadEarlier}
	}}
}

// footer says what the log waits for, or how the build ended.
func (p *logPage) footer(cx *core.Scope) core.Node {
	m := locales.For(cx)
	return core.Show{When: func() bool { return len(p.feed.lines.Get()) > 0 && p.query.Get() == "" }, Then: func(cx *core.Scope) core.Node {
		return core.View{Style: core.Style{Direction: core.Row, Gap: 8, AlignItems: core.AlignCenter}, StyleFunc: func() core.Style { return core.Style{Padding: core.Symmetric(14, pad(cx))} }, Children: []core.Node{core.Dynamic(func(cx *core.Scope) core.Node {
			state := core.Style{FontSize: 15, LineHeight: 20, FontWeight: ui.Semibold, FlexShrink: core.Shrink(1)}
			look := lookOf(m, p.feed.status.Get())
			switch {
			case p.feed.refused.Get() != nil:
				return core.Group{glyph("exclamationmark.circle.fill", lucide.CircleAlert, 18, core.ColorDanger), core.Text{Content: describe(m, p.feed.refused.Get()), TestID: "log-state", Style: state}}
			case p.feed.lost.Get():
				return core.Group{glyph("wifi.slash", lucide.WifiOff, 18, core.ColorWarning), core.Text{Content: m.Reconnecting(), TestID: "log-state", Style: state}}
			case !p.feed.done.Get():
				return core.Group{busySign(m.Following()), core.Text{Content: m.Following(), TestID: "log-state", Style: state}}
			}
			return core.Group{glyph(look.symbol, look.icon, 18, look.color), core.Text{Content: look.word, TestID: "log-state", Style: state}}
		})}}
	}}
}

func (p *logPage) empty(cx *core.Scope) core.Node {
	m := locales.For(cx)
	l := p.feed.tail.get()
	room := pageRoom(cx, 0)
	switch {
	case !l.known && l.err != nil && !l.loading:
		return p.h.failure(cx, l.err, p.open)
	case !l.known:
		return loading(cx, room)
	case p.query.Get() != "":
		return message{symbol: "magnifyingglass", icon: lucide.Search, title: m.NothingFound(), testID: "log-nothing", room: room}
	case p.feed.refused.Get() != nil:
		return p.h.failure(cx, p.feed.refused.Get(), p.open)
	case p.feed.done.Get():
		return message{symbol: "text.alignleft", icon: lucide.ScrollText, title: m.NoLog(), testID: "log-gone", room: room}
	case p.feed.lost.Get():
		return message{symbol: "wifi.slash", icon: lucide.WifiOff, title: m.Reconnecting(), testID: "log-lost", room: room}
	}
	return message{symbol: "clock", icon: lucide.Clock, title: m.WaitingForMachine(), testID: "log-waiting", room: room}
}
