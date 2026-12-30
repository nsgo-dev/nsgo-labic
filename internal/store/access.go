package store

import (
	"context"
	"time"
)

// AccessGrant is an operator's decision about who may sign in while a deployment is closed. It is bound to a GitHub account id, because a login can be renamed and then taken by someone else.
type AccessGrant struct {
	GitHubID  int64
	Login     string
	Note      string
	CreatedAt time.Time
	// RevokedAt is set when the account may not sign in, whatever else would admit it.
	RevokedAt *time.Time
}

type AccessStore interface {
	// GrantAccess admits an account, also after a revocation. An empty note keeps the stored one.
	GrantAccess(ctx context.Context, grant AccessGrant) error
	// RevokeAccess keeps an account out, also one that never had a grant, and ends its sessions, API tokens and codes. Whoever reads a session or token checks the access again, so one that a sign-in creates at the same moment does not work either.
	RevokeAccess(ctx context.Context, githubID int64, login string, now time.Time) error
	// AccessGrant returns ErrNotFound for accounts without a decision.
	AccessGrant(ctx context.Context, githubID int64) (AccessGrant, error)
	// AccessGrants lists the decisions by login, with the revoked ones.
	AccessGrants(ctx context.Context) ([]AccessGrant, error)
	// SharesTeam reports whether the account is in a team workspace with someone else. A team of its own proves nothing, because anyone who signed in once can create one.
	SharesTeam(ctx context.Context, githubID int64) (bool, error)
}
