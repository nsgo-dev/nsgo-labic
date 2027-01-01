package store

import (
	"context"
	"slices"
	"time"
)

type memoryEmail struct {
	UserEmail
	language    string
	confirmedAt time.Time
	codeHash    string
	expiresAt   time.Time
	attempts    int
}

type memoryNotification struct {
	Notification
	forAdmins bool
	next      *time.Time
	sentAt    *time.Time
}

type memoryMail struct {
	addresses     map[int64]*memoryEmail
	notifications []*memoryNotification
}

// wantsMailLocked mirrors wantsMail of Postgres.
func (m *Memory) wantsMailLocked(workspaceID, userID int64, forAdmins bool) bool {
	member, email := m.workspaces.member(workspaceID, userID), m.mail.addresses[userID]
	if member == nil || email == nil || email.Address == "" {
		return false
	}
	if forAdmins {
		return member.Role.AtLeast(RoleAdmin) && email.WorkspaceMail
	}
	return email.BuildMail
}

func (m *Memory) UserEmail(_ context.Context, userID int64) (UserEmail, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e := m.mail.addresses[userID]; e != nil {
		return e.UserEmail, nil
	}
	return UserEmail{}, ErrNotFound
}

func (m *Memory) SetPendingEmail(_ context.Context, userID int64, address, codeHash string, expiresAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.userLivesLocked(userID) {
		return ErrNotFound
	}
	if m.mail.addresses == nil {
		m.mail.addresses = map[int64]*memoryEmail{}
	}
	e := m.mail.addresses[userID]
	if e == nil {
		e = &memoryEmail{UserEmail: UserEmail{BuildMail: true, WorkspaceMail: true}}
		m.mail.addresses[userID] = e
	}
	e.Pending, e.codeHash, e.expiresAt, e.attempts = address, codeHash, expiresAt, 0
	return nil
}

func (m *Memory) ConfirmEmail(_ context.Context, userID int64, codeHash string, maxAttempts int, now time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.mail.addresses[userID]
	if e == nil || e.Pending == "" || !e.expiresAt.After(now) || e.attempts >= maxAttempts {
		return false, nil
	}
	e.attempts++
	if e.codeHash != codeHash {
		return false, nil
	}
	e.Address, e.confirmedAt, e.Pending, e.codeHash = e.Pending, now, "", ""
	return true, nil
}

func (m *Memory) SetMailChoices(_ context.Context, userID int64, buildMail, workspaceMail bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.mail.addresses[userID]
	if e == nil {
		return ErrNotFound
	}
	e.BuildMail, e.WorkspaceMail = buildMail, workspaceMail
	return nil
}

func (m *Memory) SetMailLanguage(_ context.Context, userID int64, language string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if email := m.mail.addresses[userID]; email != nil {
		email.language = language
	}
	return nil
}

func (m *Memory) DeleteUserEmail(_ context.Context, userID int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.mail.addresses, userID)
	return nil
}

func (m *Memory) notifiedLocked(userID int64, event string) bool {
	return slices.ContainsFunc(m.mail.notifications, func(n *memoryNotification) bool { return n.UserID == userID && n.Event == event })
}

func (m *Memory) QueueNotification(_ context.Context, n Notification, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	forAdmins := n.UserID == 0
	for _, member := range m.workspaces.members {
		if member.WorkspaceID != n.WorkspaceID || !forAdmins && member.UserID != n.UserID ||
			!m.wantsMailLocked(n.WorkspaceID, member.UserID, forAdmins) || m.notifiedLocked(member.UserID, n.Event) {
			continue
		}
		row := n
		row.ID, row.UserID, row.CreatedAt = m.id(), member.UserID, now
		m.mail.notifications = append(m.mail.notifications, &memoryNotification{Notification: row, forAdmins: forAdmins, next: &now})
	}
	return nil
}

func (m *Memory) ClaimNotification(_ context.Context, now, until time.Time) (Notification, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, n := range m.mail.notifications {
		if n.next == nil || n.next.After(now) || !m.wantsMailLocked(n.WorkspaceID, n.UserID, n.forAdmins) {
			continue
		}
		n.next = &until
		n.Attempts++
		claimed := n.Notification
		claimed.Address, claimed.Language = m.mail.addresses[n.UserID].Address, m.mail.addresses[n.UserID].language
		return claimed, nil
	}
	return Notification{}, ErrNotFound
}

func (m *Memory) RetryNotification(_ context.Context, id int64, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, n := range m.mail.notifications {
		if n.ID == id {
			n.next = &at
		}
	}
	return nil
}

func (m *Memory) EndNotification(_ context.Context, id int64, sent bool, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, n := range m.mail.notifications {
		if n.ID == id {
			n.next, n.Body = nil, ""
			if sent {
				n.sentAt = &now
			}
		}
	}
	return nil
}

func (m *Memory) UnreportedBuilds(_ context.Context, since time.Time) ([]Build, error) {
	return m.selectBuilds(func(b Build) bool {
		return b.FinishedAt != nil && b.FinishedAt.After(since) && (b.Status == BuildFailed || b.Status == BuildError) &&
			m.wantsMailLocked(b.WorkspaceID, b.UserID, false) && !m.mail.addresses[b.UserID].confirmedAt.After(*b.FinishedAt) &&
			!m.notifiedLocked(b.UserID, BuildEvent(b.ID))
	}), nil
}

func (m *Memory) ChargedWorkspaces(_ context.Context, since time.Time) ([]int64, error) {
	out := []int64{}
	for _, b := range m.selectBuilds(func(b Build) bool { return b.FinishedAt != nil && b.FinishedAt.After(since) && b.BilledCredits > 0 }) {
		if !slices.Contains(out, b.WorkspaceID) {
			out = append(out, b.WorkspaceID)
		}
	}
	return out, nil
}

func (m *Memory) ExpiringBuildSecrets(_ context.Context, now, before time.Time) ([]BuildSecret, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []BuildSecret{}
	for _, s := range m.builds.secrets {
		if s.ExpiresAt != nil && s.ExpiresAt.After(now) && !s.ExpiresAt.After(before) {
			out = append(out, s)
		}
	}
	return out, nil
}
