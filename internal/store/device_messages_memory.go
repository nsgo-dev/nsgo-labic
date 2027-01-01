package store

import (
	"context"
	"slices"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

type memoryDeviceMessage struct {
	id        int64
	userID    int64
	deviceID  string
	event     string
	buildID   int64
	createdAt time.Time
	attempts  int
	next      *time.Time
}

func (m *Memory) deviceLocked(userID int64, id string) *APIDevice {
	for i := range m.apiTokens.devices {
		if d := &m.apiTokens.devices[i]; d.UserID == userID && d.ID == id {
			return d
		}
	}
	return nil
}

// dropDeviceMessagesLocked removes the messages of devices that are gone.
func (m *Memory) dropDeviceMessagesLocked() {
	m.deviceMessages = slices.DeleteFunc(m.deviceMessages, func(x *memoryDeviceMessage) bool { return m.deviceLocked(x.userID, x.deviceID) == nil })
}

func (m *Memory) QueueDeviceMessages(_ context.Context, platforms []string, since, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, b := range m.builds.builds {
		event, at := cloudapi.EventBuildEnded, b.FinishedAt
		switch b.Status {
		case BuildSucceeded, BuildFailed, BuildError:
		case BuildAwaitingApproval:
			waits := b.WaitsSince()
			event, at = cloudapi.EventApprovalNeeded, &waits
		default:
			continue
		}
		if at == nil || !at.After(since) {
			continue
		}
		for _, d := range m.apiTokens.devices {
			member := m.workspaces.member(b.WorkspaceID, d.UserID)
			if member == nil || at.Before(d.RegisteredAt) || !slices.Contains(platforms, d.Platform) || !slices.Contains(d.Events, event) ||
				event == cloudapi.EventBuildEnded && d.UserID != b.UserID || event == cloudapi.EventApprovalNeeded && !member.Role.AtLeast(RoleAdmin) ||
				slices.ContainsFunc(m.deviceMessages, func(x *memoryDeviceMessage) bool {
					return x.userID == d.UserID && x.deviceID == d.ID && x.event == event && x.buildID == b.ID
				}) {
				continue
			}
			m.deviceMessages = append(m.deviceMessages, &memoryDeviceMessage{id: m.id(), userID: d.UserID, deviceID: d.ID, event: event, buildID: b.ID, createdAt: now, next: &now})
		}
	}
	return nil
}

func (m *Memory) ClaimDeviceMessage(_ context.Context, now, until time.Time) (DeviceMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, x := range m.deviceMessages {
		if x.next == nil || x.next.After(now) {
			continue
		}
		i := slices.IndexFunc(m.builds.builds, func(b *buildRow) bool { return b.ID == x.buildID })
		if i < 0 {
			continue
		}
		b := m.builds.builds[i].Build
		member := m.workspaces.member(b.WorkspaceID, x.userID)
		if member == nil || x.event == cloudapi.EventApprovalNeeded && (b.Status != BuildAwaitingApproval || !member.Role.AtLeast(RoleAdmin)) {
			continue
		}
		x.next = &until
		x.attempts++
		return DeviceMessage{ID: x.id, Event: x.event, Device: *m.deviceLocked(x.userID, x.deviceID), Build: b, CreatedAt: x.createdAt, Attempts: x.attempts}, nil
	}
	return DeviceMessage{}, ErrNotFound
}

func (m *Memory) setDeviceMessageNext(id int64, next *time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, x := range m.deviceMessages {
		if x.id == id {
			x.next = next
		}
	}
}

func (m *Memory) RetryDeviceMessage(_ context.Context, id int64, at time.Time) error {
	m.setDeviceMessageNext(id, &at)
	return nil
}

func (m *Memory) EndDeviceMessage(_ context.Context, id int64, _ bool, _ time.Time) error {
	m.setDeviceMessageNext(id, nil)
	return nil
}

func (m *Memory) DropPushToken(_ context.Context, platform, token string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.apiTokens.devices = slices.DeleteFunc(m.apiTokens.devices, func(d APIDevice) bool { return d.Platform == platform && d.PushToken == token })
	m.dropDeviceMessagesLocked()
	return nil
}
