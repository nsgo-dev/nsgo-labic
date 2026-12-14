package store

import "time"

type RunnerState string

const (
	RunnerPending   RunnerState = "pending"
	RunnerEnrolled  RunnerState = "enrolled"
	RunnerRunning   RunnerState = "running"
	RunnerCompleted RunnerState = "completed"
	RunnerFailed    RunnerState = "failed"
	RunnerRevoked   RunnerState = "revoked"
	RunnerExpired   RunnerState = "expired"
)

// Runner is a self-hosted runner request. The token only exists as a hash;
// the plaintext is shown once when the runner is created.
type Runner struct {
	ID                   int64
	UserID               int64
	RepositoryID         int64
	RepositoryFullName   string
	InstallationGitHubID int64
	MachineID            *int64
	MachineName          string
	AgentID              *int64
	AgentName            string
	ComputeSource        string
	OS                   string
	CreditsPerMinute     int64
	BilledMinutes        int64
	BilledCredits        int64
	Label                string
	State                RunnerState
	CreatedAt            time.Time
	ExpiresAt            time.Time
	EnrolledAt           *time.Time
	DispatchedAt         *time.Time
	LastSeenAt           *time.Time
	FinishedAt           *time.Time
	RevokedAt            *time.Time
}

func (r Runner) IsOpen() bool {
	switch r.State {
	case RunnerPending, RunnerEnrolled, RunnerRunning:
		return true
	}
	return false
}

// CanTransition reports whether an agent may move a runner between states.
func CanTransition(from, to RunnerState) bool {
	switch from {
	case RunnerEnrolled:
		return to == RunnerRunning || to == RunnerCompleted || to == RunnerFailed
	case RunnerRunning:
		return to == RunnerRunning || to == RunnerCompleted || to == RunnerFailed
	}
	return false
}
