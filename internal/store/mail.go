package store

import (
	"context"
	"strconv"
	"time"
)

// UserEmail is where a user gets notifications.
type UserEmail struct {
	// Address is empty until the user has confirmed one.
	Address string
	// Pending is an address that waits for its code.
	Pending string
	// BuildMail is for the user's own failed builds, and WorkspaceMail for what admins look after.
	BuildMail     bool
	WorkspaceMail bool
}

// Notification is one message to one person.
type Notification struct {
	ID          int64
	WorkspaceID int64
	// UserID is zero in QueueNotification for a message to every admin of the workspace.
	UserID int64
	// Event names what the message is about. A person gets one message about it.
	Event   string
	Subject string
	Body    string
	// Address is the person's address when the message was claimed.
	Address string
	// Language is the one of the person: a tag such as ja, or empty for English.
	Language  string
	CreatedAt time.Time
	Attempts  int
}

// BuildEvent is the event of a build that failed.
func BuildEvent(id int64) string { return "build:" + strconv.FormatInt(id, 10) }

// MailStore keeps addresses and messages. A message goes to members only, and only while they want it.
type MailStore interface {
	// UserEmail returns ErrNotFound for a user who never entered an address.
	UserEmail(ctx context.Context, userID int64) (UserEmail, error)
	// SetPendingEmail keeps the confirmed address until the new one is confirmed. It returns ErrNotFound for a deleted account.
	SetPendingEmail(ctx context.Context, userID int64, address, codeHash string, expiresAt time.Time) error
	// ConfirmEmail returns false for a wrong or old code, and for any code after that many wrong ones.
	ConfirmEmail(ctx context.Context, userID int64, codeHash string, maxAttempts int, now time.Time) (bool, error)
	SetMailChoices(ctx context.Context, userID int64, buildMail, workspaceMail bool) error
	// SetMailLanguage does nothing for a user without an address.
	SetMailLanguage(ctx context.Context, userID int64, language string) error
	DeleteUserEmail(ctx context.Context, userID int64) error

	// QueueNotification records a message for everyone who wants it and has none about the event.
	QueueNotification(ctx context.Context, n Notification, now time.Time) error
	// ClaimNotification returns ErrNotFound when no message is due. Another claim gets the message after until.
	ClaimNotification(ctx context.Context, now, until time.Time) (Notification, error)
	RetryNotification(ctx context.Context, id int64, at time.Time) error
	// EndNotification records that a message was sent, or that it is given up.
	EndNotification(ctx context.Context, id int64, sent bool, now time.Time) error

	// UnreportedBuilds returns the builds that failed since then, whose member wants mail and has none about them.
	UnreportedBuilds(ctx context.Context, since time.Time) ([]Build, error)
	// ChargedWorkspaces returns the workspaces with builds that ended since then and cost credits.
	ChargedWorkspaces(ctx context.Context, since time.Time) ([]int64, error)
}
