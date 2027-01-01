package main

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"testing"

	"github.com/SherClockHolmes/webpush-go"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/mobile"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/cloudapi/sandbox"
)

const (
	appleEndpoint = "https://api.sandbox.push.apple.com/3/device/0a1b"
	webEndpoint   = "https://fcm.googleapis.com/fcm/send/abc"
)

// listen starts the app on a phone whose push service is called service, and a server that can reach it.
func listen(t *testing.T, s setup, services ...string) *harness {
	t.Helper()
	if s.cloud == nil {
		s.cloud = team()
	}
	s.cloud.PushPlatforms = []string{"ios", "android"}
	var found []mobile.PushDistributor
	for _, id := range services {
		found = append(found, mobile.PushDistributor{ID: id, Name: id})
	}
	s.options = append(s.options, nsgotest.Push(found...))
	var h *harness
	mobile.OnPush(func(r *mobile.PushRun) error { return hearPush(h.net)(r) })
	t.Cleanup(func() { mobile.OnPush(nil) })
	h = start(t, s)
	h.wait(`text:/ #4$/`)
	return h
}

func (h *harness) settings() {
	h.t.Helper()
	h.tab(settingsTab)
	h.wait("id:notify-ended")
}

func (h *harness) registered() {
	h.t.Helper()
	h.until("the app registers", func() bool { return len(h.PushRegistrations()) == 1 })
}

func (h *harness) deliver(events ...mobile.PushEvent) error {
	h.t.Helper()
	return h.DeliverPush(h.t.Context(), events...)
}

func (h *harness) device() (cloudapi.Device, bool) {
	for _, d := range h.cloud.Devices() {
		return d, true
	}
	return cloudapi.Device{}, false
}

// isOn reads a switch, which the system draws on phones.
func isOn(h *harness, selector string) bool {
	v := h.wait(selector)
	return v.Props.Checked || v.NativeProps["checked"] == true
}

func TestNotificationsOnIPhone(t *testing.T) {
	h := listen(t, setup{}, "com.apple.push")
	h.settings()
	if h.Exists("id:notify-approval") {
		t.Error("a developer is offered news of approvals, which only owners and admins give")
	}
	h.Press("id:notify-ended")
	h.registered()
	if err := h.deliver(mobile.PushEvent{Kind: mobile.PushRegistered, Instance: pushInstance, Endpoint: appleEndpoint}); err != nil {
		t.Fatal(err)
	}
	d, _ := h.device()
	if d.Platform != "ios" || d.Environment != "sandbox" || d.PushToken != "0a1b" || d.Language != "en" || !slices.Equal(d.Events, []string{cloudapi.EventBuildEnded}) {
		t.Errorf("the server knows %+v", d)
	}
	if !isOn(h, "id:notify-ended") {
		t.Error("the switch is off")
	}
	h.Press("id:notify-ended")
	h.until("the server forgets the phone", func() bool { _, ok := h.device(); return !ok })
	h.until("the registration ends", func() bool { return len(h.PushRegistrations()) == 0 })
	if isOn(h, "id:notify-ended") {
		t.Error("the switch is on")
	}
}

func TestNotificationsOfApprovals(t *testing.T) {
	cloud := sandbox.New("ada")
	cloud.Now = team().Now
	addTeam(cloud, cloudapi.RoleAdmin)
	h := listen(t, setup{cloud: cloud}, "com.apple.push")
	h.settings()
	h.Press("id:notify-ended")
	h.Press("id:notify-approval")
	h.registered()
	if err := h.deliver(mobile.PushEvent{Kind: mobile.PushRegistered, Instance: pushInstance, Endpoint: appleEndpoint}); err != nil {
		t.Fatal(err)
	}
	if d, _ := h.device(); !slices.Equal(d.Events, []string{cloudapi.EventBuildEnded, cloudapi.EventApprovalNeeded}) {
		t.Errorf("the server tells of %q", d.Events)
	}
}

