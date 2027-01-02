package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/mobile"
	"github.com/nsgo-dev/nsgo/ui"

	"github.com/nsgo-dev/nsgo-labic/app/locales"
	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

const (
	defaultServer = "https://cloud.nsgo.dev"
	// accountSecret is where the platform's secure store keeps the account.
	accountSecret = "account"
	// cachePrefix starts the storage keys of what the app saved of an account, which signing out erases.
	cachePrefix = "cache/"
)

// app is what outlives a sign-in.
type app struct {
	owner
	transport http.RoundTripper
	// phase says what the app shows.
	phase *core.Signal[phase]
	// session is the signed-in account while phase is phaseSignedIn or phaseOutdated.
	session *core.Signal[*session]
	// ended is set after the server ended a session, until the next sign-in.
	ended *core.Signal[bool]
	// target is the build a session showed when it ended, which the next sign-in opens again.
	target string
	// showing returns the build on the screen.
	showing func() string
	// show opens a build while a workspace shows.
	show func(id string)
	// link is an address of the server that the system gave the app, until the app can open it.
	link string
	// pairing is the code of such an address, which the sign-in takes over.
	pairing    *core.Signal[string]
	server     *core.Persisted[string]
	appearance *core.Persisted[string]
	language   *core.Persisted[string]
	tab        *core.Persisted[int]
	// demoStep is how long a build of the demo takes for each step.
	demoStep time.Duration
}

type phase int

const (
	phaseStarting phase = iota
	phaseSignedOut
	phaseSignedIn
	phaseOutdated
)

// account is a sign-in as the secure store keeps it. The token stays with its server, so it is never sent to another.
type account struct {
	Server string        `json:"server"`
	Token  string        `json:"token"`
	User   cloudapi.User `json:"user"`
}

// key tells accounts apart without the token.
func (a account) key() string { return a.User.ID + "@" + a.Server }

// session is an account in use.
type session struct {
	account
	client *cloudapi.Client
	demo   bool
	// told are the events that the demo shows notifications of, and ask has someone start a build that needs an approval. Only the demo has them.
	told *core.Signal[[]string]
	ask  func()
	// deleting says that the server was asked to delete the account and may have done so.
	deleting bool
}

func newApp(cx *core.Scope, transport http.RoundTripper) *app {
	return &app{
		owner: ownerOf(cx), transport: transport, demoStep: 2 * time.Second,
		phase: core.NewSignal(cx, phaseStarting), session: core.NewSignal[*session](cx, nil), ended: core.NewSignal(cx, false), pairing: core.NewSignal(cx, ""),
		server:     core.NewPersisted(cx, "server", defaultServer, core.PersistOptions{}),
		appearance: core.NewPersisted(cx, "appearance", "", core.PersistOptions{}),
		language:   core.NewPersisted(cx, "language", "", core.PersistOptions{}),
		// "tab" counted a tab for new builds too.
		tab: core.NewPersisted(cx, "section", tabBuilds, core.PersistOptions{}),
	}
}

func (a *app) view() core.Node {
	ui.SetAdapt(a.cx, ui.Adapt{Touch: ui.TouchAuto, Compact: ui.CompactAuto, System: ui.SystemAuto})
	setTheme(a.cx)
	if tag := a.language.Get(); tag != "" {
		a.cx.SetLocale(tag)
	}
	a.cx.Effect(func() { a.cx.SetAppearance(appearances[a.appearance.Get()]) })
	dir, yesterday := packageDir(a.cx), time.Now().Add(-24*time.Hour)
	go cleanPackages(dir, yesterday)
	a.cx.OnNotificationPress(a.pressed)
	mobile.OnOpenLinks(a.cx, a.opened)
	a.restore()
	return core.Dynamic(func(cx *core.Scope) core.Node {
		// A language change builds the pages again, so they read their words once.
		cx.Env().Locale()
		switch s := a.session.Get(); a.phase.Get() {
		case phaseSignedOut:
			return welcome(cx, a)
		case phaseSignedIn:
			return showHome(cx, a, s)
		case phaseOutdated:
			return outdated(cx, a, s)
		}
		return core.View{Style: ui.FillRest, StyleFunc: background(cx)}
	})
}

func (a *app) secrets() core.Secrets { return guarded(a.cx.Secrets()) }

// guarded keeps secrets on this device.
func guarded(s core.Secrets) core.Secrets {
	s.Accessible = core.SecretAfterFirstUnlockThisDeviceOnly
	return s
}

// restore signs in with the account of the last run.
func (a *app) restore() {
	secrets := a.secrets()
	run(a.owner, func(context.Context) (account, error) { return savedAccount(secrets) }, func(saved account, err error) {
		if err != nil {
			log.Print("read the account: ", err)
		}
		if saved.Token == "" {
			a.phase.Set(phaseSignedOut)
			a.follow()
			return
		}
		a.open(a.newSession(saved))
	})
}

