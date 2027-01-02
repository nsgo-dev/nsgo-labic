package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/mobile"
	"github.com/nsgo-dev/nsgo/ui"

	"github.com/nsgo-dev/nsgo-labic/app/locales"
	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/cloudapi/webpush"
)

const (
	// pushInstance names the app's one registration with a push service.
	pushInstance = "builds"
	// wantedKey keeps what the server should tell this phone, and untoldKey is set while the server may not know it. Signing out erases both.
	wantedKey = cachePrefix + "messages"
	untoldKey = cachePrefix + "messages-untold"
	// messageKeys is where the secure store keeps what opens the messages that Android hands over encrypted.
	messageKeys = "message-keys"
)

// wanted is what the server should tell this phone. The id is the phone's own, so that it takes the place of what it asked for before.
type wanted struct {
	ID       string   `json:"id"`
	Events   []string `json:"events"`
	Language string   `json:"language"`
}

func wantedIn(storage core.Storage) wanted {
	var w wanted
	if text, ok := storage.GetItem(wantedKey); ok {
		if err := json.Unmarshal([]byte(text), &w); err != nil {
			log.Print("read what to be told: ", err)
		}
	}
	return w
}

func (w wanted) is(other wanted) bool {
	return w.ID == other.ID && w.Language == other.Language && slices.Equal(w.Events, other.Events)
}

// hearPush answers the push service. It also runs without the app's views, as Android starts the app for a message that finds it closed.
func hearPush(transport http.RoundTripper) func(*mobile.PushRun) error {
	return func(r *mobile.PushRun) error {
		var failed error
		for _, e := range r.Events {
			storage := r.Storage()
			switch e.Kind {
			case mobile.PushRegistered:
				err := tellServer(r, transport, e.Endpoint)
				if err == nil {
					storage.RemoveItem(untoldKey)
					continue
				}
				log.Print("tell the server where messages go: ", err)
				markUntold(storage)
				if code := cloudapi.CodeOf(err); code != cloudapi.CodeUnauthenticated && code != cloudapi.CodeInvalidField {
					failed = errors.Join(failed, err)
				}
			case mobile.PushMessage:
				failed = errors.Join(failed, showMessage(r, e.Message))
			case mobile.PushFailed, mobile.PushUnregistered:
				log.Print("the push service ended the registration: ", e.Kind, " ", e.Failure)
				markUntold(storage)
			}
		}
		return failed
	}
}

func markUntold(storage core.Storage) {
	if len(wantedIn(storage).Events) == 0 {
		return
	}
	if err := storage.SetItem(untoldKey, "1"); err != nil {
		log.Print("save ", untoldKey, ": ", err)
	}
}

// tellServer says where messages to this phone go and which ones it wants. The person may change their mind meanwhile, so it ends only once the server knows the last of it.
func tellServer(r *mobile.PushRun, transport http.RoundTripper, endpoint string) error {
	secrets := guarded(r.Secrets())
	acc, err := savedAccount(secrets)
	if err != nil || acc.Token == "" {
		return err
	}
	device, err := deviceAt(secrets, endpoint)
	if err != nil {
		return err
	}
	client := cloudapi.New(acc.Server, cloudapi.Options{Token: acc.Token, Name: clientNameOn(device.Platform), Transport: transport})
	for {
		w := wantedIn(r.Storage())
		switch {
		case w.ID == "":
			return nil
		case len(w.Events) == 0:
			if err = client.DeleteDevice(r.Context(), w.ID); cloudapi.CodeOf(err) == cloudapi.CodeNotFound {
				err = nil
			}
		default:
			device.Language, device.Events = w.Language, w.Events
			err = client.PutDevice(r.Context(), w.ID, device)
		}
		if err != nil || w.is(wantedIn(r.Storage())) {
			return err
		}
	}
}

// deviceAt is the phone as the server knows it. The endpoint is that of Apple's push service, or else of one that speaks Web Push.
func deviceAt(secrets core.Secrets, endpoint string) (cloudapi.Device, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return cloudapi.Device{}, errors.New("the push service gave no address")
	}
	environments := map[string]string{"api.push.apple.com": "production", "api.sandbox.push.apple.com": "sandbox"}
	if environment, ok := environments[u.Host]; ok {
		return cloudapi.Device{Platform: "ios", Environment: environment, PushToken: strings.TrimPrefix(u.Path, "/3/device/")}, nil
	}
	keys, ok, err := savedKeys(secrets)
	if err != nil {
		return cloudapi.Device{}, err
	}
	if !ok {
		if keys, err = webpush.NewKeys(); err != nil {
			return cloudapi.Device{}, err
		}
		text, err := json.Marshal(keys)
		if err != nil {
			return cloudapi.Device{}, err
		}
		if err := secrets.Set(messageKeys, string(text)); err != nil {
			return cloudapi.Device{}, fmt.Errorf("save the keys of messages: %w", err)
		}
	}
	subscription, err := keys.Subscription(endpoint)
	return cloudapi.Device{Platform: "android", PushToken: subscription}, err
}

