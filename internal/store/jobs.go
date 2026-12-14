package store

import "time"

// JobState tracks one GitHub Actions job from the workflow_job webhook.
type JobState string

const (
	JobPending   JobState = "pending"
	JobAccepted  JobState = "accepted"
	JobRunning   JobState = "running"
	JobCompleted JobState = "completed"
	JobFailed    JobState = "failed"
	JobCancelled JobState = "cancelled"
)

func (s JobState) Terminal() bool {
	switch s {
	case JobCompleted, JobFailed, JobCancelled:
		return true
	}
	return false
}

// Job is one queued or finished GitHub Actions job. The platform assigns an
// agent; GitHub still decides which runner executes the job.
type Job struct {
	ID                   int64
	GitHubJobID          int64
	RunID                int64
	UserID               int64
	RepositoryID         int64
	RepositoryFullName   string
	InstallationGitHubID int64
	WorkflowName         string
	JobName              string
	Labels               string
	State                JobState
	Conclusion           string
	AgentID              *int64
	AgentName            string
	RunnerName           string
	AcceptedAt           *time.Time
	StartedAt            *time.Time
	FinishedAt           *time.Time
	CreatedAt            time.Time
	UpdatedAt            time.Time
	LedgerCount          int
	LastLedger           string
}

// JobLedgerEntry is one local execution event reported by an agent.
type JobLedgerEntry struct {
	ID         int64
	JobID      int64
	AgentID    int64
	Event      string
	RunnerName string
	Result     string
	Message    string
	EventKey   string
	OccurredAt time.Time
	CreatedAt  time.Time
}
