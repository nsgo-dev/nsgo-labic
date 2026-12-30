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

// logPage is a build's log. It opens at the end and follows it while the build runs. Its lines stay in memory only.
type logPage struct {
	owner
	h  *shell
	id string
	// tail is the first request, which knows whether there is a log at all.
	tail   *remote[cloudapi.LogPage]
	lines  *core.Signal[[]cloudapi.LogLine]
	status *core.Signal[cloudapi.BuildStatus]
	done   *core.Signal[bool]
	lost   *core.Signal[bool]
	// refused is why the server ended the following of the log.
	refused *core.Signal[error]
	query   *core.Signal[string]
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
	p := &logPage{owner: ownerOf(cx), h: h, id: id, list: &core.Ref{},
		tail: newRemote[cloudapi.LogPage](cx, h.a, h.s), earlier: newRemote[cloudapi.LogPage](cx, h.a, h.s),
		lines:  core.NewSignalFunc(cx, []cloudapi.LogLine(nil), func(_, _ []cloudapi.LogLine) bool { return false }),
		status: core.NewSignal(cx, cloudapi.BuildStatus("")), done: core.NewSignal(cx, false), lost: core.NewSignal(cx, false), refused: core.NewSignalFunc[error](cx, nil, func(_, _ error) bool { return false }), query: core.NewSignal(cx, ""),
		wrap: core.NewPersisted(cx, "wrap", true, core.PersistOptions{}), away: core.NewSignal(cx, false), whole: core.NewSignal(cx, false)}
	p.open()
	return p
}

func (p *logPage) client() *cloudapi.Client { return p.h.s.client }

func (p *logPage) open() {
	p.tail.load(func(ctx context.Context) (cloudapi.LogPage, error) {
		return p.client().Logs(ctx, p.id, cloudapi.LogQuery{Tail: tailLines})
	}, func(l cloudapi.LogPage) {
		p.refused.Set(nil)
		p.lines.Set(l.Lines)
		p.whole.Set(len(l.Lines) < tailLines)
		p.status.Set(l.Status)
		p.done.Set(l.Done)
		if !p.searching {
			p.list.ScrollToEnd(false)
		}
		if !l.Done {
			p.follow(l.Next)
		}
	})
}

func (p *logPage) follow(after string) {
	run(p.owner, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, p.client().FollowLogs(ctx, p.id, after, func(l cloudapi.LogPage) {
			p.cx.Post(func() {
				p.lost.Set(false)
				p.status.Set(l.Status)
				p.done.Set(l.Done)
				if len(l.Lines) > 0 {
					p.lines.Update(func(lines []cloudapi.LogLine) []cloudapi.LogLine { return append(lines, l.Lines...) })
				}
			})
		}, func(error) { p.cx.Post(func() { p.lost.Set(true) }) })
	}, func(_ struct{}, err error) {
		if !p.h.a.heard(p.h.s, err) && err != nil {
			p.refused.Set(err)
		}
	})
}

func (p *logPage) loadEarlier() {
	lines := p.lines.GetUntracked()
	if len(lines) == 0 || p.whole.GetUntracked() || p.earlier.now().loading {
		return
	}
	first := lines[0].ID
	p.earlier.load(func(ctx context.Context) (cloudapi.LogPage, error) {
		return p.client().Logs(ctx, p.id, cloudapi.LogQuery{Before: first})
	}, func(l cloudapi.LogPage) {
		if len(l.Lines) == 0 {
			p.whole.Set(true)
			return
		}
		p.lines.Update(func(lines []cloudapi.LogLine) []cloudapi.LogLine { return slices.Concat(l.Lines, lines) })
	})
}

