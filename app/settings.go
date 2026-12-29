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
	stack := base.NewNav(cx, route{})
	return stack.Stack(core.Style{FlexGrow: 1}, func(cx *core.Scope, r route, _ func() int) base.NavPage {
		if r.Page == pageDevices {
			return s.devices(cx, func() { stack.Pop(1) })
		}
		m := locales.For(cx)
		account := []core.Node{ui.FormRow{Icon: lucide.CircleUser, Title: s.s.User.Login, Detail: strings.TrimPrefix(s.s.Server, "https://"), TestID: "account"}}
		if s.s.demo {
			account = []core.Node{ui.FormRow{Icon: lucide.CircleUser, Title: m.Demo(), TestID: "account"}}
		} else {
			account = append(account, ui.FormRow{Icon: lucide.Smartphone, Title: m.Devices(), TestID: "devices", OnPress: func() { stack.Push(route{Page: pageDevices}) }},
				ui.FormRow{Icon: lucide.ExternalLink, Title: m.OpenWeb(), TestID: "settings-web", OnPress: func() { s.browse("/") }})
		}
		leave := ui.FormRow{Title: m.SignOut(), Variant: ui.FormRowDanger, TestID: "sign-out", OnPress: s.confirmSignOut}
		if s.s.demo {
			leave.Title, leave.OnPress = m.LeaveDemo(), s.a.signOut
		}
		return page{title: m.Settings(), testID: "settings-page"}.scrolling(cx, nil, nil,
			ui.FormSection{Children: account},
			ui.FormSection{Children: []core.Node{languageRow(cx, s.a), appearanceRow(cx, s.a)}},
			ui.FormSection{Children: []core.Node{leave}, Footer: version(m)},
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
	return ui.FormRow{Icon: lucide.Languages, Title: m.Language(), Control: ui.Select[string]{Label: m.Language(), TestID: "language", Style: core.Style{Width: core.Pt(150)}, Value: a.language.Get,
		Options: []ui.Option[string]{{Value: "", Label: m.FollowSystem(), TestID: "language-system"}, {Value: "en", Label: "English", TestID: "language-en"}, {Value: "zh-Hans", Label: "简体中文", TestID: "language-zh-Hans"}},
		OnChange: func(tag string) {
			set(a.language, tag)
			a.cx.SetLocale(tag)
		}}}
}

func appearanceRow(cx *core.Scope, a *app) core.Node {
	m := locales.For(cx)
	return ui.FormRow{Icon: lucide.SunMoon, Title: m.Appearance(), Control: ui.Select[string]{Label: m.Appearance(), TestID: "appearance", Style: core.Style{Width: core.Pt(150)}, Value: a.appearance.Get,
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
			return notice{icon: lucide.CircleAlert, color: core.ColorDanger, testID: "devices-problem", text: problem.Get}
		}},
		s.guarded(cx, tokens.stands, load, 3, func(cx *core.Scope) core.Node {
			return core.Dynamic(func(cx *core.Scope) core.Node {
				var rows []core.Node
				for _, t := range tokens.get().value {
					row := ui.FormRow{Icon: lucide.Smartphone, Title: t.Name, TestID: "device-" + t.ID,
						Control: ui.Button{Text: m.SignOut(), Variant: ui.ButtonGhost, Size: ui.SizeSmall, TestID: "end-" + t.ID, Disabled: func() bool { return !s.online() }, OnPress: func() { end(t) }}}
					if t.Client != cloudapi.ClientApp {
						row.Icon = lucide.Terminal
					}
					if t.Current {
						row.Detail = m.ThisDevice()
					} else if t.LastUsedAt != nil {
						row.DetailFunc = func() string { return m.LastUsed(ago(cx, s.clock.Get(), *t.LastUsedAt)) }
					}
					rows = append(rows, row)
				}
				return ui.FormSection{Children: rows}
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
		rows = append(rows, ui.FormRow{Leading: icon(look.icon, 20, look.color), Title: repositoryName(b.Repository) + " · " + targetName(b.Target), Detail: look.word + " · " + b.Ref + " · " + ago(cx, now, b.CreatedAt)})
	}
	content := []core.Node{message{icon: lucide.CircleArrowUp, title: m.UpdateTitle(), body: m.UpdateBody(), testID: "outdated"}}
	if len(rows) > 0 {
		content = append(content, ui.FormSection{Title: m.SavedBuilds(ago(cx, now, saved.at)), TestID: "saved-builds", Children: rows})
	}
	if s != nil {
		content = append(content, ui.Button{Text: m.SignOut(), Variant: ui.ButtonGhost, TestID: "sign-out", Style: core.Style{AlignSelf: core.AlignCenter}, OnPress: a.signOut})
	} else {
		content = append(content, ui.Button{Text: m.Back(), Variant: ui.ButtonGhost, TestID: "outdated-back", Style: core.Style{AlignSelf: core.AlignCenter}, OnPress: func() { a.phase.Set(phaseSignedOut) }})
	}
	return core.Scroll{Style: core.Style{FlexGrow: 1}, StyleFunc: background(cx), Children: []core.Node{core.View{
		Style: core.Style{Gap: 20, Padding: core.All(pad), PaddingEnv: core.EnvEdges{Top: core.EnvSafeArea, Bottom: core.EnvSafeArea}}, Children: content,
	}}}
}
