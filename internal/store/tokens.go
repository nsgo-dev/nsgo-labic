package store

import (
	"context"
	"time"
)

// MaxAPITokens is how many sign-ins of apps and tools one person keeps. A new one ends the one that was not used for the longest time.
const MaxAPITokens = 50

// APIToken is a sign-in of an app or a tool, without the token.
type APIToken struct {
	ID         int64
	UserID     int64
	Name       string
	Client     string
	Scopes     []string
	CreatedAt  time.Time
	LastUsedAt time.Time
	ExpiresAt  time.Time
}

const (
	// CodeSignIn is the kind of code that the browser hands to a client.
	CodeSignIn = "sign_in"
	// CodePairing is the kind that a person types into a client.
	CodePairing = "pairing"
)

// APICode is what a one-time code is worth, without the code.
type APICode struct {
	Kind   string
	UserID int64
	Scopes []string
	// The rest is empty for a pairing code.
	Client      string
	Name        string
	RedirectURI string
	// Challenge is the S256 challenge of PKCE.
	Challenge string
	ExpiresAt time.Time
}

// APIDevice is where the push messages of a sign-in go.
type APIDevice struct {
	ID            string
	UserID        int64
	TokenID       int64
	Platform      string
	Environment   string
	PushToken     string
	ActivityToken string
	Language      string
	Events        []string
	// RegisteredAt is when the device asked for all of its events. It hears nothing that happened before.
	RegisteredAt time.Time
}

// APITokenStore keeps the sign-ins of apps and tools. It gets hashes, never tokens or codes.
type APITokenStore interface {
	// SaveAPICode also removes expired codes. A person has one pairing code at a time, so a new one replaces it. It returns ErrNotFound for a deleted account.
	SaveAPICode(ctx context.Context, codeHash string, code APICode, now time.Time) error
	// TakeAPICode returns ErrNotFound for a code that is unknown, expired or taken before.
	TakeAPICode(ctx context.Context, codeHash, kind string, now time.Time) (APICode, error)

	// CreateAPIToken also removes expired tokens and those beyond MaxAPITokens. It returns ErrNotFound for a deleted account.
	CreateAPIToken(ctx context.Context, tokenHash string, token APIToken) (APIToken, error)
	// APITokenByHash returns ErrNotFound for a token that is unknown, expired or revoked.
	APITokenByHash(ctx context.Context, tokenHash string, now time.Time) (APIToken, error)
	// UseAPIToken records a use. It does nothing for a token that was revoked meanwhile.
	UseAPIToken(ctx context.Context, id int64, now, expiresAt time.Time) error
	// APITokensByUser returns the newest first.
	APITokensByUser(ctx context.Context, userID int64, now time.Time) ([]APIToken, error)
	// DeleteAPIToken returns the token that it ended.
	DeleteAPIToken(ctx context.Context, userID, id int64) (APIToken, error)

	// SaveAPIDevice adds or replaces the device of a sign-in. A device that someone else used before leaves that person. RegisteredAt stays as it was unless the device asks for an event that it did not hear before.
	SaveAPIDevice(ctx context.Context, device APIDevice) error
	APIDevicesByUser(ctx context.Context, userID int64) ([]APIDevice, error)
	DeleteAPIDevice(ctx context.Context, userID int64, id string) error
}