func savedKeys(secrets core.Secrets) (keys webpush.Keys, ok bool, err error) {
	text, ok, err := secrets.Get(messageKeys)
	if err != nil || !ok {
		return keys, false, err
	}
	err = json.Unmarshal([]byte(text), &keys)
	return keys, err == nil, err
}

// showMessage shows what the server sent. One that does not open is for an earlier sign-in or from someone else, and would not open later either.
func showMessage(r *mobile.PushRun, sealed []byte) error {
	keys, ok, err := savedKeys(guarded(r.Secrets()))
	if err != nil || !ok {
		return err
	}
	text, err := keys.Open(sealed)
	var message struct{ ID, Title, Body string }
	if err == nil {
		err = json.Unmarshal(text, &message)
	}
	if err == nil && (message.ID == "" || message.Title == "") {
		err = errors.New("it has no id or title")
	}
	if err != nil {
		log.Print("open a message: ", err)
		return nil
	}
	_, err = r.Notify(core.Notification{ID: message.ID, Title: message.Title, Body: message.Body})
	return err
}

// errNoPushService says that nothing on the phone receives messages for apps.
var errNoPushService = errors.New("no push service on this phone")

// registerPush asks the phone's push service where messages go, which hearPush hears.
func registerPush() error {
	services, err := mobile.PushDistributors()
	if err != nil {
		return err
	}
	if len(services) == 0 {
		return errNoPushService
	}
	service := services[0]
	if i := slices.IndexFunc(services, func(d mobile.PushDistributor) bool { return d.ID == mobile.PushDistributorGMS }); i >= 0 {
		service = services[i]
	}
	return mobile.RegisterPush(service.ID, pushInstance, "NSGo Cloud")
}

// register asks for the address of messages, and then hears why it could not if it could not.
func (a *app) register(then func(error)) {
	run(a.owner, func(context.Context) (struct{}, error) { return struct{}{}, registerPush() }, func(_ struct{}, err error) {
		if err != nil {
			log.Print("register for messages: ", err)
			markUntold(a.cx.Storage())
		}
		if then != nil {
			then(err)
		}
	})
}

// keepTold registers again for a session that starts, as a push service can have forgotten the app and the language may be another.
func (a *app) keepTold() {
	w := core.Untracked(a.cx, func() wanted { return wantedIn(a.cx.Storage()) })
	if len(w.Events) == 0 || !mobile.PushSupported() {
		return
	}
	a.want(w.ID, w.Events)
	a.register(nil)
}

func (a *app) want(id string, events []string) {
	text, err := json.Marshal(wanted{ID: id, Events: events, Language: core.Untracked(a.cx, a.cx.Env().Locale)})
	if err != nil {
		log.Print("save what to be told: ", err)
		return
	}
	keep(a.cx, wantedKey, string(text))
}

// tell changes what the server tells this phone.
func (a *app) tell(s *session, events []string, then func(error)) {
	if s.demo {
		asks := slices.Contains(events, cloudapi.EventApprovalNeeded) && !slices.Contains(s.told.GetUntracked(), cloudapi.EventApprovalNeeded)
		s.told.Set(events)
		if asks {
			go s.ask()
		}
		return
	}
	id := core.Untracked(a.cx, func() string { return wantedIn(a.cx.Storage()).ID })
	if id == "" {
		id = rand.Text()
	}
	a.want(id, events)
	a.cx.Storage().RemoveItem(untoldKey)
	if len(events) > 0 {
		a.register(then)
		return
	}
	run(a.owner, func(ctx context.Context) (struct{}, error) {
		err := s.client.DeleteDevice(ctx, id)
		if cloudapi.CodeOf(err) == cloudapi.CodeNotFound {
			err = nil
		}
		// Without a registration the push service refuses what a server that missed this still sends.
		return struct{}{}, errors.Join(err, mobile.UnregisterPush(pushInstance))
	}, func(_ struct{}, err error) {
		if err != nil {
			log.Print("end messages: ", err)
		}
	})
}