// shown is the lines on the page: all, or the ones that hold what the user looks for.
func (p *logPage) shown() []cloudapi.LogLine {
	lines, query := p.lines.Get(), strings.ToLower(strings.TrimSpace(p.query.Get()))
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
	header := page{title: m.Log(), testID: "log-page", back: back, trailing: []core.Node{p.menu(cx, shown.GetUntracked)},
		symbols: func() []core.HeaderSymbol { return []core.HeaderSymbol{{Name: "ellipsis.circle", Label: m.More()}} },
		search:  &core.HeaderSearch{TextFunc: p.query.Get, Placeholder: m.FindInLog(), OnChange: p.query.Set, OnCancel: func() { p.query.Set("") }, TestID: "log-search"}}
	cx.Effect(func() { p.search(p.query.Get() != "") })
	return header.with(cx, p.list, core.View{Style: ui.FillRest, Children: []core.Node{
		core.List{
			Ref: p.list, TestID: "log-lines", MaintainVisibleContentPosition: &core.VisibleContentPosition{AutoscrollToBottomThreshold: 1}, EstimatedSize: 17, OnLoadMoreAtStart: p.loadEarlier,
			Count: func() int { return len(shown.Get()) }, Key: func(i int) any { return shown.Get()[i].ID },
			OnScroll: func(e core.ScrollEvent) { p.away.Set(e.ContentSize.Height-e.Size.Height-e.Offset.Y > 80) },
			StyleFunc: func() core.Style {
				return core.Style{FlexGrow: 1, Padding: core.Edges{Top: 10, Right: 12, Bottom: 12 + ui.TabBarInset(cx), Left: 12}, PaddingEnv: core.EnvEdges{Right: core.EnvSafeArea, Bottom: core.EnvKeyboard, Left: core.EnvSafeArea}}
			},
			Header: p.header(cx), Empty: core.Dynamic(p.empty), Footer: p.footer(cx),
			Row: func(cx *core.Scope, r core.ListRow) core.Node {
				text := func() string { return plainLine(at(r).Text) }
				line := func(lines int) core.Node {
					return core.Text{MaxLines: lines, ContentFunc: text, Style: logType, StyleFunc: func() core.Style {
						if isError(text()) {
							return core.Style{Color: core.ColorDanger}
						}
						return core.Style{}
					}}
				}
				return core.View{TestID: "log-line", OnPress: func(core.PressEvent) { p.jump(core.Untracked(cx, func() string { return at(r).ID })) },
					OnLongPress: func(core.PressEvent) { p.copy(core.Untracked(cx, text)) }, NoFocus: true,
					Children: []core.Node{core.Show{When: p.wrap.Get, Then: func(*core.Scope) core.Node { return line(0) }, Else: func(*core.Scope) core.Node { return line(1) }}}}
			},
		},
		core.Show{When: func() bool { return p.away.Get() && p.query.Get() == "" }, Then: func(cx *core.Scope) core.Node {
			return core.View{PointerEvents: core.PointerEventsBoxNone, StyleFunc: func() core.Style {
				return core.Style{Position: core.Absolute, Right: core.Pt(pad), Bottom: core.Pt(pad + ui.TabBarInset(cx))}
			}, Children: []core.Node{ui.IconButton{Icon: lucide.ArrowDown, Label: m.JumpToEnd(), Variant: ui.IconButtonRaised, Size: 44, TestID: "log-end", OnPress: func() { p.list.ScrollToEnd(true) }}}}
		}},
	}})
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
	p.scrollTo(slices.IndexFunc(p.lines.GetUntracked(), func(l cloudapi.LogLine) bool { return l.ID == id }))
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
	lastError := func() int {
		lines := p.lines.GetUntracked()
		for i := len(lines) - 1; i >= 0; i-- {
			if isError(lines[i].Text) {
				return i
			}
		}
		return -1
	}
	return ui.Menu{Label: m.More(), TestID: "log-menu", Trigger: ui.Button{Icon: lucide.Ellipsis, Label: m.More(), Variant: ui.ButtonGhost}, Children: []core.Node{
		ui.MenuItem{Text: m.JumpToError(), Icon: lucide.CircleAlert, TestID: "log-error", OnSelect: func() { p.searching = false; p.query.Set(""); p.scrollTo(lastError()) }},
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
	return core.Show{When: func() bool { return len(p.lines.Get()) > 0 && !p.whole.Get() && p.query.Get() == "" }, Then: func(*core.Scope) core.Node {
		return ui.Button{Text: m.LoadEarlier(), Variant: ui.ButtonGhost, Size: ui.SizeSmall, TestID: "log-earlier", Style: core.Style{AlignSelf: core.AlignCenter, Margin: core.Edges{Bottom: 8}},
			Busy: func() bool { return p.earlier.get().loading }, OnPress: p.loadEarlier}
	}}
}

// footer says what the log waits for, or how the build ended.
func (p *logPage) footer(cx *core.Scope) core.Node {
	m := locales.For(cx)
	return core.Show{When: func() bool { return len(p.lines.Get()) > 0 && p.query.Get() == "" }, Then: func(cx *core.Scope) core.Node {
		return core.View{Style: core.Style{Padding: core.Edges{Top: 12}}, Children: []core.Node{core.Dynamic(func(cx *core.Scope) core.Node {
			look := lookOf(m, p.status.Get())
			switch {
			case p.refused.Get() != nil:
				look = statusLook{lucide.CircleAlert, describe(m, p.refused.Get()), core.ColorDanger}
			case p.lost.Get():
				look = statusLook{lucide.WifiOff, m.Reconnecting(), core.ColorWarning}
			case !p.done.Get():
				return core.HStack(core.Style{Gap: 8, AlignItems: core.AlignCenter}, ui.Spinner{Size: 14, Variant: ui.SpinnerSpokes, Label: m.Following()}, core.Text{Content: m.Following(), TestID: "log-state", Style: rowSub})
			}
			return core.HStack(core.Style{Gap: 8, AlignItems: core.AlignCenter}, icon(look.icon, 16, look.color), core.Text{Content: look.word, TestID: "log-state", Style: rowSub})
		})}}
	}}
}

func (p *logPage) empty(cx *core.Scope) core.Node {
	m := locales.For(cx)
	l := p.tail.get()
	switch {
	case !l.known && l.err != nil && !l.loading:
		return p.h.failure(cx, l.err, p.open)
	case !l.known:
		return core.View{Label: m.Loading(), Children: []core.Node{skeleton(8)}}
	case p.query.Get() != "":
		return message{icon: lucide.Search, title: m.NothingFound(), testID: "log-nothing"}
	case p.refused.Get() != nil:
		return p.h.failure(cx, p.refused.Get(), p.open)
	case p.done.Get():
		return message{icon: lucide.ScrollText, title: m.NoLog(), testID: "log-gone"}
	case p.lost.Get():
		return message{icon: lucide.WifiOff, title: m.Reconnecting(), testID: "log-lost"}
	}
	return message{icon: lucide.Clock, title: m.WaitingForMachine(), testID: "log-waiting"}
}
