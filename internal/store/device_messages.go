package store

import (
	"context"
	"time"
)

// DeviceMessage is one message to one phone.
type DeviceMessage struct {
	ID int64
	// Event is one of the events of cloudapi.Device.
	Event     string
	Device    APIDevice
	Build     Build
	CreatedAt time.Time
	Attempts  int
}

// DeviceMessageStore keeps what phones are told. A phone hears about a person's own builds, and an admin's also about builds that wait for an approval, while the person is a member of the workspace.
type DeviceMessageStore interface {
	// QueueDeviceMessages records a message for each event since then that a phone of these platforms asked for before it happened and has none about.
	QueueDeviceMessages(ctx context.Context, platforms []string, since, now time.Time) error
	// ClaimDeviceMessage returns ErrNotFound when no message is due. Another claim gets the message after until.
	ClaimDeviceMessage(ctx context.Context, now, until time.Time) (DeviceMessage, error)
	RetryDeviceMessage(ctx context.Context, id int64, at time.Time) error
	// EndDeviceMessage records that a message was sent, or that it is given up.
	EndDeviceMessage(ctx context.Context, id int64, sent bool, now time.Time) error
	// DropPushToken removes the device that has the token, whose push service takes no more messages for it.
	DropPushToken(ctx context.Context, platform, token string) error
}