// silence ends the messages of an account that leaves this phone.
func (a *app) silence() {
	a.cx.CloseNotifications()
	if len(core.Untracked(a.cx, func() wanted { return wantedIn(a.cx.Storage()) }).Events) == 0 {
		return
	}
	secrets := a.secrets()
	go func() {
		if err := errors.Join(mobile.UnregisterPush(pushInstance), secrets.Delete(messageKeys)); err != nil {
			log.Print("end messages: ", err)
		}
	}()
}

// pressed opens the build of a notification, once its account shows.
func (a *app) pressed(notice string) {
	build, ok := cloudapi.BuildOfNotice(notice)
	if !ok {
		return
	}
	a.showBuild(build)
}

// messages are the settings of what this phone is told while the app is closed. They show where the server can reach the phone.
func (s *shell) messages(cx *core.Scope) core.Node {
	if !mobile.PushSupported() {
		return nil
	}
	m := locales.For(cx)
	platform := "android"
	if core.Untracked(cx, cx.Env().OS) == core.OSIOS {
		platform = "ios"
	}
	events := func() []string {
		if s.s.demo {
			return s.s.told.Get()
		}
		return wantedIn(cx.Storage()).Events
	}
	// asking is the event whose switch waits for the person to answer the system. It looks on until then, so that it goes back when they refuse.
	asking := core.NewSignal(cx, "")
	// barred says that the system keeps the app from showing notifications.
	barred := core.NewSignal(cx, false)
	look := func() {
		cx.NotificationPermission(func(p core.NotificationPermission) { barred.Set(p != core.NotificationsGranted) })
	}
	look()
	s.whenOnline(cx, look)
	refused := func(err error) {
		if errors.Is(err, errNoPushService) {
			s.a.tell(s.s, nil, nil)
			s.a.cx.ShowAlert(core.AlertConfig{Title: m.NoPushService(), Message: m.NoPushServiceBody()}, nil)
		}
	}
	change := func(event string, on bool) {
		others := slices.DeleteFunc(slices.Clone(events()), func(e string) bool { return e == event })
		if !on {
			s.a.tell(s.s, others, refused)
			return
		}
		asking.Set(event)
		cx.RequestNotificationPermission(func(p core.NotificationPermission) {
			defer asking.Set("")
			barred.Set(p != core.NotificationsGranted)
			if p == core.NotificationsGranted {
				s.a.tell(s.s, append(others, event), refused)
				return
			}
			s.a.cx.ShowAlert(core.AlertConfig{Title: m.NotificationsOff(), Message: m.NotificationsOffBody(), Actions: []core.AlertAction{
				{Label: m.Cancel(), Role: core.AlertCancel}, {Label: m.Settings()},
			}}, func(choice int) {
				if choice == 1 {
					s.a.cx.OpenPermissionSettings(core.PermissionNotifications, nil)
				}
			})
		})
	}
	row := func(event, title, testID string, icon ui.FormRow) core.Node {
		icon.Title, icon.IconVariant = title, ui.FormRowIconPlain
		icon.Control = ui.Switch{Label: title, TestID: testID, Checked: func() bool { return asking.Get() == event || !barred.Get() && slices.Contains(events(), event) }, OnChange: func(on bool) { change(event, on) }}
		return icon
	}
	return core.Show{When: func() bool { return slices.Contains(s.me.get().value.PushPlatforms, platform) }, Then: func(cx *core.Scope) core.Node {
		rows := []core.Node{row(cloudapi.EventBuildEnded, m.NotifyEnded(), "notify-ended", ui.FormRow{Icon: lucide.Bell, Symbol: "bell.fill"})}
		if slices.ContainsFunc(core.Untracked(cx, s.me.get).value.Workspaces, func(w cloudapi.WorkspaceRef) bool {
			return w.Role == cloudapi.RoleOwner || w.Role == cloudapi.RoleAdmin
		}) {
			rows = append(rows, row(cloudapi.EventApprovalNeeded, m.NotifyApproval(), "notify-approval", ui.FormRow{Icon: lucide.ShieldCheck, Symbol: "checkmark.shield.fill"}))
		}
		section := group(cx, rows...)
		section.Title, section.TestID = m.Notifications(), "notifications"
		section.FooterFunc = func() string {
			if _, untold := cx.Storage().GetItem(untoldKey); untold && !barred.Get() {
				return m.NotifyUntold()
			}
			return ""
		}
		return section
	}}
}
