package main

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/ui"

	"github.com/nsgo-dev/nsgo-labic/app/locales"
	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

const (
	// appID is nsgo.yaml's id, which is the scheme of cloudapi.AppRedirect too.
	appID      = "dev.nsgo.cloud"
	pageServer = "server"
	pagePair   = "pair"
	// signInTime is how long the browser may take, two-factor sign-in to GitHub included.
	signInTime = 10 * time.Minute
)

// signIn is the way in: through the browser, or with a code that a signed-in browser shows.
type signIn struct {
	owner
	a     *app
	stack *base.Nav[route]
	// step says what the sign-in waits for.
	step    *core.Signal[signInStep]
	problem *core.Signal[string]
	stop    func()
	address *core.Signal[string]
	code    *core.Signal[string]
}

type signInStep int

const (
	stepIdle signInStep = iota
	stepServer
	stepBrowser
	stepToken
)

// plainLocal reports whether the app may use plain http on the local network, which only a development build may.
func plainLocal() bool { return core.App().Development }

func welcome(cx *core.Scope, a *app) core.Node {
	s := &signIn{owner: ownerOf(cx), a: a, stack: base.NewNav(cx, route{}), stop: func() {},
		step: core.NewSignal(cx, stepIdle), problem: core.NewSignal(cx, ""), address: core.NewSignal(cx, core.Untracked(cx, a.server.Get)), code: core.NewSignal(cx, "")}
	if core.Untracked(cx, a.ended.Get) {
		s.problem.Set(locales.For(cx).ErrorSignedOut())
	}
	cx.Cleanup(func() { s.stop() })
	cx.Effect(func() {
		code := a.pairing.Get()
		if code == "" {
			return
		}
		a.pairing.Set("")
		s.code.Set(code)
		if routes := core.Untracked(cx, s.stack.Routes); routes[len(routes)-1].Page != pagePair {
			s.show(pagePair)
		}
	})
	back := func() { s.stack.Pop(1) }
	return s.stack.Stack(core.Style{FlexGrow: 1}, func(cx *core.Scope, r route, _ func() int) base.NavPage {
		switch r.Page {
		case pageServer:
			return s.serverPage(cx, back)
		case pagePair:
			return s.pairPage(cx, back)
		}
		return s.first(cx)
	})
}

func hostOf(server string) string { return strings.TrimPrefix(server, "https://") }

// UIKit's prominent glass buttons use white labels. Keep the deeper blue behind them in both appearances without darkening links or the navigation bar.
func signInButtonTheme(cx *core.Scope) {
	if onGlass(cx) {
		t := cx.Theme().Clone()
		t.Dark.Accent, t.Dark.AccentText = t.Light.Accent, t.Light.AccentText
		cx.SetTheme(t)
	}
}

// signInRoom is the height of the welcome page's three buttons, which what takes their place keeps.
const signInRoom core.Points = 160

