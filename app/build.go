package main

import (
	"context"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/i18n"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/mobile"
	"github.com/nsgo-dev/nsgo/ui"

	"github.com/nsgo-dev/nsgo-labic/app/locales"
	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

// buildPage is one build: what went wrong first, then what it is, its packages and what can be done with it.
type buildPage struct {
	owner
	h      *shell
	id     string
	detail *remote[cloudapi.BuildDetail]
	// doing names the change on its way, and problem says why the last one failed.
	doing   *core.Signal[string]
	problem *core.Signal[string]
	// retryKeys are the idempotency keys of repeats whose outcome is not known, by whether they build the same commit.
	retryKeys map[bool]string
	installer *installer
}

func newBuildPage(cx *core.Scope, h *shell, id string) *buildPage {
	p := &buildPage{owner: ownerOf(cx), h: h, id: id, detail: newRemote[cloudapi.BuildDetail](cx, h.a, h.s),
		doing: core.NewSignal(cx, ""), problem: core.NewSignal(cx, ""), retryKeys: map[bool]string{}, installer: newInstaller(cx, h, id)}
	if known, ok := h.builds.find(id); ok {
		p.detail.put(cloudapi.BuildDetail{Build: known}, h.builds.list.now().at)
	}
	p.load()
	every(cx, detailEvery, func() bool { d := p.detail.get(); return h.online() && d.known && !d.value.Status.Ended() }, p.load)
	h.whenOnline(cx, func() { p.load(); p.installer.back(p.pkg) })
	return p
}

func (p *buildPage) load() {
	p.detail.load(func(ctx context.Context) (cloudapi.BuildDetail, error) { return p.h.s.client.Build(ctx, p.id) }, func(d cloudapi.BuildDetail) { p.h.builds.update(d.Build) })
}

func (p *buildPage) build() cloudapi.BuildDetail { return p.detail.get().value }

func (p *buildPage) pkg(id string) (cloudapi.Package, bool) {
	for _, pkg := range p.detail.now().value.Packages {
		if pkg.ID == id {
			return pkg, true
		}
	}
	return cloudapi.Package{}, false
}

func (p *buildPage) view(cx *core.Scope, back func()) base.NavPage {
	m := locales.For(cx)
	title := m.Build()
	if b := p.detail.now(); b.known {
		title = m.BuildNumber(int(b.value.Number))
	}
	shown := page{title: title, testID: "build-page", back: back}
	if !p.h.s.demo {
		shown.trailing = []core.Node{ui.IconButton{Icon: lucide.Share, Label: m.ShareLink(), TestID: "share", OnPress: func() {
			cx.Share(core.ShareOptions{Text: p.h.s.Server + "/builds/" + p.id}, nil)
		}}}
		shown.symbols = func() []core.HeaderSymbol {
			return []core.HeaderSymbol{{Name: "square.and.arrow.up", Label: m.ShareLink()}}
		}
	}
	pull := core.NewSignal(cx, false)
	cx.Effect(func() {
		if !p.detail.get().loading {
			pull.Set(false)
		}
	})
	return shown.scrolling(cx, func() { pull.Set(true); mobile.PlayHaptic(cx, core.HapticSelection); p.load() }, pull.Get,
		p.h.guarded(cx, p.detail.stands, p.load, 6, p.content))
}

func (p *buildPage) content(cx *core.Scope) core.Node {
	m := locales.For(cx)
	return core.Group{
		p.heading(cx),
		core.Show{When: func() bool { return p.problem.Get() != "" }, Then: func(*core.Scope) core.Node {
			return notice{icon: lucide.CircleAlert, color: core.ColorDanger, testID: "problem", text: p.problem.Get}
		}},
		core.Show{When: func() bool { return len(p.build().FailureExcerpt) > 0 }, Then: p.excerpt},
		p.actions(cx),
		core.Show{When: func() bool { return len(p.build().Packages) > 0 }, Then: p.packages},
		ui.FormSection{Children: []core.Node{
			ui.FormRow{Title: m.Repository(), Value: func() string { return p.build().Repository }},
			ui.FormRow{Title: m.Ref(), Value: func() string { return p.build().Ref }},
			ui.FormRow{Title: m.Commit(), Value: func() string { return shortCommit(p.build().CommitSHA) }},
			ui.FormRow{Title: m.Target(), Value: func() string {
				if b := p.build(); b.Channel == cloudapi.ChannelStore {
					return m.TargetForStore(targetName(b.Target))
				}
				return targetName(p.build().Target)
			}},
			ui.FormRow{Title: m.StartedBy(), Value: func() string {
				if b := p.build(); b.OnPush {
					return m.OnPush(b.CreatedBy)
				}
				return p.build().CreatedBy
			}},
			core.Show{When: func() bool { return p.build().Status.Ended() }, Then: func(*core.Scope) core.Node {
				return ui.FormRow{Title: m.Credits(), TestID: "credits", Value: func() string { return i18n.FormatInteger(cx.Env().Locale(), float64(p.build().BilledCredits)) }}
			}},
		}},
	}
}

func (p *buildPage) heading(cx *core.Scope) core.Node {
	m := locales.For(cx)
	look := func() statusLook { return lookOf(m, p.build().Status) }
	return core.View{Style: core.Style{Gap: 6}, Children: []core.Node{
		core.HStack(core.Style{Gap: 10, AlignItems: core.AlignCenter},
			core.Icon{SVGFunc: func() *core.SVG { return look().icon() }, Style: core.Style{Width: core.Pt(24), Height: core.Pt(24)}, StyleFunc: func() core.Style { return core.Style{Color: look().color} }},
			core.Text{ContentFunc: func() string { return look().word }, TestID: "status", Role: core.RoleHeader, LiveRegion: core.LiveRegionPolite, Style: core.Style{FontSize: 22, LineHeight: 28, FontWeight: ui.Semibold, FlexGrow: 1}},
			core.Text{ContentFunc: func() string { return p.elapsed(p.h.clock.Get()) }, TestID: "elapsed", Style: core.Style{FontSize: 15, LineHeight: 20, FontVariant: core.FontTabularNums, Color: core.ColorTextMuted}}),
		core.Text{MaxLines: 1, Style: rowSub.Merge(core.Style{FontSize: 14, LineHeight: 20}), ContentFunc: func() string {
			b := p.build()
			return repositoryName(b.Repository) + " · " + targetName(b.Target) + " · " + ago(cx, p.h.clock.Get(), b.CreatedAt)
		}},
		core.Show{When: func() bool { return p.build().Reason != "" }, Then: func(*core.Scope) core.Node {
			return core.Text{ContentFunc: func() string { return p.build().Reason }, TestID: "reason", Style: core.Style{FontSize: 14, LineHeight: 20}}
		}},
	}}
}

// elapsed is how long the build ran, or has been running.
func (p *buildPage) elapsed(now time.Time) string {
	b := p.build()
	if b.StartedAt == nil {
		return ""
	}
	if b.FinishedAt != nil {
		now = *b.FinishedAt
	}
	return lasted(now.Sub(*b.StartedAt))
}

func (p *buildPage) excerpt(cx *core.Scope) core.Node {
	m := locales.For(cx)
	open := func() { p.h.stack.Push(route{Page: pageLog, ID: p.id}) }
	return base.Button{Label: m.OpenLogAtError(), TestID: "excerpt", OnPress: func(core.PressEvent) { open() },
		Style: core.Style{Background: ui.ColorInset, CornerRadius: 10, Padding: core.All(12), Active: &core.Style{Opacity: core.Alpha(0.7)}},
		Children: []core.Node{core.Text{Style: logType, SpansFunc: func() []core.Span {
			var spans []core.Span
			for i, line := range p.build().FailureExcerpt {
				text := plainLine(line.Text)
				if i > 0 {
					text = "\n" + text
				}
				span := core.Span{Content: text}
				if isError(line.Text) {
					span.Style = core.Style{Color: core.ColorDanger}
				}
				spans = append(spans, span)
			}
			return spans
		}}}}
}

func (p *buildPage) actions(cx *core.Scope) core.Node {
	m := locales.For(cx)
	blocked := func() bool { return !p.h.online() || p.doing.Get() != "" }
	busy := func(name string) func() bool { return func() bool { return p.doing.Get() == name } }
	// Equal widths, whatever the buttons say.
	equal := core.Style{FlexBasis: core.Pt(0)}
	return core.View{Style: core.Style{Direction: core.Row, Gap: 10}, Children: []core.Node{
		ui.Button{Text: m.Log(), Icon: lucide.ScrollText, Variant: ui.ButtonSecondary, Flex: 1, Style: equal, TestID: "open-log", OnPress: func() { p.h.stack.Push(route{Page: pageLog, ID: p.id}) }},
		core.Show{When: func() bool { return p.build().Rights.Cancel }, Then: func(*core.Scope) core.Node {
			return ui.Button{Text: m.CancelBuild(), Variant: ui.ButtonDanger, Flex: 1, Style: equal, TestID: "cancel", Disabled: blocked, Busy: busy("cancel"), OnPress: p.confirmCancel}
		}},
		core.Show{When: func() bool { return p.build().Rights.Retry }, Then: func(*core.Scope) core.Node {
			return ui.Button{Text: m.BuildAgain(), Icon: lucide.RotateCw, Flex: 1, Style: equal, TestID: "again", Disabled: blocked, Busy: busy("again"), OnPress: p.chooseAgain}
		}},
	}}
}

// change runs a change of the build, which only one press starts.
func change[T any](p *buildPage, name string, do func(context.Context) (T, error), done func(T, error)) {
	if p.doing.GetUntracked() != "" {
		return
	}
	p.doing.Set(name)
	p.problem.Set("")
	run(p.owner, do, func(v T, err error) {
		p.doing.Set("")
		if p.h.a.heard(p.h.s, err) {
			return
		}
		if err != nil {
			m := locales.For(p.cx)
			text := describe(m, err)
			if cloudapi.Unknown(err) {
				text += " " + m.MayHaveHappened()
			}
			p.problem.Set(text)
			mobile.PlayHaptic(p.cx, core.HapticError)
		} else {
			mobile.PlayHaptic(p.cx, core.HapticSuccess)
		}
		done(v, err)
	})
}

func (p *buildPage) confirmCancel() {
	m := locales.For(p.cx)
	p.cx.ShowAlert(core.AlertConfig{Title: m.CancelTitle(), Message: m.CancelBody(), Actions: []core.AlertAction{
		{Label: m.KeepBuilding(), Role: core.AlertCancel}, {Label: m.CancelBuild(), Role: core.AlertDestructive},
	}}, func(choice int) {
		if choice == 1 {
			change(p, "cancel", func(ctx context.Context) (cloudapi.BuildDetail, error) { return p.h.s.client.CancelBuild(ctx, p.id) }, p.changed)
		}
	})
}

// changed shows what the server knows after a change, whether it worked or not.
func (p *buildPage) changed(d cloudapi.BuildDetail, err error) {
	if err != nil {
		p.load()
		return
	}
	p.detail.put(d, p.cx.WallTime())
	p.h.builds.update(d.Build)
}

func (p *buildPage) chooseAgain() {
	m := locales.For(p.cx)
	b := p.detail.now().value
	p.cx.ShowAlert(core.AlertConfig{Title: m.BuildAgain(), Sheet: true, Cancelable: true, Actions: []core.AlertAction{
		{Label: m.SameCommit(shortCommit(b.CommitSHA))}, {Label: m.LatestOf(b.Ref)}, {Label: m.Cancel(), Role: core.AlertCancel},
	}}, func(choice int) {
		if choice == 0 || choice == 1 {
			p.again(choice == 0)
		}
	})
}

func (p *buildPage) again(same bool) {
	key := p.retryKeys[same]
	if key == "" {
		key = cloudapi.NewIdempotencyKey()
		p.retryKeys[same] = key
	}
	change(p, "again", func(ctx context.Context) (cloudapi.BuildDetail, error) {
		return p.h.s.client.RetryBuild(ctx, p.id, cloudapi.RetryBuild{SameCommit: same}, key)
	}, func(d cloudapi.BuildDetail, err error) {
		if !cloudapi.KeySettled(err) {
			// The next press repeats this one, so it cannot start a second build.
			return
		}
		delete(p.retryKeys, same)
		if err == nil {
			p.h.builds.reload()
			p.h.open(d.ID)
		}
	})
}

func (p *buildPage) packages(cx *core.Scope) core.Node {
	m := locales.For(cx)
	key := core.NewMemo(cx, func() string {
		var ids strings.Builder
		for _, pkg := range p.build().Packages {
			ids.WriteString(pkg.ID)
			ids.WriteByte(' ')
		}
		return ids.String()
	})
	return core.Dynamic(func(cx *core.Scope) core.Node {
		key.Get()
		b := p.detail.now().value
		var rows []core.Node
		for _, pkg := range b.Packages {
			rows = append(rows, p.packageRow(cx, b.Build, pkg))
		}
		return ui.FormSection{Title: m.Packages(), TestID: "packages", Children: rows}
	})
}

func (p *buildPage) packageRow(cx *core.Scope, b cloudapi.Build, pkg cloudapi.Package) core.Node {
	m := locales.For(cx)
	expired := func() bool { return !pkg.ExpiresAt.After(p.h.clock.Get()) }
	row := ui.FormRow{Icon: lucide.Package, Title: pkg.Name, TestID: "package-" + pkg.ID, DetailFunc: func() string {
		size := fileSize(cx.Env().Locale(), pkg.Size)
		if expired() {
			return size + " · " + m.PackageExpired()
		}
		return size + " · " + m.PackageExpires(ago(cx, p.h.clock.Get(), pkg.ExpiresAt))
	}}
	switch {
	case p.h.s.demo:
	case installable(cx, b, pkg):
		row.Control = ui.Button{Text: m.Install(), Size: ui.SizeSmall, TestID: "install-" + pkg.ID, OnPress: func() { p.installer.install(pkg) },
			Disabled: func() bool { return expired() || !p.h.online() || p.installer.state.Get().phase == installDownloading }}
		row.Below = core.View{Style: core.Style{Margin: core.Edges{Top: 6}}, Children: []core.Node{p.installer.view(cx, pkg)}}
	default:
		row.Control = ui.Button{Text: m.OpenWeb(), Icon: lucide.ExternalLink, Variant: ui.ButtonGhost, Size: ui.SizeSmall, TestID: "web-" + pkg.ID, Disabled: expired, OnPress: func() { p.h.browse("/builds/" + p.id) }}
	}
	return row
}
