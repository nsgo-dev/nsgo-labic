package store

import (
	"math"
	"strconv"
	"strings"
	"time"
)

// Agent is a host that registered itself with the control plane. The token
// exists only as a hash; the plaintext is returned once at enrollment.
type Agent struct {
	ID               int64
	UserID           int64
	GroupID          *int64
	GroupName        string
	Name             string
	Tags             string
	Labels           string
	MaxJobs          int
	OS               string
	Arch             string
	CPUModel         string
	CPUCores         int
	MemoryTotalBytes int64
	MemoryType       string
	DiskType         string
	DiskTotalBytes   int64
	CPUPercent       float64
	Load1            float64
	MemoryUsedBytes  int64
	DiskUsedBytes    int64
	MetricsAt        *time.Time
	LastSeenAt       *time.Time
	RevokedAt        *time.Time
	CreatedAt        time.Time
	Source           string
	CloudAccountID   *int64
	InstanceName     string
	CleanupFailed    bool
	ProvisionError   string
}

func (a Agent) IsOpen() bool { return a.RevokedAt == nil }

// HasGroup reports whether the agent belongs to the given group.
func (a Agent) HasGroup(id int64) bool { return a.GroupID != nil && *a.GroupID == id }

// AgentMetrics is the latest resource sample of one host.
type AgentMetrics struct {
	CPUPercent      float64
	Load1           float64
	MemoryUsedBytes int64
	DiskUsedBytes   int64
	SampledAt       time.Time
}

// AgentGroup is a user-defined collection of agents.
type AgentGroup struct {
	ID        int64
	UserID    int64
	Name      string
	CreatedAt time.Time
}

// PoolGroup binds a repository and label set to one agent group.
type PoolGroup struct {
	ID         int64
	UserID     int64
	Repository string
	Labels     string
	GroupID    int64
	GroupName  string
	CreatedAt  time.Time
}

// AgentEnrollToken authorizes exactly one agent enrollment until it expires.
type AgentEnrollToken struct {
	ID             int64
	UserID         int64
	ExpiresAt      time.Time
	UsedAt         *time.Time
	CreatedAt      time.Time
	Source         string
	CloudAccountID *int64
	InstanceName   string
}

// NormalizeArch maps the architecture reported by the host to a stable tag
// value, because Go reports amd64 while the fleet speaks x64.
func NormalizeArch(arch string) string {
	switch strings.ToLower(strings.TrimSpace(arch)) {
	case "amd64", "x86_64", "x64":
		return "x64"
	case "arm64", "aarch64":
		return "arm64"
	}
	return "unknown"
}

// MemoryTier buckets total memory into the sizes the scheduler assigns by. A
// host that reports 15.5 GiB rounds up into the 16g tier, never down.
func MemoryTier(totalBytes int64) string {
	if totalBytes <= 0 {
		return "mem-unknown"
	}
	gib := float64(totalBytes) / float64(1<<30)
	switch {
	case gib < 6:
		return "mem-4g"
	case gib < 12:
		return "mem-8g"
	case gib < 24:
		return "mem-16g"
	case gib < 48:
		return "mem-32g"
	case gib < 96:
		return "mem-64g"
	}
	return "mem-128g"
}

// AgentTags derives the scheduling labels from the reported profile. The
// order is fixed so the same profile always produces the same label string.
func AgentTags(os, arch, diskType string, memoryTotalBytes int64) string {
	tags := []string{
		labelValue(os),
		labelValue(NormalizeArch(arch)),
		MemoryTier(memoryTotalBytes),
		"disk-" + labelValue(diskType),
	}
	return strings.Join(tags, ",")
}

func labelValue(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	var b strings.Builder
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		case r == ' ' || r == '_' || r == '.':
			b.WriteByte('-')
		}
	}
	if b.Len() == 0 {
		return "unknown"
	}
	return b.String()
}

// MemoryUsage renders the latest memory sample as "used / total".
func (a Agent) MemoryUsage() string { return usage(a.MemoryUsedBytes, a.MemoryTotalBytes) }

// DiskUsage renders the latest disk sample as "used / total".
func (a Agent) DiskUsage() string { return usage(a.DiskUsedBytes, a.DiskTotalBytes) }

// MemoryPercent reports the latest memory sample as a percentage of the total.
func (a Agent) MemoryPercent() float64 {
	return percent(a.MemoryUsedBytes, a.MemoryTotalBytes)
}

// DiskPercent reports the latest disk sample as a percentage of the total.
func (a Agent) DiskPercent() float64 {
	return percent(a.DiskUsedBytes, a.DiskTotalBytes)
}

func percent(used, total int64) float64 {
	if total <= 0 || used <= 0 {
		return 0
	}
	value := float64(used) / float64(total) * 100
	if value > 100 {
		value = 100
	}
	return math.Round(value*10) / 10
}

func usage(used, total int64) string { return FormatBytes(used) + " / " + FormatBytes(total) }

// FormatBytes renders a byte count for the console.
func FormatBytes(bytes int64) string {
	if bytes <= 0 {
		return "0"
	}
	units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
	value := float64(bytes)
	unit := 0
	for value >= 1024 && unit < len(units)-1 {
		value /= 1024
		unit++
	}
	if unit == 0 {
		return strconv.FormatInt(bytes, 10) + " B"
	}
	return strconv.FormatFloat(value, 'f', 1, 64) + " " + units[unit]
}
