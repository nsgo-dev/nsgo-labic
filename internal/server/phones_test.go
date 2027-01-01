package server

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/push"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

type fakePusher struct {
	sent  []push.Message
	to    []push.Device
	tries int
	err   error
}

func (f *fakePusher) Platforms() []string { return []string{push.IOS} }

func (f *fakePusher) Send(_ context.Context, d push.Device, m push.Message) error {
	f.tries++
	if f.err == nil {
		f.sent, f.to = append(f.sent, m), append(f.to, d)
	}
	return f.err
}

// phoneHarness sends to phones, and alice has one.
func phoneHarness(t *testing.T, language string) (*buildHarness, *fakePusher) {
	t.Helper()
	h, pusher := newBuildHarness(t, "", "starter"), &fakePusher{}
	h.useClock()
	h.app.UsePush(pusher)
	alice := h.alice(t)
	token, err := h.store.CreateAPIToken(t.Context(), "phone", store.APIToken{UserID: alice.ID, Name: "Phone", Client: "app", Scopes: []string{"read"}, CreatedAt: h.clock, LastUsedAt: h.clock, ExpiresAt: h.clock.Add(100 * 24 * time.Hour)})
	h.must(t, err)
	h.must(t, h.app.saveDevice(t.Context(), apiCaller{user: alice, token: token}, "phone", cloudapi.Device{
		Platform: "ios", Environment: "production", PushToken: "00ab", Language: language, Events: []string{cloudapi.EventBuildEnded, cloudapi.EventApprovalNeeded},
	}))
	return h, pusher
}

func TestPhoneHearsAboutBuilds(t *testing.T) {
	h, pusher := phoneHarness(t, "zh-Hans")
	ctx := context.Background()
	good, bad := h.start(t), h.start(t)
	h.app.endBuild(ctx, good.ID, store.BuildSucceeded, "")
	h.app.endBuild(ctx, bad.ID, store.BuildFailed, "secret detail")
	h.app.workOutbox(ctx)
	h.app.workOutbox(ctx)
	body := "acme/one · " + targetName(good.Target) + " · " + good.Ref
	want := []push.Message{
		{ID: "build:" + apiID(good.ID), Title: "构建 " + apiID(good.ID) + " 成功", Body: body},
		{ID: "build:" + apiID(bad.ID), Title: "构建 " + apiID(bad.ID) + " 失败", Body: body},
	}
	if !reflect.DeepEqual(pusher.sent, want) {
		t.Errorf("sent %+v, want %+v", pusher.sent, want)
	}
	if want := (push.Device{Platform: "ios", Environment: "production", Token: "00ab"}); len(pusher.to) == 0 || pusher.to[0] != want {
		t.Errorf("sent to %+v", pusher.to)
	}
}

func TestPhoneMessageSaysWhatHappened(t *testing.T) {
	for _, c := range []struct {
		language, event string
		status          store.BuildStatus
		want            string
	}{
		{"en", cloudapi.EventBuildEnded, store.BuildSucceeded, "Build 7 succeeded"},
		{"", cloudapi.EventBuildEnded, store.BuildFailed, "Build 7 failed"},
		{"fr", cloudapi.EventBuildEnded, store.BuildError, "Build 7 could not run"},
		{"ja", cloudapi.EventBuildEnded, store.BuildError, "ビルド 7 を実行できませんでした"},
		{"ja", cloudapi.EventBuildEnded, store.BuildSucceeded, "ビルド 7 が成功しました"},
		{"zh-Hans", cloudapi.EventBuildEnded, store.BuildError, "构建 7 无法运行"},
		{"zh-Hans", cloudapi.EventApprovalNeeded, store.BuildAwaitingApproval, "构建 7 等待批准"},
	} {
		got := phoneMessage(store.DeviceMessage{Event: c.event, Device: store.APIDevice{Language: c.language}, Build: store.Build{ID: 7, Status: c.status, Repository: "acme/one", Target: "web", Ref: "main\u202e"}})
		if got.Title != c.want || got.Body != "acme/one · "+targetName("web")+" · main" {
			t.Errorf("%s %s: %+v, want %s", c.language, c.status, got, c.want)
		}
	}
}

func TestPhoneMessageIsTriedAgain(t *testing.T) {
	h, pusher := phoneHarness(t, "en")
	ctx := context.Background()
	fail := func() { h.app.endBuild(ctx, h.start(t).ID, store.BuildFailed, "") }
	pusher.err = errors.New("no connection")
	fail()
	h.app.workOutbox(ctx)
	h.app.workOutbox(ctx)
	if pusher.tries != 1 {
		t.Fatalf("%d tries within one moment", pusher.tries)
	}
	pusher.err = nil
	h.clock = h.clock.Add(5 * time.Minute)
	h.app.workOutbox(ctx)
	if len(pusher.sent) != 1 {
		t.Fatalf("sent %+v", pusher.sent)
	}

	pusher.err, pusher.tries = fmt.Errorf("%w: too large", push.ErrRefused), 0
	fail()
	for range 3 {
		h.app.workOutbox(ctx)
		h.clock = h.clock.Add(time.Hour)
	}
	if pusher.tries != 1 {
		t.Errorf("%d tries of a message that is refused", pusher.tries)
	}

	pusher.err = fmt.Errorf("%w: unregistered", push.ErrGone)
	fail()
	h.app.workOutbox(ctx)
	if devices, err := h.store.APIDevicesByUser(ctx, h.alice(t).ID); err != nil || len(devices) != 0 {
		t.Errorf("the phone is still known: %+v, %v", devices, err)
	}
}

func TestAccountNamesThePlatformsOfMessages(t *testing.T) {
	h, _ := phoneHarness(t, "en")
	me, err := h.app.currentAccount(t.Context(), h.alice(t))
	if err != nil || !reflect.DeepEqual(me.PushPlatforms, []string{"ios"}) {
		t.Errorf("platforms %v, %v", me.PushPlatforms, err)
	}
	h.app.pusher = nil
	if me, err := h.app.currentAccount(t.Context(), h.alice(t)); err != nil || me.PushPlatforms == nil || len(me.PushPlatforms) != 0 {
		t.Errorf("platforms without keys %#v, %v", me.PushPlatforms, err)
	}
	h.app.workOutbox(t.Context())
}
