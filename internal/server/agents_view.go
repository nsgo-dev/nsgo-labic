package server

import (
	"fmt"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/fleet"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// onlineWindow is how long a machine stays online after its last contact.
const onlineWindow = 2 * time.Minute

// agentRow is the dashboard view of one agent.
type agentRow struct {
	Machine     store.Machine
	Online      bool
	Labels      []string
	GroupID     int64
	CPUPercent  int64
	MemPercent  int64
	DiskPercent int64
	MemTotal    string
	MemUsed     string
	DiskTotal   string
	DiskUsed    string
	LastReport  string
}

func buildAgents(machines []store.Machine, now time.Time) []agentRow {
	rows := make([]agentRow, 0, len(machines))
	for _, machine := range machines {
		row := agentRow{
			Machine:     machine,
			Labels:      fleet.Labels(machine.OS, machine.Arch, machine.MemBytes),
			MemTotal:    humanBytes(machine.MemBytes),
			MemUsed:     humanBytes(machine.MemUsedBytes),
			DiskTotal:   humanBytes(machine.DiskBytes),
			DiskUsed:    humanBytes(machine.DiskUsedBytes),
			CPUPercent:  percentOf(machine.CPUPercent, 100),
			MemPercent:  percentOf(float64(machine.MemUsedBytes), float64(machine.MemBytes)),
			DiskPercent: percentOf(float64(machine.DiskUsedBytes), float64(machine.DiskBytes)),
			LastReport:  "never",
		}
		if machine.GroupID != nil {
			row.GroupID = *machine.GroupID
		}
		if machine.UsageReportedAt != nil {
			row.LastReport = machine.UsageReportedAt.UTC().Format("2006-01-02 15:04")
		}
		if machine.State != store.MachineRevoked && machine.LastSeenAt != nil {
			row.Online = now.Sub(*machine.LastSeenAt) <= onlineWindow
		}
		rows = append(rows, row)
	}
	return rows
}

// percentOf caps the result at 100, so a usage value above the reported total
// still renders a sane bar.
func percentOf(used, total float64) int64 {
	if used <= 0 || total <= 0 {
		return 0
	}
	value := int64(used * 100 / total)
	if value > 100 {
		return 100
	}
	return value
}

func humanBytes(bytes int64) string {
	if bytes <= 0 {
		return "—"
	}
	if bytes < 1<<30 {
		return fmt.Sprintf("%d MiB", bytes>>20)
	}
	return fmt.Sprintf("%.1f GiB", float64(bytes)/float64(int64(1)<<30))
}
