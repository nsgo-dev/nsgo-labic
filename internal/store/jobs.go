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
	BilledMinutes        int64
	BilledCredits        int64
	CreatedAt            time.Time
	UpdatedAt            time.Time
	LedgerCount          int
	LastLedger           string
	// RunnerClass is the label of the on-demand machines that the job asks for. It is empty for a job that waits for an agent.
	RunnerClass string
}

// JobLogLine is one line of runner output for a job.
type JobLogLine struct {
	ID          int64
	JobID       int64
	AgentID     int64
	RunnerName  string
	LogFile     string
	StartOffset int64
	LineNo      int
	Text        string
	CreatedAt   time.Time
}

// IgnoredJob records a queued webhook job that could not be attached to a
// repository, so the user sees why nothing ran.
type IgnoredJob struct {
	ID                   int64
	GitHubJobID          int64
	UserID               *int64
	InstallationGitHubID int64
	Repository           string
	JobName              string
	Labels               string
	Reason               string
	FirstSeenAt          time.Time
	LastSeenAt           time.Time
	Occurrences          int
}

// AgentRunner is a runner registered to GitHub by an agent for one pool.
type AgentRunner struct {
	AgentID      int64
	AgentName    string
	RunnerName   string
	Repository   string
	Labels       string
	State        string
	RemovalState string
	RemovalError string
	RemovedAt    *time.Time
	UpdatedAt    time.Time
}

// RunnerEvent is one agent-reported runner lifecycle event.
type RunnerEvent struct {
	ID         int64
	UserID     int64
	AgentID    int64
	RunnerName string
	Repository string
	Labels     string
	Event      string
	Message    string
	OccurredAt time.Time
	CreatedAt  time.Time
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