// savedAccount is the account of the last sign-in. Without one it has no token.
func savedAccount(secrets core.Secrets) (account, error) {
	var saved account
	text, ok, err := secrets.Get(accountSecret)
	if err != nil || !ok {
		return saved, err
	}
	err = json.Unmarshal([]byte(text), &saved)
	return saved, err
}

func (a *app) newSession(acc account) *session {
	return &session{account: acc, client: a.client(acc.Server, acc.Token)}
}

// client returns a client of a server. An empty token is for calls before the sign-in.
func (a *app) client(server, token string) *cloudapi.Client {
	return cloudapi.New(server, cloudapi.Options{Token: token, Name: clientName(a.cx), Transport: a.transport})
}

func clientName(cx *core.Scope) string {
	platform := "app"
	switch core.Untracked(cx, cx.Env().OS) {
	case core.OSIOS:
		platform = "ios"
	case core.OSAndroid:
		platform = "android"
	}
	return clientNameOn(platform)
}

func clientNameOn(platform string) string {
	version := core.App().Version
	if version == "" {
		version = "0.0.0"
	}
	return platform + "/" + version
}

// signIn keeps a new token and shows its account.
func (a *app) signIn(server string, t cloudapi.Token) {
	acc := account{Server: server, Token: t.Token, User: t.User}
	text, err := json.Marshal(acc)
	if err != nil {
		log.Print("save the account: ", err)
		return
	}
	secrets := a.secrets()
	run(a.owner, func(context.Context) (struct{}, error) { return struct{}{}, secrets.Set(accountSecret, string(text)) }, func(_ struct{}, err error) {
		if err != nil {
			// The session still works until the app closes.
			log.Print("save the account: ", err)
			m := locales.For(a.cx)
			a.cx.ShowAlert(core.AlertConfig{Title: m.NotStoredTitle(), Message: m.NotStoredBody()}, nil)
		}
	})
	a.open(a.newSession(acc))
}

// open shows a session. What the app saved of another account goes first.
func (a *app) open(s *session) {
	if !s.demo {
		storage := a.cx.Storage()
		if of, _ := storage.GetItem(cachePrefix + "of"); of != s.key() {
			a.silence()
			a.eraseCache()
			a.target = ""
			keep(a.cx, cachePrefix+"of", s.key())
		}
	}
	a.session.Set(s)
	a.phase.Set(phaseSignedIn)
	a.ended.Set(false)
	a.follow()
}

func (a *app) eraseCache() {
	storage := a.cx.Storage()
	for _, key := range storage.Keys() {
		if strings.HasPrefix(key, cachePrefix) {
			storage.RemoveItem(key)
		}
	}
}

// signOut ends the session here at once, and on the server if it can be reached.
func (a *app) signOut() {
	s := a.session.GetUntracked()
	if s == nil {
		return
	}
	if !s.demo {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := s.client.RevokeToken(ctx, cloudapi.CurrentToken); err != nil && cloudapi.CodeOf(err) != cloudapi.CodeUnauthenticated {
				log.Print("end the session on the server: ", err)
			}
		}()
	}
	a.clear()
}

// clear ends the session here and erases what the app saved of its account.
func (a *app) clear() {
	if !a.session.GetUntracked().demo {
		a.forget()
		a.silence()
		a.eraseCache()
		go cleanPackages(packageDir(a.cx), time.Now())
	} else {
		a.cx.CloseNotifications()
	}
	a.target = ""
	a.tab.Reset()
	a.leave()
}

// forget removes the token from the secure store.
func (a *app) forget() {
	secrets := a.secrets()
	run(a.owner, func(context.Context) (struct{}, error) { return struct{}{}, secrets.Delete(accountSecret) }, func(_ struct{}, err error) {
		if err != nil {
			log.Print("remove the account: ", err)
		}
	})
}

func (a *app) leave() {
	a.showing, a.show = nil, nil
	a.phase.Set(phaseSignedOut)
	a.session.Set(nil)
}

// heard looks at the answer of any call for what concerns the whole app, and reports whether the session is over.
func (a *app) heard(s *session, err error) bool {
	if a.session.GetUntracked() != s {
		return true
	}
	switch cloudapi.CodeOf(err) {
	case cloudapi.CodeUnauthenticated:
		if s.deleting {
			a.deleted(s)
			return true
		}
		// What was saved stays for the next sign-in to the same account.
		a.forget()
		if a.showing != nil {
			a.target = a.showing()
		}
		a.leave()
		a.ended.Set(true)
		return true
	case cloudapi.CodeClientOutdated:
		a.phase.Set(phaseOutdated)
		return true
	}
	return false
}

// keep stores a value of the app, logging why it could not.
func keep(cx *core.Scope, key, value string) {
	if err := cx.Storage().SetItem(key, value); err != nil {
		log.Print("save ", key, ": ", err)
	}
}

func set[T any](p *core.Persisted[T], v T) {
	if err := p.Set(v); err != nil {
		log.Print(err)
	}
}

// appearances are the choices of the setting. Any other value follows the system.
var appearances = map[string]core.Appearance{"light": core.AppearanceLight, "dark": core.AppearanceDark}
