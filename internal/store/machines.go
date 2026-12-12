package store

import "time"

type MachineState string

const (
	MachineAuthorized MachineState = "authorized"
	MachineOnline     MachineState = "online"
	MachineRevoked    MachineState = "revoked"
)

// Machine is a self-hosted host the user authorized once. The token only
// exists as a hash; the plaintext is shown when the machine is created.
type Machine struct {
	ID               int64
	UserID           int64
	Name             string
	Labels           string
	State            MachineState
	CreatedAt        time.Time
	LastSeenAt       *time.Time
	RevokedAt        *time.Time
	System           bool
	OS               string
	CloudAccountID   *int64
	CloudAccountName string
	InstanceName     string
	CleanupFailed    bool
}

func (m Machine) IsOpen() bool { return m.State != MachineRevoked }