func (s *signIn) first(cx *core.Scope) base.NavPage {
	m := locales.For(cx)
	idle := func() bool { return s.step.Get() == stepIdle }
	middle := core.Style{TextAlign: core.TextAlignCenter}
	// The mark stands a little above the middle, higher on short screens.
	above := func() core.Style {
		return core.Style{Height: core.Pt(cx.Env().Window().Height * 0.2)}
	}
	return base.NavPage{TestID: "welcome", HeaderHidden: true, Style: core.Style{Background: colorPage}, Children: []core.Node{core.Scroll{
		FlexContent: true, Style: core.Style{FlexGrow: 1}, Children: []core.Node{core.View{
			Style: core.Style{FlexGrow: 1, Width: core.Pct(100), MaxWidth: core.Pt(440), AlignSelf: core.AlignCenter, Padding: core.Symmetric(0, 24), PaddingEnv: core.EnvEdges{Top: core.EnvSafeArea, Bottom: core.EnvSafeArea}},
			Children: []core.Node{
				core.View{Style: core.Style{FlexShrink: core.NoShrink}, StyleFunc: above},
				core.View{Style: core.Style{AlignItems: core.AlignCenter}, Children: []core.Node{
					mark(112),
					core.Text{Content: m.AppName(), Role: core.RoleHeader, Style: core.Style{FontSize: 34, LineHeight: 41, FontWeight: ui.Bold, Margin: core.Edges{Top: 24}}.Merge(middle)},
					core.Text{Content: m.Tagline(), Style: core.Style{FontSize: 17, LineHeight: 23, Color: core.ColorTextMuted, Margin: core.Edges{Top: 6}}.Merge(middle)},
				}},
				core.View{Style: core.Style{FlexGrow: 1, MinHeight: core.Pt(24)}},
				core.Show{When: func() bool { return s.problem.Get() != "" }, Then: func(*core.Scope) core.Node {
					return core.View{Style: core.Style{Padding: core.Edges{Bottom: 12}}, Children: []core.Node{trouble("sign-in-problem", s.problem.Get)}}
				}},
				core.Show{When: idle, Then: func(cx *core.Scope) core.Node {
					signInButtonTheme(cx)
					return core.View{Children: []core.Node{
						ui.Button{Text: m.SignInGitHub(), Icon: githubSVG, Size: ui.SizeLarge, TestID: "sign-in", Style: mainButton, OnPress: s.browser},
						ui.Button{Text: m.PairWithCode(), Icon: lucide.QrCode, Variant: ui.ButtonSecondary, Size: ui.SizeLarge, TestID: "pair", Style: mainButton.Merge(core.Style{Margin: core.Edges{Top: 12}}), OnPress: func() { s.show(pagePair) }},
						ui.Button{Text: m.TryDemo(), Variant: ui.ButtonGhost, Size: ui.SizeLarge, TestID: "demo", Style: mainButton.Merge(core.Style{Margin: core.Edges{Top: 4}}), OnPress: s.a.openDemo},
					}}
				}, Else: func(*core.Scope) core.Node {
					return core.View{Style: core.Style{Height: core.Pt(signInRoom), AlignItems: core.AlignCenter, JustifyContent: core.JustifyCenter, Gap: 14}, Children: []core.Node{
						busySign(m.SigningIn()),
						core.Text{TestID: "sign-in-step", LiveRegion: core.LiveRegionPolite, Style: rowSub.Merge(middle), ContentFunc: func() string {
							if s.step.Get() == stepBrowser {
								return m.FinishInBrowser()
							}
							return m.SigningIn()
						}},
						ui.Button{Text: m.Cancel(), Variant: ui.ButtonSecondary, TestID: "sign-in-cancel", OnPress: s.cancel},
					}}
				}},
				ui.Button{TextFunc: func() string { return hostOf(s.a.server.Get()) }, LabelFunc: func() string { return m.ServerNamed(hostOf(s.a.server.Get())) }, Icon: lucide.Server, Variant: ui.ButtonGhost, Size: ui.SizeSmall, TestID: "server",
					Style: core.Style{AlignSelf: core.AlignCenter, Margin: core.Edges{Top: 8}}, Disabled: func() bool { return !idle() }, OnPress: func() { s.show(pageServer) }},
			},
		}},
	}}}
}

// mark is the app's sign: the NSGo ring on the Cloud tile.
func mark(size core.Points) core.Node {
	return core.Icon{SVGFunc: markSVG, Style: core.Style{Width: core.Pt(size), Height: core.Pt(size)}}
}

func (s *signIn) show(page string) {
	s.problem.Set("")
	s.stack.Push(route{Page: page})
}

func (s *signIn) cancel() {
	s.stop()
	s.stop = func() {}
	s.step.Set(stepIdle)
}

// attempt starts a sign-in that cancel ends.
func (s *signIn) attempt() owner {
	s.stop()
	ctx, stop := context.WithCancel(s.ctx)
	s.stop = stop
	s.problem.Set("")
	s.step.Set(stepServer)
	return owner{cx: s.cx, ctx: ctx}
}

func (s *signIn) fail(text string) {
	s.cancel()
	s.problem.Set(text)
}

// reach checks that a server answers and still serves this app, before anything else depends on it. A server on the local network needs the user's permission first.
func (s *signIn) reach(o owner, server string, then func()) {
	check := func() {
		client := s.a.client(server, "")
		run(o, client.Meta, func(meta cloudapi.Meta, err error) {
			if o.ctx.Err() != nil {
				return
			}
			m := locales.For(s.cx)
			switch {
			case cloudapi.CodeOf(err) == cloudapi.CodeClientOutdated, err == nil && !meta.Serves(clientName(s.cx)):
				s.cancel()
				s.a.phase.Set(phaseOutdated)
			case err != nil:
				s.fail(describe(m, err))
			default:
				then()
			}
		})
	}
	if !cloudapi.PrivateServer(server) {
		check()
		return
	}
	s.cx.RequestPermission(core.PermissionLocalNetwork, func(status core.PermissionStatus) {
		if o.ctx.Err() != nil {
			return
		}
		if status == core.PermissionDenied {
			s.fail(locales.For(s.cx).LocalNetworkDenied())
			return
		}
		check()
	})
}