// TestNotificationsOnAndroid has the phone open what the server encrypted for it.
func TestNotificationsOnAndroid(t *testing.T) {
	h := listen(t, setup{os: core.OSAndroid}, "io.heckel.ntfy", mobile.PushDistributorGMS)
	h.settings()
	h.Press("id:notify-ended")
	h.registered()
	if got := h.PushRegistrations()[pushInstance].Distributor; got != mobile.PushDistributorGMS {
		t.Errorf("registered with %q", got)
	}
	if err := h.deliver(mobile.PushEvent{Kind: mobile.PushRegistered, Instance: pushInstance, Endpoint: webEndpoint}); err != nil {
		t.Fatal(err)
	}
	d, _ := h.device()
	if d.Platform != "android" || d.Environment != "" {
		t.Errorf("the server knows %+v", d)
	}
	sealed := seal(t, d.PushToken, `{"id":"build:b3","title":"Build 3 failed","body":"acme/notes"}`)
	if err := h.deliver(
		mobile.PushEvent{Kind: mobile.PushMessage, Instance: pushInstance, Message: []byte("not for this phone")},
		mobile.PushEvent{Kind: mobile.PushMessage, Instance: pushInstance, Message: sealed},
	); err != nil {
		t.Fatal(err)
	}
	if len(h.Notifications) != 1 || h.Notifications[0].Title != "Build 3 failed" || h.Notifications[0].Body != "acme/notes" {
		t.Fatalf("the phone shows %+v", h.Notifications)
	}
	h.PressNotification("build:b3")
	h.wait("id:build-page >> text:/conflictOf/")
}

// TestNotificationOpensItsBuildAtStart presses a notification that starts the app, of a build in the workspace that did not show last.
func TestNotificationOpensItsBuildAtStart(t *testing.T) {
	cloud := sandbox.New("ada")
	cloud.Now = team().Now
	cloud.AddWorkspace(cloudapi.Workspace{WorkspaceRef: cloudapi.WorkspaceRef{ID: "w0", Name: "ada", Role: cloudapi.RoleOwner}}, nil, nil)
	addTeam(cloud, cloudapi.RoleDeveloper)
	h := start(t, setup{cloud: cloud, storage: map[string]string{cachePrefix + "of": "1@" + defaultServer}})
	h.Notifications = []core.Notification{{ID: "build:b3", Title: "Build 3 failed"}, {ID: "build:b2", Title: "Build 2 succeeded"}}
	h.PressNotification("build:b3")
	h.wait("id:build-page >> text:/conflictOf/")
	h.until("its workspace shows", func() bool { id, _ := h.Storage().GetItem(cachePrefix + "workspace"); return id == "w1" })
	h.wait("id:build-page >> text:/conflictOf/")
	h.tab(settingsTab)
	h.PressNotification("build:b2")
	h.wait("id:build-page >> text:/Notes-1.0/")
}

func TestNotificationsTurnedOffInTheSystem(t *testing.T) {
	h := listen(t, setup{options: []nsgotest.Option{func(a *nsgotest.App) { a.NotificationPermission = core.NotificationsDenied }}}, "com.apple.push")
	h.settings()
	h.Press("id:notify-ended")
	h.until("the app says where to allow them", func() bool { return len(h.Alerts()) > 0 })
	h.Answer(1)
	if !slices.Contains(h.PermissionSettings, core.PermissionNotifications) {
		t.Error("the system's settings did not open")
	}
	if isOn(h, "id:notify-ended") || len(h.PushRegistrations()) > 0 {
		t.Error("notifications are on without the permission")
	}
}

func TestNotificationsWithoutAPushService(t *testing.T) {
	h := listen(t, setup{os: core.OSAndroid})
	h.settings()
	h.Press("id:notify-ended")
	h.until("the app says what is missing", func() bool { return len(h.Alerts()) > 0 })
	h.Answer(0)
	if isOn(h, "id:notify-ended") {
		t.Error("the switch is on")
	}
}

