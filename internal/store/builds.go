package store

import (
	"context"
	"fmt"
	"time"
)

// BuildStatus is the state of one hosted build.
type BuildStatus string

const (
	BuildQueued    BuildStatus = "queued"
	BuildLaunching BuildStatus = "launching"
	BuildRunning   BuildStatus = "running"
	BuildSucceeded BuildStatus = "succeeded"
	BuildFailed    BuildStatus = "failed"
	BuildCancelled BuildStatus = "cancelled"
	// BuildError is a platform fault. It is never charged.
	BuildError BuildStatus = "error"
)

// Terminal reports whether the build has ended.
func (s BuildStatus) Terminal() bool {
	return s == BuildSucceeded || s == BuildFailed || s == BuildCancelled || s == BuildError
}

type Build struct {
	ID                   int64
	UserID               int64
	RepositoryGitHubID   int64
	Repository           string
	InstallationGitHubID int64
	Private              bool
	Ref                  string
	CommitSHA            string
	AppDir               string
	Target               string
	Status               BuildStatus
	Reason               string
	CreditsPerMinute     int64
	MaxMinutes           int64
	BilledMinutes        int64
	BilledCredits        int64
	RetentionDays        int
	RunnerID             string
	RunnerReleased       bool
	CreatedAt            time.Time
	LaunchedAt           *time.Time
	ClaimedAt            *time.Time
	LastSeenAt           *time.Time
	FinishedAt           *time.Time
}

type BuildArtifact struct {
	ID         int64
	BuildID    int64
	Name       string
	Size       int64
	SHA256     string
	StorageKey string
	ExpiresAt  time.Time
}

type BuildLogLine struct {
	ID   int64
	Text string
}

// BuildSecret is one encrypted signing input of a repository. Kind is "env" or
// "file"; Name is the variable or the path in the repository.
type BuildSecret struct {
	ID                 int64
	UserID             int64
	RepositoryGitHubID int64
	Kind               string
	Name               string
	Ciphertext         []byte
	UpdatedAt          time.Time
}

// BuildLimits are the plan limits applied when a build is created. A negative
// value means no limit.
type BuildLimits struct {
	Credits    int64
	Builds     int64
	MaxMinutes int64
}

// BuildUsage is what an account used in one period. Reserved is the highest
// possible cost of builds that have not ended.
type BuildUsage struct {
	Builds   int64
	Credits  int64
	Reserved int64
}

// QuotaError reports that a plan limit refused a build.
type QuotaError struct{ Reason string }

func (e *QuotaError) Error() string { return "store: quota: " + e.Reason }

// admitBuild applies the limits to the current usage and returns how many
// minutes the build may run.
func admitBuild(limits BuildLimits, usage BuildUsage, rate int64) (int64, error) {
	if limits.Builds >= 0 && usage.Builds >= limits.Builds {
		return 0, &QuotaError{Reason: fmt.Sprintf("Your plan includes %d builds per month and all are used.", limits.Builds)}
	}
	minutes := limits.MaxMinutes
	if limits.Credits >= 0 {
		minutes = min(minutes, (limits.Credits-usage.Credits-usage.Reserved)/rate)
	}
	if minutes < 1 {
		return 0, &QuotaError{Reason: "Your plan's build credits for this month are used or reserved by builds in progress."}
	}
	return minutes, nil
}

// buildCharge returns the minutes to bill for a build that ends at now. Time
// counts from the claim, rounds up to a minute and never exceeds the deadline
// that was reserved.
func buildCharge(b Build, status BuildStatus, now time.Time) int64 {
	if b.ClaimedAt == nil || status == BuildError {
		return 0
	}
	elapsed := now.Sub(*b.ClaimedAt)
	minutes := max(int64((elapsed+time.Minute-1)/time.Minute), 1)
	return min(minutes, b.MaxMinutes)
}

// BuildStore persists hosted builds. Methods that take a user id only return
// that user's rows.
type BuildStore interface {
	// AccountPlan returns an empty name for an account without a plan row.
	AccountPlan(ctx context.Context, userID int64) (string, error)
	SetAccountPlan(ctx context.Context, userID int64, plan string, now time.Time) error

	// CreateBuild checks the limits and inserts a queued build in one step, so
	// concurrent requests cannot pass the same remaining allowance.
	CreateBuild(ctx context.Context, build Build, limits BuildLimits, periodStart, now time.Time) (Build, error)
	BuildUsage(ctx context.Context, userID int64, periodStart time.Time) (BuildUsage, error)
	// LaunchNextBuild moves the user's oldest queued build to launching when
	// both the user and the platform have a free slot, else ErrNotFound.
	LaunchNextBuild(ctx context.Context, userID int64, userMax, platformMax int, launchTokenHash, runnerSuffix string, now time.Time) (Build, error)
	// ClaimBuild exchanges a launch token for a session token exactly once.
	ClaimBuild(ctx context.Context, launchTokenHash, sessionTokenHash string, now time.Time) (Build, error)
	// TouchBuild returns the running build of a session and records contact.
	TouchBuild(ctx context.Context, sessionTokenHash string, now time.Time) (Build, error)
	// FinishBuild ends a build and charges it. The second result is false when
	// the build had already ended.
	FinishBuild(ctx context.Context, id int64, status BuildStatus, reason string, now time.Time) (Build, bool, error)
	BuildByID(ctx context.Context, userID, id int64) (Build, error)
	BuildsByUser(ctx context.Context, userID int64, limit int) ([]Build, error)
	// OpenBuilds returns every build that has not ended, oldest first.
	OpenBuilds(ctx context.Context) ([]Build, error)
	// UnreleasedBuilds returns ended builds whose runner may still exist.
	UnreleasedBuilds(ctx context.Context) ([]Build, error)
	MarkBuildReleased(ctx context.Context, id int64) error

	AppendBuildLogs(ctx context.Context, buildID int64, lines []string, maxLines int) error
	BuildLogsAfter(ctx context.Context, buildID, afterID int64, limit int) ([]BuildLogLine, error)
	// PruneBuildLogs deletes logs of builds past their retention.
	PruneBuildLogs(ctx context.Context, now time.Time) error

	AddBuildArtifact(ctx context.Context, artifact BuildArtifact) (BuildArtifact, error)
	BuildArtifacts(ctx context.Context, buildID int64) ([]BuildArtifact, error)
	ExpiredBuildArtifacts(ctx context.Context, now time.Time) ([]BuildArtifact, error)
	DeleteBuildArtifact(ctx context.Context, id int64) error

	SetBuildSecret(ctx context.Context, secret BuildSecret) error
	BuildSecrets(ctx context.Context, userID, repositoryGitHubID int64) ([]BuildSecret, error)
	DeleteBuildSecret(ctx context.Context, userID, id int64) (BuildSecret, error)

	StripeCustomer(ctx context.Context, userID int64) (string, error)
	SetStripeCustomer(ctx context.Context, userID int64, customerID string) error
	UserByStripeCustomer(ctx context.Context, customerID string) (int64, error)
}
