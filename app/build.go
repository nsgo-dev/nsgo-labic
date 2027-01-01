package main

import (
	"cmp"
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

// liveLines is how many lines of the log show on the page of a build that is under way.
const liveLines = 7

// buildPage is one build: what matters in its state first, then what can be done with it and what it is.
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
	// feed is the end of the log while the build is under way.
	feed *logFeed
}

func newBuildPage(cx *core.Scope, h *shell, id string) *buildPage {
	p := &buildPage{owner: ownerOf(cx), h: h, id: id, detail: newRemote[cloudapi.BuildDetail](cx, h.a, h.s),
		doing: core.NewSignal(cx, ""), problem: core.NewSignal(cx, ""), retryKeys: map[bool]string{}, installer: newInstaller(cx, h, id)}
	if known, ok := h.builds.find(id); ok {
		p.detail.put(cloudapi.BuildDetail{Build: known}, h.builds.list.now().at)
	}
	p.feed = newLogFeed(cx, h, id, liveLines)
	p.feed.short = true
	p.load()
	live := func() bool { d := p.detail.get(); return d.known && !d.value.Status.Ended() }
	shows := func() bool { return h.on(route{Page: pageBuild, ID: id}) }
	every(cx, detailEvery, func() bool { return h.online() && (live() || shows() && publishing(p.build().Build)) }, p.load)
	every(cx, time.Second, func() bool { return shows() && live() }, h.tickSecond)
	// The page of the log has a feed of its own, so this one rests under it.
	follows := core.NewMemo(cx, func() bool { return shows() && live() })
	cx.Effect(func() {
		if follows.Get() {
			core.Untracked(cx, func() bool { p.feed.open(nil); return true })
		} else {
			p.feed.halt()
		}
	})
	every(cx, detailEvery, func() bool { return h.online() && follows.Get() && p.feed.broken() != nil }, func() { p.feed.open(nil) })
	// The log hears of a new state before the next look at the build.
	cx.Effect(func() {
		if s := p.feed.status.Get(); s != "" && s != p.detail.now().value.Status {
			core.Untracked(cx, func() bool { p.load(); return true })
		}
	})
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
	title := func() string {
		if b := p.detail.get(); b.known {
			return m.BuildNumber(int(b.value.Number))
		}
		return m.Build()
	}
	shown := page{titleFunc: title, testID: "build-page", back: back}
	if !p.h.s.demo {
		shown.trailing = []core.Node{ui.IconButton{Icon: lucide.Share, Label: m.ShareLink(), TestID: "share", OnPress: func() { p.h.share(p.id) }}}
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
		p.h.guarded(cx, p.detail.stands, p.load, p.content))
}

// buildKind is what a build's page is about, which its state decides.
type buildKind int

const (
	kindLive buildKind = iota
	// kindWaiting is a build that an owner or admin has to approve.
	kindWaiting
	kindFailed
	kindEnded
)

func kindOf(s cloudapi.BuildStatus) buildKind {
	switch {
	case s == cloudapi.BuildAwaitingApproval:
		return kindWaiting
	case !s.Ended():
		return kindLive
	case s == cloudapi.BuildFailed || s == cloudapi.BuildError:
		return kindFailed
	}
	return kindEnded
}

func (p *buildPage) content(cx *core.Scope) core.Node {
	kind := core.NewMemo(cx, func() buildKind { return kindOf(p.build().Status) })
	return core.Group{
		p.heading(cx),
		core.Show{When: func() bool { return p.build().Publication != "" }, Then: func(cx *core.Scope) core.Node {
			m := locales.For(cx)
			return group(cx, ui.FormRow{TestID: "publication", Title: destination(p.build().Target), DetailFunc: func() string { return releaseLook(m, p.build().Build).word }, DetailMaxLines: 3})
		}},
		core.Show{When: func() bool { return p.problem.Get() != "" }, Then: func(*core.Scope) core.Node { return trouble("problem", p.problem.Get) }},
		core.Show{When: func() bool { return len(p.build().Packages) > 0 }, Then: p.packages},
		core.Dynamic(func(cx *core.Scope) core.Node {
			switch kind.Get() {
			case kindWaiting:
				return core.Group{p.approval(cx), p.details(cx), p.cancelRow(cx)}
			case kindLive:
				return core.Group{p.live(cx), p.details(cx), p.cancelRow(cx)}
			case kindFailed:
				return core.Group{p.failure(cx), group(cx, p.againRow(cx)), p.details(cx)}
			}
			return core.Group{group(cx, p.logRow(cx), p.againRow(cx)), p.details(cx)}
		}),
	}
}

