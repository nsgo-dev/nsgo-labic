package store

import (
	"context"
	"errors"
	"time"
)

// deletedLogin is what a deleted account is called.
const deletedLogin = "deleted"

// ErrFreeBuildsUsed reports that a workspace used free builds in this month.
var ErrFreeBuildsUsed = errors.New("store: free builds were used")

// SoleOwnerError names the team workspaces that would lose their only owner.
type SoleOwnerError struct{ Workspaces []Workspace }

func (e *SoleOwnerError) Error() string { return "store: the only owner of team workspaces" }

// FreeAllowance is whose free builds a build uses.
type FreeAllowance struct {
	UserID int64
	// Key names the GitHub account without revealing it.
	Key string
}

// FreeBuildHold keeps a person from free builds until a time.
type FreeBuildHold struct {
	Key    string
	EndsAt time.Time
}

// Conversion turns a personal workspace into a team.
type Conversion struct {
	WorkspaceID int64
	UserID      int64
	Name        string
	// Paid allows the conversion after builds in this month.
	Paid        bool
	PeriodStart time.Time
	// Hold applies when the workspace has builds in this month, because the person gets a new personal workspace.
	Hold FreeBuildHold
}

// AccountDeletion is the end of an account.
type AccountDeletion struct {
	UserID      int64
	PeriodStart time.Time
	// Hold applies when the personal workspace has builds in this month, because the person can sign in again as somebody new.
	Hold FreeBuildHold
}

// AccountExit is what a deleted account left behind.
type AccountExit struct {
	// PersonalID is the deleted personal workspace, or zero when there was none.
	PersonalID int64
	// Teams are the workspaces that go on without the person.
	Teams []int64
}

// DeletedAccount is an account whose authorization on GitHub is still stored.
type DeletedAccount struct {
	UserID    int64
	DeletedAt time.Time
}

// Where people accept the terms.
const (
	TermsAtSignIn   = "sign_in"
	TermsAtCheckout = "checkout"
)

// TermsAcceptance is one version of the terms and the privacy policy that a person accepted.
type TermsAcceptance struct {
	UserID  int64
	Version string
	// Place is TermsAtSignIn or TermsAtCheckout.
	Place string
	// WorkspaceID is the workspace that a checkout paid for, or zero.
	WorkspaceID int64
	AcceptedAt  time.Time
}

// ExitStore ends workspaces and accounts. A deletion has a first step, which ends all access in one transaction, and a last one, when no package and no machine is left. The work in between can stop at any point and start again.
type ExitStore interface {
	// DeleteWorkspace takes a workspace away from its members and deletes its name, members, invitations, repositories, credentials and triggers. It returns ErrNotFound when the workspace is deleted already, or when ownerID is set and does not own it.
	DeleteWorkspace(ctx context.Context, id, ownerID int64, now time.Time) error
	// DeletedWorkspaces returns the deleted workspaces that still have something to delete, oldest first.
	DeletedWorkspaces(ctx context.Context) ([]Workspace, error)
	// DeletableBuilds returns builds of a deleted workspace that ended before a time and whose machines are gone. It returns none of any other workspace.
	DeletableBuilds(ctx context.Context, workspaceID int64, endedBefore time.Time, limit int) ([]int64, error)
	// StoredArtifacts returns every package of a build that can be in storage, also the pending ones.
	StoredArtifacts(ctx context.Context, buildID int64) ([]BuildArtifact, error)
	// DeleteBuild deletes a build of a deleted workspace with its log. It returns ErrConflict while the build has packages.
	DeleteBuild(ctx context.Context, workspaceID, id int64) error
	// FinishWorkspaceDeletion deletes the rest and reports whether the workspace is gone. It is not while builds are left. A workspace with payments keeps its Stripe customer and its credit entries, without their descriptions.
	FinishWorkspaceDeletion(ctx context.Context, id int64, now time.Time) (bool, error)
	// ConvertWorkspace makes a team of the user's personal workspace. It returns ErrFreeBuildsUsed for an unpaid one with builds in this month, and ErrNotFound when the workspace is not personal any more.
	ConvertWorkspace(ctx context.Context, conversion Conversion) (Workspace, error)

	// DeleteAccount deletes the user's personal workspace, takes the user out of all teams and removes what identifies the person. It returns a SoleOwnerError while a team needs the user, and ErrNotFound for a deleted account.
	DeleteAccount(ctx context.Context, deletion AccountDeletion, now time.Time) (AccountExit, error)
	// DeletedAccounts returns the deleted accounts until FinishAccountDeletion settles them.
	DeletedAccounts(ctx context.Context) ([]DeletedAccount, error)
	// FinishAccountDeletion erases the stored GitHub authorization, and what a request that ran during the deletion wrote. settled says that no such request can run any more, so this is the last time.
	FinishAccountDeletion(ctx context.Context, userID int64, settled bool, now time.Time) error
	// PruneFreeBuildHolds deletes the holds that have ended.
	PruneFreeBuildHolds(ctx context.Context, now time.Time) error

	AcceptTerms(ctx context.Context, acceptance TermsAcceptance) error
	// TermsAcceptances returns what a person accepted, newest first.
	TermsAcceptances(ctx context.Context, userID int64) ([]TermsAcceptance, error)
}