func (s *signIn) browser() {
	o, server := s.attempt(), s.a.server.GetUntracked()
	s.reach(o, server, func() {
		s.step.Set(stepBrowser)
		auth := cloudapi.NewAuthorization(cloudapi.ClientApp, deviceName(s.cx), cloudapi.AppScopes)
		end := s.cx.AuthSession(func(redirect string) string { return auth.URL(server, redirect) },
			core.AuthSessionOptions{Scheme: appID, Path: "/auth", Timeout: signInTime}, func(callback string, err error) {
				if o.ctx.Err() != nil {
					return
				}
				m := locales.For(s.cx)
				if err != nil {
					switch {
					case errors.Is(err, core.AuthCancelled):
						// The user closed the browser and knows it.
						s.cancel()
					case errors.Is(err, core.AuthTimeout):
						s.fail(m.SignInTimeout())
					default:
						s.fail(m.SignInFailed())
					}
					return
				}
				request, err := auth.Exchange(callback)
				if errors.Is(err, cloudapi.ErrAccessDenied) {
					s.fail(m.SignInDenied())
					return
				}
				if err != nil {
					s.fail(m.SignInFailed())
					return
				}
				s.token(o, server, m.SignInFailed(), func(ctx context.Context, c *cloudapi.Client) (cloudapi.Token, error) {
					return c.ExchangeCode(ctx, request)
				})
			})
		// Ending the session touches the page, so it happens where cancel runs and not on the context's goroutine.
		stop := s.stop
		s.stop = func() { stop(); end() }
	})
}

// token gets a token and signs in with it. wrong is what a refused code means.
func (s *signIn) token(o owner, server, wrong string, get func(context.Context, *cloudapi.Client) (cloudapi.Token, error)) {
	s.step.Set(stepToken)
	client := s.a.client(server, "")
	run(o, func(ctx context.Context) (cloudapi.Token, error) { return get(ctx, client) }, func(t cloudapi.Token, err error) {
		switch {
		case o.ctx.Err() != nil:
		case cloudapi.CodeOf(err) == cloudapi.CodeUnauthenticated:
			s.fail(wrong)
		case err != nil:
			s.fail(describe(locales.For(s.cx), err))
		default:
			set(s.a.server, server)
			s.a.signIn(server, t)
		}
	})
}

func deviceName(cx *core.Scope) string {
	if name := core.Untracked(cx, cx.Env().DeviceName); name != "" {
		return name
	}
	switch core.Untracked(cx, cx.Env().OS) {
	case core.OSIOS:
		return "iPhone"
	case core.OSAndroid:
		return "Android"
	}
	return "NSGo Cloud"
}

func (s *signIn) serverPage(cx *core.Scope, back func()) base.NavPage {
	m := locales.For(cx)
	wrong := core.NewSignal(cx, "")
	save := func() {
		server, err := cloudapi.ParseServer(s.address.GetUntracked(), plainLocal())
		switch {
		case errors.Is(err, cloudapi.ErrPlainHTTP):
			wrong.Set(m.ServerNeedsHTTPS())
			return
		case err != nil:
			wrong.Set(m.ServerInvalid())
			return
		}
		set(s.a.server, server)
		s.address.Set(server)
		back()
	}
	field := group(cx, ui.FormField{Title: m.Address(), Input: base.Input{TestID: "server-address", Value: s.address.Get, Placeholder: defaultServer, KeyboardType: core.KeyboardURL,
		AutoCapitalize: core.AutoCapitalizeNone, NoAutoCorrect: true, ReturnKeyType: core.ReturnKeyDone, Invalid: func() bool { return wrong.Get() != "" },
		OnChange: func(text string) { s.address.Set(text); wrong.Set("") }, OnSubmit: func(string) { save() }}})
	return page{title: m.Server(), testID: "server-page", back: back}.scrolling(cx, nil, nil,
		field,
		core.Show{When: func() bool { return wrong.Get() != "" }, Then: func(*core.Scope) core.Node { return trouble("server-problem", wrong.Get) }},
		group(cx, ui.FormRow{Title: m.Save(), Variant: ui.FormRowAccent, TestID: "server-save", OnPress: save}),
		core.Show{When: func() bool { return s.a.server.Get() != defaultServer }, Then: func(cx *core.Scope) core.Node {
			return group(cx, ui.FormRow{Title: m.UseDefault(hostOf(defaultServer)), Variant: ui.FormRowAccent, TestID: "server-default", OnPress: func() { s.address.Set(defaultServer); save() }})
		}},
	)
}