func (p *buildPage) details(cx *core.Scope) core.Node {
	m := locales.For(cx)
	return group(cx,
		ui.FormRow{Title: m.Repository(), Value: func() string { return p.build().Repository }},
		ui.FormRow{Title: m.Ref(), Value: func() string { return p.build().Ref }},
		ui.FormRow{Title: m.Commit(), Value: func() string { return shortCommit(p.build().CommitSHA) }},
		core.Show{When: func() bool { return p.build().Channel == cloudapi.ChannelStore }, Then: func(cx *core.Scope) core.Node {
			return ui.FormRow{Title: m.Target(), Value: func() string { return m.TargetForStore(targetName(p.build().Target)) }}
		}},
		ui.FormRow{Title: m.StartedBy(), Value: func() string {
			if b := p.build(); b.OnPush {
				return m.OnPush(b.CreatedBy)
			}
			return p.build().CreatedBy
		}},
		core.Show{When: func() bool { return p.build().ApprovedBy != "" }, Then: func(*core.Scope) core.Node {
			return ui.FormRow{Title: m.ApprovedBy(), TestID: "approved-by", Value: func() string { return p.build().ApprovedBy }}
		}},
		core.Show{When: func() bool { return p.build().Status.Ended() }, Then: func(cx *core.Scope) core.Node {
			return ui.FormRow{Title: m.Credits(), TestID: "credits", Value: func() string { return i18n.FormatInteger(cx.Env().Locale(), float64(p.build().BilledCredits)) }}
		}},
	)
}

