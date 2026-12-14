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

	// Inventory reported by the agent once when it starts.
	Arch            string
	CPUModel        string
	CPUThreads      int
	MemBytes        int64
	MemType         string
	DiskBytes       int64
	DiskType        string
	AgentVersion    string
	SpecsReportedAt *time.Time

	// Latest usage snapshot reported by the agent.
	CPUPercent      float64
	MemUsedBytes    int64
	DiskUsedBytes   int64
	UsageReportedAt *time.Time

	// GroupID is nil when the machine belongs to no group.
	GroupID   *int64
	GroupName string
}

// MachineSpecs is the inventory an agent reports once at startup.
type MachineSpecs struct {
	OS           string
	Arch         string
	CPUModel     string
	CPUThreads   int
	MemBytes     int64
	MemType      string
	DiskBytes    int64
	DiskType     string
	AgentVersion string
}

// MachineUsage is one usage snapshot reported by an agent.
type MachineUsage struct {
	CPUPercent    float64
	MemUsedBytes  int64
	DiskUsedBytes int64
}

// AgentGroup is a named collection of one account's machines.
type AgentGroup struct {
	ID        int64
	UserID    int64
	Name      string
	CreatedAt time.Time
	Members   int
}

func (m Machine) IsOpen() bool { return m.State != MachineRevoked }

// IsRevoked reports whether the machine was revoked. Templates compare it
// without converting the state type.
func (m Machine) IsRevoked() bool { return m.State == MachineRevoked }
