// Package store persists accounts, sessions, installations, repositories and
// audit events. Every query is scoped by user, so one account cannot read
// another account's rows.
package store

import (
	"context"
	"errors"
	"time"
)

var ErrNotFound = errors.New("store: not found")

type User struct {
	ID        int64
	GitHubID  int64
	Login     string
	Name      string
	AvatarURL string
	CreatedAt time.Time
}

type Session struct {
	ID        int64
	UserID    int64
	TokenHash string
	ExpiresAt time.Time
	CreatedAt time.Time
}

type Installation struct {
	ID           int64
	UserID       int64
	GitHubID     int64
	AccountLogin string
	CreatedAt    time.Time
}

type Repository struct {
	ID             int64
	InstallationID int64
	GitHubID       int64
	FullName       string
	Private        bool
}

type AuditEvent struct {
	ID        int64
	UserID    int64
	Action    string
	Subject   string
	CreatedAt time.Time
}

type Store interface {
	UpsertUser(ctx context.Context, githubID int64, login, name, avatarURL string) (User, error)
	UserByID(ctx context.Context, id int64) (User, error)

	CreateSession(ctx context.Context, userID int64, tokenHash string, expiresAt time.Time) (Session, error)
	SessionByHash(ctx context.Context, tokenHash string) (Session, error)
	DeleteSession(ctx context.Context, tokenHash string) error
	DeleteExpiredSessions(ctx context.Context, now time.Time) error

	UpsertInstallation(ctx context.Context, userID, githubID int64, accountLogin string) (Installation, error)
	InstallationsByUser(ctx context.Context, userID int64) ([]Installation, error)
	ReplaceRepositories(ctx context.Context, installationID int64, repos []Repository) error
	RepositoriesByUser(ctx context.Context, userID int64) ([]Repository, error)
	RepositoryByGitHubID(ctx context.Context, userID, githubID int64) (Repository, error)

	SaveGitHubToken(ctx context.Context, userID int64, ciphertext []byte) error
	GitHubToken(ctx context.Context, userID int64) ([]byte, error)

	AddAudit(ctx context.Context, userID int64, action, subject string) error
	AuditByUser(ctx context.Context, userID int64, limit int) ([]AuditEvent, error)

	Ping(ctx context.Context) error
	Close()
}