// TestNotificationsTryAgain loses the connection as the phone tells its address, and finds the app open again with one.
func TestNotificationsTryAgain(t *testing.T) {
	h := listen(t, setup{}, "com.apple.push")
	h.settings()
	h.Press("id:notify-ended")
	h.registered()
	h.online(false)
	registered := mobile.PushEvent{Kind: mobile.PushRegistered, Instance: pushInstance, Endpoint: appleEndpoint}
	if err := h.deliver(registered); err == nil {
		t.Error("the system is not asked to try again")
	}
	h.wait("text:/do not arrive yet/")
	h.online(true)
	if err := h.deliver(registered); err != nil {
		t.Fatal(err)
	}
	h.gone("text:/do not arrive yet/")
	if _, ok := h.device(); !ok {
		t.Error("the server does not know the phone")
	}
	if err := h.deliver(mobile.PushEvent{Kind: mobile.PushFailed, Instance: pushInstance, Failure: mobile.PushFailureInternal}); err != nil {
		t.Fatal(err)
	}
	h.wait("text:/do not arrive yet/")
}

func TestNotificationsEndWithTheSession(t *testing.T) {
	h := listen(t, setup{os: core.OSAndroid}, mobile.PushDistributorGMS)
	h.settings()
	h.Press("id:notify-ended")
	h.registered()
	registered := mobile.PushEvent{Kind: mobile.PushRegistered, Instance: pushInstance, Endpoint: webEndpoint}
	if err := h.deliver(registered); err != nil {
		t.Fatal(err)
	}
	d, _ := h.device()
	h.Press("id:sign-out")
	h.Answer(1)
	h.wait("id:welcome")
	h.until("the registration ends", func() bool { return len(h.PushRegistrations()) == 0 })
	h.until("the keys are gone", func() bool {
		for item := range h.Secrets.Items() {
			if item.Account == messageKeys {
				return false
			}
		}
		return true
	})
	puts := h.net.count(http.MethodPut, "")
	if err := h.deliver(registered, mobile.PushEvent{Kind: mobile.PushMessage, Instance: pushInstance, Message: seal(t, d.PushToken, `{"id":"build:b3","title":"Build 3 failed"}`)}); err != nil {
		t.Fatal(err)
	}
	if len(h.Notifications) > 0 || h.net.count(http.MethodPut, "") != puts {
		t.Error("the phone still listens for the account that left")
	}
}

// TestNotificationsRegisterAtStart tells the server the language that the app has now.
func TestNotificationsRegisterAtStart(t *testing.T) {
	text, err := json.Marshal(wanted{ID: "phone", Events: []string{cloudapi.EventBuildEnded}, Language: "en"})
	if err != nil {
		t.Fatal(err)
	}
	h := listen(t, setup{locale: "ja", storage: map[string]string{wantedKey: string(text), cachePrefix + "of": "1@" + defaultServer}}, "com.apple.push")
	h.registered()
	if err := h.deliver(mobile.PushEvent{Kind: mobile.PushRegistered, Instance: pushInstance, Endpoint: "https://api.push.apple.com/3/device/0a1b"}); err != nil {
		t.Fatal(err)
	}
	if d := h.cloud.Devices()["phone"]; d.Language != "ja" || d.Environment != "production" {
		t.Errorf("the server knows %+v", d)
	}
}

func TestNotificationsOnlyWhereTheServerSendsThem(t *testing.T) {
	h := listen(t, setup{}, "com.apple.push")
	h.settings()
	h.cloud.PushPlatforms = []string{"android"}
	h.SetEnvironment(func() core.Environment { e := h.setup.environment(); e.Network = &core.Network{}; return e }())
	h.SetEnvironment(h.setup.environment())
	h.gone("id:notify-ended")
}

// capture is a push service that keeps the last message.
type capture struct{ body []byte }

func (c *capture) Do(r *http.Request) (*http.Response, error) {
	var err error
	c.body, err = io.ReadAll(r.Body)
	return response(r, http.StatusCreated, ""), err
}

// seal encrypts a message as the server does.
func seal(t *testing.T, subscription, text string) []byte {
	t.Helper()
	var to webpush.Subscription
	if err := json.Unmarshal([]byte(subscription), &to); err != nil {
		t.Fatal(err)
	}
	private, public, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	var sent capture
	if _, err := webpush.SendNotificationWithContext(t.Context(), []byte(text), &to, &webpush.Options{HTTPClient: &sent, Subscriber: "ops@example.com", VAPIDPublicKey: public, VAPIDPrivateKey: private}); err != nil {
		t.Fatal(err)
	}
	return sent.body
}