func (s *signIn) pairPage(cx *core.Scope, back func()) base.NavPage {
	m := locales.For(cx)
	busy := func() bool { return s.step.Get() != stepIdle }
	middle := core.Style{TextAlign: core.TextAlignCenter}
	enter := func(variant ui.ButtonVariant) core.Node {
		return ui.Button{Text: m.SignIn(), Variant: variant, Size: ui.SizeLarge, TestID: "pair-submit", Style: mainButton, Busy: busy, Disabled: func() bool { return strings.TrimSpace(s.code.Get()) == "" }, OnPress: func() { s.pair(s.code.GetUntracked()) }}
	}
	code := group(cx, ui.FormField{Title: m.Code(), Input: base.Input{TestID: "pair-code", Placeholder: "XXXX-XXXX-XXXX", Value: s.code.Get, OnChange: s.code.Set, AutoCapitalize: core.AutoCapitalizeCharacters, NoAutoCorrect: true, Disabled: busy,
		ReturnKeyType: core.ReturnKeyGo, OnSubmit: func(text string) { s.pair(text) }}})
	code.Footer, code.TitleFunc = m.CodeLasts(), func() string {
		if cx.Env().CanScanCode() {
			return m.OrType()
		}
		return ""
	}
	return page{testID: "pair-page", back: func() { s.cancel(); back() }}.scrolling(cx, nil, nil,
		core.View{Style: core.Style{AlignItems: core.AlignCenter, Padding: core.Edges{Top: 6}}, Children: []core.Node{
			core.Icon{SVGFunc: lucide.ScanQrCode, Symbol: &core.Symbol{Name: "qrcode.viewfinder", Weight: core.FontWeight(300)}, Style: core.Style{FontSize: 92, Color: core.ColorAccent}},
			core.Text{Content: m.PairTitle(), Role: core.RoleHeader, Style: core.Style{FontSize: 28, LineHeight: 34, FontWeight: ui.Bold, Margin: core.Edges{Top: 18}}.Merge(middle)},
			core.Text{Content: m.PairHow(hostOf(s.a.server.GetUntracked())), Style: core.Style{FontSize: 17, LineHeight: 23, Color: core.ColorTextMuted, Margin: core.Edges{Top: 7}}.Merge(middle)},
		}},
		core.Show{When: func() bool { return s.problem.Get() != "" }, Then: func(*core.Scope) core.Node { return trouble("pair-problem", s.problem.Get) }},
		core.Show{When: cx.Env().CanScanCode, Then: func(cx *core.Scope) core.Node {
			signInButtonTheme(cx)
			return ui.Button{Text: m.Scan(), Icon: lucide.ScanQrCode, Size: ui.SizeLarge, TestID: "scan", Style: mainButton, Disabled: busy, OnPress: s.scan}
		}},
		code,
		core.Show{When: cx.Env().CanScanCode, Then: func(*core.Scope) core.Node { return enter(ui.ButtonSecondary) }, Else: func(cx *core.Scope) core.Node {
			signInButtonTheme(cx)
			return enter(ui.ButtonPrimary)
		}},
	)
}

func (s *signIn) scan() {
	s.problem.Set("")
	s.cx.ScanCode(core.ScanOptions{}, func(code *core.ScannedCode, err error) {
		switch {
		case err != nil:
			s.problem.Set(locales.For(s.cx).ScanFailed())
		case code != nil:
			s.pairWith(code.Text, false)
		}
	})
}

// pair takes a typed code, or the whole address behind one.
func (s *signIn) pair(text string) { s.pairWith(strings.TrimSpace(text), true) }

func (s *signIn) pairWith(text string, typed bool) {
	m := locales.For(s.cx)
	server, code, err := cloudapi.ParsePairingURL(text, plainLocal())
	switch {
	case errors.Is(err, cloudapi.ErrPlainHTTP):
		s.problem.Set(m.ServerNeedsHTTPS())
		return
	case err != nil && typed && text != "" && !strings.ContainsAny(text, ":/"):
		server, code = s.a.server.GetUntracked(), text
	case err != nil:
		s.problem.Set(m.NotAPairingCode())
		return
	}
	enter := func() {
		o, request := s.attempt(), cloudapi.PairRequest{Code: code, Client: cloudapi.ClientApp, Device: deviceName(s.cx)}
		s.reach(o, server, func() {
			s.token(o, server, m.CodeExpired(), func(ctx context.Context, c *cloudapi.Client) (cloudapi.Token, error) {
				return c.Pair(ctx, request)
			})
		})
	}
	if server == s.a.server.GetUntracked() {
		enter()
		return
	}
	// Whoever printed the code chose the server, so the user confirms it.
	s.cx.ShowAlert(core.AlertConfig{Title: m.OtherServerTitle(hostOf(server)), Message: m.OtherServerBody(), Actions: []core.AlertAction{
		{Label: m.Cancel(), Role: core.AlertCancel}, {Label: m.Continue()},
	}}, func(choice int) {
		if choice == 1 {
			enter()
		}
	})
}
