package store

import "time"

// BuildMachine is one machine that the launcher was asked for. The record exists before the machine, so a machine without one belongs to nobody.
type BuildMachine struct {
	Name    string
	BuildID int64
	// Zone and MachineType are where the launcher asked for it last.
	Zone        string
	MachineType string
	CreatedAt   time.Time
	// LaunchedAt is when the cloud accepted the machine. It stays nil when the answer was lost, and then the machine may appear later.
	LaunchedAt *time.Time
	// DeletedAt is when the machine was seen to be gone.
	DeletedAt *time.Time
	// Needed reports whether the build has not ended and still uses this machine.
	Needed bool
	// BuildEndedAt is when the build ended, and nil before.
	BuildEndedAt *time.Time
}

// BuildPause is the operator's switch for all builds. Builds start while Reason is empty.
type BuildPause struct {
	Reason    string
	ChangedAt time.Time
}
