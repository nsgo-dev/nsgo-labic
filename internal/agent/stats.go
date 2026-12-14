package agent

import (
	"runtime"
	"strings"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/mem"
)

// Version is the agent build version reported to the control plane.
var Version = "dev"

// Specs is the inventory reported once when an agent starts.
type Specs struct {
	OS           string `json:"os"`
	Arch         string `json:"arch"`
	CPUModel     string `json:"cpu_model"`
	CPUThreads   int    `json:"cpu_threads"`
	MemBytes     int64  `json:"mem_bytes"`
	MemType      string `json:"mem_type"`
	DiskBytes    int64  `json:"disk_bytes"`
	DiskType     string `json:"disk_type"`
	AgentVersion string `json:"agent_version"`
}

// Usage is one usage snapshot reported every minute.
type Usage struct {
	CPUPercent    float64 `json:"cpu_percent"`
	MemUsedBytes  int64   `json:"mem_used_bytes"`
	DiskUsedBytes int64   `json:"disk_used_bytes"`
}

// Collector reads inventory and usage from the host.
type Collector interface {
	Specs() (Specs, error)
	Usage() (Usage, error)
}

// SystemCollector reads from the running machine. Detection of memory and disk
// media type is best effort; overrides replace it when detection fails.
type SystemCollector struct {
	MemTypeOverride  string
	DiskTypeOverride string
	Mount            string
}

func (c *SystemCollector) mount() string {
	if c.Mount != "" {
		return c.Mount
	}
	return "/"
}

func (c *SystemCollector) Specs() (Specs, error) {
	specs := Specs{
		OS:           runtime.GOOS,
		Arch:         runtime.GOARCH,
		CPUThreads:   runtime.NumCPU(),
		AgentVersion: Version,
	}
	if infos, err := cpu.Info(); err == nil && len(infos) > 0 {
		specs.CPUModel = strings.TrimSpace(infos[0].ModelName)
	}
	if vm, err := mem.VirtualMemory(); err == nil {
		specs.MemBytes = int64(vm.Total)
	}
	if du, err := disk.Usage(c.mount()); err == nil {
		specs.DiskBytes = int64(du.Total)
	}
	specs.MemType = c.MemTypeOverride
	if specs.MemType == "" {
		specs.MemType = detectMemType()
	}
	specs.DiskType = c.DiskTypeOverride
	if specs.DiskType == "" {
		specs.DiskType = detectDiskType(c.mount())
	}
	return specs, nil
}

func (c *SystemCollector) Usage() (Usage, error) {
	var usage Usage
	if percents, err := cpu.Percent(0, false); err == nil && len(percents) > 0 {
		usage.CPUPercent = percents[0]
	}
	if vm, err := mem.VirtualMemory(); err == nil {
		usage.MemUsedBytes = int64(vm.Used)
	}
	if du, err := disk.Usage(c.mount()); err == nil {
		usage.DiskUsedBytes = int64(du.Used)
	}
	if usage.CPUPercent < 0 {
		usage.CPUPercent = 0
	}
	if usage.CPUPercent > 100 {
		usage.CPUPercent = 100
	}
	return usage, nil
}