// heading is how the build stands, and what it builds.
func (p *buildPage) heading(cx *core.Scope) core.Node {
	m := locales.For(cx)
	look := func() statusLook { return lookOf(m, p.build().Status) }
	word, said := core.NewMemo(cx, func() string { return look().word }), ""
	cx.Effect(func() {
		if now := word.Get(); now != said {
			if said != "" {
				cx.Announce(now)
			}
			said = now
		}
	})
	state := stateRow(look)
	state.TestID, state.TitleFunc, state.ValueStyle.FontVariant = "status", word.Get, core.FontTabularNums
	state.Value = func() string { return p.elapsed(p.h.second.Get()) }
	state.DetailFunc = func() string {
		b := p.build()
		return facts(repositoryName(b.Repository), targetName(b.Target), since(cx, p.h.clock.Get(), b.CreatedAt))
	}
	return group(cx, state,
		core.Show{When: func() bool { return p.reason(cx) != "" && len(p.build().FailureExcerpt) == 0 }, Then: func(cx *core.Scope) core.Node {
			return ui.FormRow{TitleFunc: func() string { return p.reason(cx) }, TestID: "reason"}
		}},
	)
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

// logRow opens the log.
func (p *buildPage) logRow(cx *core.Scope) ui.FormRow {
	return ui.FormRow{Title: locales.For(cx).OpenLogAtError(), TestID: "open-log", OnPress: func() { p.h.log(p.id) }}
}

// logCell holds lines of the log in a row of a list. Pressing it opens the log. said is what assistive technology reads of them.
func (p *buildPage) logCell(cx *core.Scope, testID string, said func() string, lines core.Node) core.Node {
	margin := ui.FormRowMargin(cx)
	return base.Button{LabelFunc: said, TestID: testID, OnPress: func(core.PressEvent) { p.h.log(p.id) },
		Style:     core.Style{Active: &core.Style{Background: core.ColorSurfaceHover}, FocusVisible: ui.FocusRing(-2)},
		StyleFunc: func() core.Style { return core.Style{Padding: core.Symmetric(10, margin())} }, Children: []core.Node{lines}}
}

// live is the last lines of the log while the build is under way.
func (p *buildPage) live(cx *core.Scope) core.Node {
	m := locales.For(cx)
	open := p.logRow(cx)
	open.Value = func() string {
		switch {
		case p.feed.refused.Get() != nil || len(p.feed.lines.Get()) == 0:
			return ""
		case p.feed.lost.Get():
			return m.Reconnecting()
		}
		return m.Following()
	}
	section := group(cx, core.Dynamic(func(cx *core.Scope) core.Node {
		lines := p.feed.lines.Get()
		if len(lines) == 0 {
			return ui.FormRow{TestID: "live-waiting", TitleStyle: core.Style{Color: core.ColorTextMuted}, TitleFunc: func() string {
				if err := cmp.Or(p.feed.refused.Get(), p.feed.broken()); err != nil {
					return describe(m, err)
				}
				switch {
				case !p.feed.tail.get().known:
					return m.Loading()
				case p.feed.lost.Get():
					return m.Reconnecting()
				}
				return m.WaitingForMachine()
			}}
		}
		out := make(core.Group, len(lines))
		for i, line := range lines {
			style := logType.Merge(core.Style{Color: core.ColorTextMuted})
			if i == len(lines)-1 {
				style.Color = core.ColorText
			}
			out[i] = core.Text{Content: plainLine(line.Text), MaxLines: 1, Style: style}
		}
		return p.logCell(cx, "live", func() string { return plainLine(lines[len(lines)-1].Text) }, out)
	}), open)
	section.Title = m.Log()
	return section
}

// excerpt is the lines of the log that say why the build failed.
func (p *buildPage) excerpt() string {
	var all strings.Builder
	for i, line := range p.build().FailureExcerpt {
		if i > 0 {
			all.WriteByte('\n')
		}
		all.WriteString(plainLine(line.Text))
	}
	return all.String()
}

// reason is why the build waits or how it ended. The server says it in English, but what people decided about a build is in the app's language.
func (p *buildPage) reason(cx *core.Scope) string {
	m, b := locales.For(cx), p.build()
	switch {
	case b.CancelledBy != "":
		return m.CancelledBy(b.CancelledBy)
	case b.Rejection != nil && b.Rejection.Reason != "":
		return m.RejectedBecause(b.Rejection.By, b.Rejection.Reason)
	case b.Rejection != nil:
		return m.RejectedBy(b.Rejection.By)
	case b.Status == cloudapi.BuildAwaitingApproval && b.Rights.Approve:
		// The rows that decide say it.
		return ""
	case b.Status == cloudapi.BuildAwaitingApproval:
		return m.ApprovalNeeded()
	}
	return b.Reason
}

// approval is what a build that waits would get, and the decision for those who may make it.
func (p *buildPage) approval(cx *core.Scope) core.Node {
	m := locales.For(cx)
	key := core.NewMemo(cx, func() string { return strings.Join(p.build().SignedWith, "\n") })
	return core.Group{
		core.Dynamic(func(cx *core.Scope) core.Node {
			if key.Get() == "" {
				return nil
			}
			var rows []core.Node
			for _, name := range strings.Split(key.Get(), "\n") {
				rows = append(rows, ui.FormRow{Icon: lucide.KeyRound, Symbol: "key", IconVariant: ui.FormRowIconPlain, Title: name, TestID: "signed-with"})
			}
			section := group(cx, rows...)
			section.Title = m.SigningCredentials()
			return section
		}),
		core.Show{When: func() bool { return p.build().Rights.Approve }, Then: func(cx *core.Scope) core.Node {
			return group(cx,
				ui.FormRow{Title: m.Approve(), Variant: ui.FormRowAccent, TestID: "approve", Disabled: p.blocked, OnPress: p.confirmApprove, Control: p.ring("approve")},
				ui.FormRow{Title: m.Reject(), Variant: ui.FormRowDanger, TestID: "reject", Disabled: p.blocked, OnPress: p.confirmReject, Control: p.ring("reject")})
		}},
	}
}

// failure is why the build failed, with the lines of the log that say it.
func (p *buildPage) failure(cx *core.Scope) core.Node {
	m := locales.For(cx)
	return group(cx,
		core.Show{When: func() bool { return len(p.build().FailureExcerpt) > 0 }, Then: func(cx *core.Scope) core.Node {
			return core.Group{
				ui.FormRow{Icon: lucide.OctagonX, Symbol: "xmark.octagon.fill", IconColor: core.ColorDanger, IconVariant: ui.FormRowIconPlain, TestID: "reason", TitleFunc: func() string {
					if reason := p.reason(cx); reason != "" {
						return reason
					}
					return lookOf(m, p.build().Status).word
				}},
				p.logCell(cx, "excerpt", p.excerpt, core.Dynamic(func(*core.Scope) core.Node {
					lines := p.build().FailureExcerpt
					out := make(core.Group, len(lines))
					for i, line := range lines {
						style := logType.Merge(core.Style{Color: core.ColorTextMuted})
						if isError(line.Text) {
							style.Color = core.ColorDanger
						}
						out[i] = core.Text{Content: plainLine(line.Text), Style: style}
					}
					return out
				})),
			}
		}},
		p.logRow(cx))
}

// blocked says that no change can start now, and busy that one is on its way.
func (p *buildPage) blocked() bool { return !p.h.online() || p.doing.Get() != "" }

func (p *buildPage) busy(name string) func() bool {
	return func() bool { return p.doing.Get() == name }
}

func (p *buildPage) againRow(cx *core.Scope) core.Node {
	return core.Show{When: func() bool { return p.build().Rights.Retry }, Then: func(cx *core.Scope) core.Node {
		return ui.FormRow{Title: locales.For(cx).BuildAgain(), Variant: ui.FormRowAccent, TestID: "again", Disabled: p.blocked, OnPress: p.chooseAgain, Control: p.ring("again")}
	}}
}

func (p *buildPage) cancelRow(cx *core.Scope) core.Node {
	// Rejecting a build that waits is how its approvers cancel it.
	return core.Show{When: func() bool { r := p.build().Rights; return r.Cancel && !r.Approve }, Then: func(cx *core.Scope) core.Node {
		return group(cx, ui.FormRow{Title: locales.For(cx).CancelBuild(), Variant: ui.FormRowDanger, TestID: "cancel", Disabled: p.blocked, OnPress: p.confirmCancel, Control: p.ring("cancel")})
	}}
}

// ring turns at the end of a row while its change is on its way.
func (p *buildPage) ring(name string) core.Node {
	return core.Show{When: p.busy(name), Then: func(*core.Scope) core.Node { return busySign("") }}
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

// decision names what the page shows, so that the server refuses it for anything else.
func (p *buildPage) decision() cloudapi.Approval {
	b := p.detail.now().value
	return cloudapi.Approval{CommitSHA: b.CommitSHA, Target: b.Target, Channel: b.Channel}
}

func (p *buildPage) confirmApprove() {
	m, in := locales.For(p.cx), p.decision()
	p.cx.ShowAlert(core.AlertConfig{Title: m.ApproveTitle(), Message: m.ApproveBody(), Actions: []core.AlertAction{
		{Label: m.Cancel(), Role: core.AlertCancel}, {Label: m.Approve()},
	}}, func(choice int) {
		if choice == 1 {
			change(p, "approve", func(ctx context.Context) (cloudapi.BuildDetail, error) {
				return p.h.s.client.ApproveBuild(ctx, p.id, in)
			}, p.changed)
		}
	})
}

func (p *buildPage) confirmReject() {
	m, in := locales.For(p.cx), p.decision()
	reason := &core.AlertInput{Placeholder: m.RejectReason()}
	p.cx.ShowAlert(core.AlertConfig{Title: m.RejectTitle(), Input: reason, Actions: []core.AlertAction{
		{Label: m.Cancel(), Role: core.AlertCancel}, {Label: m.Reject(), Role: core.AlertDestructive},
	}}, func(choice int) {
		if choice == 1 {
			in.Reason = reason.Value
			change(p, "reject", func(ctx context.Context) (cloudapi.BuildDetail, error) {
				return p.h.s.client.RejectBuild(ctx, p.id, in)
			}, p.changed)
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
		packages, files := cloudapi.SortPackages(b.Packages)
		for _, pkg := range packages {
			rows = append(rows, p.packageRow(cx, b.Build, pkg))
		}
		if len(files) > 0 && !p.h.s.demo {
			rows = append(rows, ui.FormRow{Icon: lucide.Files, Symbol: "doc.on.doc", IconVariant: ui.FormRowIconPlain, Title: m.MoreFiles(len(files)), TestID: "more-files", Accessory: ui.FormRowAccessoryExternal, OnPress: func() { p.h.browse("/builds/" + p.id) }})
		}
		section := group(cx, rows...)
		section.Title, section.TestID = m.Packages(), "packages"
		return section
	})
}

func (p *buildPage) packageRow(cx *core.Scope, b cloudapi.Build, pkg cloudapi.Package) core.Node {
	m := locales.For(cx)
	expired := func() bool { return !pkg.ExpiresAt.After(p.h.clock.Get()) }
	r := ui.FormRow{Icon: lucide.Package, Symbol: "shippingbox", IconVariant: ui.FormRowIconPlain, Title: pkg.Name, TestID: "package-" + pkg.ID, DetailFunc: func() string {
		size := fileSize(cx.Env().Locale(), pkg.Size)
		if expired() {
			return facts(size, m.PackageExpired())
		}
		return facts(size, m.PackageExpires(ago(cx, p.h.clock.Get(), pkg.ExpiresAt)))
	}}
	if p.h.s.demo {
		return r
	}
	button := ui.Button{Text: m.Open(), Variant: ui.ButtonTinted, Size: ui.SizeSmall, TestID: "web-" + pkg.ID, OnPress: func() { p.h.browse("/builds/" + p.id) }}
	if installable(cx, b, pkg) {
		button = ui.Button{Text: m.Install(), Size: ui.SizeSmall, TestID: "install-" + pkg.ID, OnPress: func() { p.installer.install(pkg) },
			Disabled: func() bool { return !p.h.online() || p.installer.state.Get().phase == installDownloading }}
		r.Below = core.View{Style: core.Style{Margin: core.Edges{Top: 6}}, Children: []core.Node{p.installer.view(cx, pkg)}}
	}
	r.Control = core.Show{When: func() bool { return !expired() }, Then: func(*core.Scope) core.Node { return button }}
	return r
}
