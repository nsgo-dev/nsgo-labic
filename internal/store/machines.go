package store

import "time"

type MachineState string

const (
	// MachineCreating is a machine that Compute Engine has not accepted yet.
	MachineCreating MachineState = "creating"
	// MachineWaiting is a machine that boots, or whose runner waits for a job.
	MachineWaiting MachineState = "waiting"
	MachineRunning MachineState = "running"
	// MachineEnded is a machine that needs nothing but its removal.
	MachineEnded MachineState = "ended"
)

// Machine is an on-demand machine that runs one GitHub Actions job. The record exists before the instance, so no instance is without one.
type Machine struct {
	ID int64
	// Name is the name of the instance and of the runner on GitHub.
	Name                 string
	Class                string
	UserID               int64
	RepositoryID         int64
	RepositoryFullName   string
	InstallationGitHubID int64
	Project              string
	Zone                 string
	MachineType          string
	RunnerID             int64
	// GitHubJobID is the job that the runner got. GitHub chooses it.
	GitHubJobID int64
	State       MachineState
	// Reason says why the machine ended.
	Reason     string
	CreatedAt  time.Time
	LaunchedAt *time.Time
	StartedAt  *time.Time
	EndedAt    *time.Time
	// ExpiresAt is when Compute Engine deletes the instance by itself. It is nil until the first request for an instance.
	ExpiresAt         *time.Time
	InstanceDeletedAt *time.Time
	RunnerRemovedAt   *time.Time
}

// Open reports whether something of the machine is left on Google Cloud or GitHub.
func (m Machine) Open() bool { return m.InstanceDeletedAt == nil || m.RunnerRemovedAt == nil }
