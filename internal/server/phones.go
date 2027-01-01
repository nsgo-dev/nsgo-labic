package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/i18n"
	"github.com/nsgo-dev/nsgo-labic/internal/push"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

type pusher interface {
	// Platforms are those whose devices can get messages.
	Platforms() []string
	Send(ctx context.Context, d push.Device, m push.Message) error
}

// UsePush turns messages to phones on.
func (s *Server) UsePush(p pusher) { s.pusher = p }

func (s *Server) pushPlatforms() []string {
	if s.pusher == nil {
		return []string{}
	}
	return s.pusher.Platforms()
}

// phoneMessage is what a phone shows, in its language. The screen may be locked, so it leaves out the reason of a failure, which the build's own program can write.
func phoneMessage(m store.DeviceMessage) push.Message {
	b := m.Build
	title := "Build %d failed"
	switch {
	case m.Event == cloudapi.EventApprovalNeeded:
		title = "Build %d waits for an approval"
	case b.Status == store.BuildSucceeded:
		title = "Build %d succeeded"
	case b.Status == store.BuildError:
		title = "Build %d could not run"
	}
	title = fmt.Sprintf(title, b.ID)
	if lang, ok := i18n.Parse(m.Device.Language); ok {
		title = lang.Plain(title)
	}
	return push.Message{ID: cloudapi.BuildNotice(apiID(b.ID)), Title: title, Body: oneLine(b.Repository) + " · " + targetName(b.Target) + " · " + oneLine(b.Ref)}
}

// tellPhones records what phones want to hear and have not heard, and sends what is due. A failure that can pass does not hold up the other messages, because each goes to a push service that its phone chose.
func (s *Server) tellPhones(ctx context.Context) error {
	if s.pusher == nil {
		return nil
	}
	now := s.now()
	if err := s.store.QueueDeviceMessages(ctx, s.pusher.Platforms(), now.Add(-sendWindow), now); err != nil {
		return err
	}
	// When the server stops, a message that is on its way still arrives and is noted, so it is not sent again after the restart.
	stopping := ctx
	ctx = context.WithoutCancel(ctx)
	for stopping.Err() == nil {
		now := s.now()
		m, err := s.store.ClaimDeviceMessage(ctx, now, now.Add(phoneLease))
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := s.tellPhone(ctx, m); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) tellPhone(ctx context.Context, m store.DeviceMessage) error {
	sending, cancel := context.WithTimeout(ctx, phoneTime)
	failed := s.pusher.Send(sending, push.Device{Platform: m.Device.Platform, Environment: m.Device.Environment, Token: m.Device.PushToken}, phoneMessage(m))
	cancel()
	now := s.now()
	switch {
	case failed == nil:
		return s.store.EndDeviceMessage(ctx, m.ID, true, now)
	case errors.Is(failed, push.ErrGone):
		slog.InfoContext(ctx, "phone takes no more messages", "user", m.Device.UserID, "platform", m.Device.Platform, "error", failed)
		return s.store.DropPushToken(ctx, m.Device.Platform, m.Device.PushToken)
	}
	giveUp := errors.Is(failed, push.ErrRefused) || now.Sub(m.CreatedAt) > sendWindow
	slog.WarnContext(ctx, "message to phone failed", "message", m.ID, "platform", m.Device.Platform, "attempt", m.Attempts, "given_up", giveUp, "error", failed)
	if giveUp {
		return s.store.EndDeviceMessage(ctx, m.ID, false, now)
	}
	return s.store.RetryDeviceMessage(ctx, m.ID, retryDelay{failures: m.Attempts - 1}.after(now).until)
}
