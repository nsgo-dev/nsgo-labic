package main

import (
	"context"
	"strings"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/ui"

	"github.com/nsgo-dev/nsgo-labic/app/locales"
	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

func (s *shell) settingsTab(cx *core.Scope) core.Node {
	stack := s.options
	end := newDeletion(cx, s)
	if s.a.tab.GetUntracked() == tabUsage {
		stack.Push(route{Page: pageUsage})
	}
	return stack.Stack(core.Style{FlexGrow: 1}, func(cx *core.Scope, r route, _ func() int) base.NavPage {
		back := func() { stack.Pop(1) }
		switch r.Page {
		case pageUsage:
			return s.usagePage(cx, back)
		case pageDevices:
			return s.devices(cx, back)
		case pageDelete:
			return end.page(cx, back)
		}
		m := locales.For(cx)
		name, server := s.s.User.Login, hostOf(s.s.Server)
		if s.s.demo {
			name, server = m.Demo(), ""
		}
		leave := ui.FormRow{Title: m.SignOut(), Variant: ui.FormRowDanger, TestID: "sign-out", OnPress: s.confirmSignOut}
		if s.s.demo {
			leave.Title, leave.OnPress = m.LeaveDemo(), s.a.signOut
		}
		last := group(cx, leave)
		var links, remove core.Node
		if !s.s.demo {
			links = group(cx,
				ui.FormRow{Icon: lucide.Smartphone, Symbol: "iphone", IconVariant: ui.FormRowIconPlain, Title: m.Devices(), TestID: "devices", OnPress: func() { stack.Push(route{Page: pageDevices}) }},
				ui.FormRow{Icon: lucide.Compass, Symbol: "safari", IconVariant: ui.FormRowIconPlain, Title: m.OpenWeb(), TestID: "settings-web", Accessory: ui.FormRowAccessoryExternal, OnPress: func() { s.browse("/") }},
			)
			gone := group(cx, ui.FormRow{Title: m.DeleteAccount(), TestID: "delete", OnPress: func() { stack.Push(route{Page: pageDelete}) }})
			gone.Footer = version(m)
			remove = gone
		} else {
			last.Footer = version(m)
		}
		return page{title: m.Settings(), testID: "settings-page"}.scrolling(cx, nil, nil,
			group(cx, ui.FormRow{Icon: lucide.CircleUserRound, Symbol: "person.crop.circle.fill", IconColor: core.ColorTextMuted, IconVariant: ui.FormRowIconPlain, Title: name, Detail: server, TestID: "account"}),
			group(cx, ui.FormRow{Title: m.Usage(), Icon: lucide.Gauge, Symbol: "gauge.with.needle.fill", IconVariant: ui.FormRowIconPlain, TestID: "open-usage", OnPress: func() { stack.Push(route{Page: pageUsage}) }}),
			links,
			s.messages(cx),
			group(cx, languageRow(cx, s.a), appearanceRow(cx, s.a)),
			last,
			remove,
		)
	})
}

func version(m locales.Messages) string {
	if v := core.App().Version; v != "" {
		return m.Version(v)
	}
	return ""
}

func languageRow(cx *core.Scope, a *app) core.Node {
	m := locales.For(cx)
	return ui.FormRow{Icon: lucide.Globe, Symbol: "globe", IconVariant: ui.FormRowIconPlain, Title: m.Language(), Control: ui.Select[string]{Label: m.Language(), TestID: "language", Style: core.Style{MaxWidth: core.Pt(180)}, Value: a.language.Get,
		Options: []ui.Option[string]{{Value: "", Label: m.FollowSystem(), TestID: "language-system"}, {Value: "en", Label: "English", TestID: "language-en"}, {Value: "zh-Hans", Label: "简体中文", TestID: "language-zh-Hans"}, {Value: "ja", Label: "日本語", TestID: "language-ja"}},
		OnChange: func(tag string) {
			set(a.language, tag)
			a.cx.SetLocale(tag)
		}}}
}

func appearanceRow(cx *core.Scope, a *app) core.Node {
	m := locales.For(cx)
	return ui.FormRow{Icon: lucide.SunMoon, Symbol: "circle.lefthalf.filled", IconVariant: ui.FormRowIconPlain, Title: m.Appearance(), Control: ui.Select[string]{Label: m.Appearance(), TestID: "appearance", Style: core.Style{MaxWidth: core.Pt(180)}, Value: a.appearance.Get,
		Options:  []ui.Option[string]{{Value: "", Label: m.FollowSystem(), TestID: "appearance-system"}, {Value: "light", Label: m.Light(), TestID: "appearance-light"}, {Value: "dark", Label: m.Dark(), TestID: "appearance-dark"}},
		OnChange: func(name string) { set(a.appearance, name) }}}
}

func (s *shell) confirmSignOut() {
	m := locales.For(s.a.cx)
	s.a.cx.ShowAlert(core.AlertConfig{Title: m.SignOutTitle(), Message: m.SignOutBody(), Actions: []core.AlertAction{
		{Label: m.Cancel(), Role: core.AlertCancel}, {Label: m.SignOut(), Role: core.AlertDestructive},
	}}, func(choice int) {
		if choice == 1 {
			s.a.signOut()
		}
	})
}

// devices lists where the account is signed in and ends one of those sign-ins.
func (s *shell) devices(cx *core.Scope, back func()) base.NavPage {
	m := locales.For(cx)
	o := ownerOf(cx)
	tokens := newRemote[[]cloudapi.TokenInfo](cx, s.a, s.s)
	problem := core.NewSignal(cx, "")
	load := func() {
		tokens.load(func(ctx context.Context) ([]cloudapi.TokenInfo, error) {
			page, err := s.s.client.Tokens(ctx)
			return page.Items, err
		}, nil)
	}
	load()
	end := func(t cloudapi.TokenInfo) {
		if t.Current {
			s.confirmSignOut()
			return
		}
		s.a.cx.ShowAlert(core.AlertConfig{Title: m.EndSessionTitle(t.Name), Actions: []core.AlertAction{
			{Label: m.Cancel(), Role: core.AlertCancel}, {Label: m.SignOut(), Role: core.AlertDestructive},
		}}, func(choice int) {
			if choice != 1 {
				return
			}
			problem.Set("")
			run(o, func(ctx context.Context) (struct{}, error) { return struct{}{}, s.s.client.RevokeToken(ctx, t.ID) }, func(_ struct{}, err error) {
				if s.a.heard(s.s, err) {
					return
				}
				if err != nil && cloudapi.CodeOf(err) != cloudapi.CodeNotFound {
					problem.Set(describe(m, err))
				}
				load()
			})
		})
	}
	return page{title: m.Devices(), testID: "devices-page", back: back}.scrolling(cx, nil, nil,
		core.Show{When: func() bool { return problem.Get() != "" }, Then: func(*core.Scope) core.Node {
			return trouble("devices-problem", problem.Get)
		}},
		s.guarded(cx, tokens.stands, load, func(cx *core.Scope) core.Node {
			return core.Dynamic(func(cx *core.Scope) core.Node {
				// This device stands apart, as ending its sign-in leaves the app.
				var current, others []core.Node
				for _, t := range tokens.get().value {
					r := ui.FormRow{Icon: lucide.Smartphone, Symbol: "iphone", IconVariant: ui.FormRowIconPlain, Title: t.Name, TestID: "device-" + t.ID,
						Control: ui.Button{Text: m.SignOut(), Variant: ui.ButtonGhostDanger, Size: ui.SizeSmall, TestID: "end-" + t.ID, Disabled: func() bool { return !s.online() }, OnPress: func() { end(t) }}}
					if t.Client != cloudapi.ClientApp {
						r.Icon, r.Symbol = lucide.Terminal, "terminal.fill"
					}
					if t.Current {
						r.Detail = m.ThisDevice()
						current = append(current, r)
						continue
					}
					if t.LastUsedAt != nil {
						r.DetailFunc = func() string { return m.LastUsed(since(cx, s.clock.Get(), *t.LastUsedAt)) }
					}
					others = append(others, r)
				}
				var cards core.Group
				for _, rows := range [][]core.Node{current, others} {
					if len(rows) > 0 {
						cards = append(cards, group(cx, rows...))
					}
				}
				return cards
			})
		}))
}

// outdated blocks an app that the server no longer serves. The builds the app saved can still be read.
func outdated(cx *core.Scope, a *app, s *session) core.Node {
	m := locales.For(cx)
	builds := newRemote[cloudapi.Page[cloudapi.Build]](cx, a, s)
	var workspace string
	if s != nil {
		storage := cx.Storage()
		core.Untracked(cx, func() bool {
			workspace, _ = storage.GetItem(cachePrefix + "workspace")
			for _, key := range storage.Keys() {
				if name, ok := strings.CutPrefix(key, cachePrefix+"builds/"); ok && (workspace == "" || workspace == name) {
					builds.recall("builds/" + name)
				}
			}
			return true
		})
	}
	saved := builds.now()
	now := cx.WallTime()
	var rows []core.Node
	for _, b := range saved.value.Items {
		look := lookOf(m, b.Status)
		rows = append(rows, ui.FormRow{Icon: look.icon, Symbol: look.symbol, IconColor: look.color, IconVariant: ui.FormRowIconPlain,
			Title: facts(repositoryName(b.Repository), targetName(b.Target)), Detail: facts(look.word, b.Ref, ago(cx, now, b.CreatedAt))})
	}
	content := []core.Node{message{symbol: "arrow.up.circle", icon: lucide.CircleArrowUp, title: m.UpdateTitle(), body: m.UpdateBody(), testID: "outdated"}}
	if len(rows) > 0 {
		section := group(cx, rows...)
		section.Title, section.TestID = m.SavedBuilds(since(cx, now, saved.at)), "saved-builds"
		content = append(content, section)
	}
	leave := ui.FormRow{Title: m.Back(), Variant: ui.FormRowAccent, TestID: "outdated-back", OnPress: func() { a.phase.Set(phaseSignedOut) }}
	if s != nil {
		leave = ui.FormRow{Title: m.SignOut(), Variant: ui.FormRowDanger, TestID: "sign-out", OnPress: a.signOut}
	}
	return alone(cx, page{title: m.AppName(), inline: true, testID: "outdated-page"}, append(content, group(cx, leave))...)
}
