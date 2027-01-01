package store

import (
	"context"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

// PushEvent is a push that a worker still has to look at. It says what GitHub said about the repository when it was pushed.
type PushEvent struct {
	DeliveryID           string
	RepositoryGitHubID   int64
	InstallationGitHubID int64
	Repository           string
	Private              bool
	DefaultBranch        string
	RefKind              string
	Ref                  string
	CommitSHA            string
	ReceivedAt           time.Time
	// Attempts counts how often a worker took the push, with this time.
	Attempts int
}

// Refusal says why a push started no build.
type Refusal struct {
	Code   cloudapi.Code
	Reason string
	// CommitStatus is the context of the status for GitHub, or empty for none.
	CommitStatus string
}

// RefusedPush is a push that matched a trigger and started no build.
type RefusedPush struct {
	TriggerID  int64
	Repository string
	RefKind    string
	Ref        string
	CommitSHA  string
	AppDir     string
	Target     string
	Channel    string
	Code       cloudapi.Code
	Reason     string
	CreatedAt  time.Time
}

// CommitStatus is a result that GitHub does not have yet.
type CommitStatus struct {
	ID int64
	// BuildID is zero for a refused push.
	BuildID              int64
	RepositoryGitHubID   int64
	InstallationGitHubID int64
	Repository           string
	CommitSHA            string
	Context              string
	// State is BuildQueued until the build has ended. It is empty for a refused push.
	State BuildStatus
	// Signing is that of the build.
	Signing cloudapi.SigningState
	// Since is when the build was created or ended.
	Since    time.Time
	Attempts int
}

// EventStore keeps what a server has to do after it answered, so another process can go on when it stops. Whoever claims a row has it until a time, and after that the next claim can get it.
type EventStore interface {
	// InsertPush records a delivery with its push in one step. It returns false for a delivery that was recorded before.
	InsertPush(ctx context.Context, push PushEvent) (bool, error)
	// ClaimPush returns ErrNotFound when no push is due.
	ClaimPush(ctx context.Context, now, until time.Time) (PushEvent, error)
	RetryPush(ctx context.Context, deliveryID string, at time.Time) error
	FinishPush(ctx context.Context, deliveryID string) error
	// TriggersRun returns the ids of the triggers that a delivery started or that were refused.
	TriggersRun(ctx context.Context, deliveryID string) ([]int64, error)
	// RefusePush records that a trigger starts no build for a push. It returns false when the trigger has a build or a refusal for this delivery, or its workspace is deleted.
	RefusePush(ctx context.Context, push PushEvent, trigger BuildTrigger, refusal Refusal, now time.Time) (bool, error)
	// RefusedPushes returns the newest first.
	RefusedPushes(ctx context.Context, workspaceID int64, limit int) ([]RefusedPush, error)

	// ClaimCommitStatus returns ErrNotFound when no status is due. Nobody else gets the row before the claim ends.
	ClaimCommitStatus(ctx context.Context, now, until time.Time) (CommitStatus, error)
	// ReleaseCommitStatus ends a claim. Without a next time, GitHub is not told this state again. A state that changed during the claim is due at once in any case.
	ReleaseCommitStatus(ctx context.Context, status CommitStatus, next *time.Time) error
	// SetCommitStatuses allows the results of members who cannot push to the repository.
	SetCommitStatuses(ctx context.Context, workspaceID, repositoryGitHubID int64, allowed bool) error

	// PruneEvents gives up the messages from before unsent, and forgets the work from before done.
	PruneEvents(ctx context.Context, unsent, done time.Time) error
}
