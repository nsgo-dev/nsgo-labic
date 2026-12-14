// Package fleet derives capability labels from the inventory an agent
// reports. The same function feeds the dashboard and, later, scheduling.
package fleet

import (
	"strconv"
	"strings"
)

const gib = int64(1) << 30

// memoryBuckets are the standard memory sizes in GiB. An agent receives the
// largest bucket it can satisfy, so a machine labeled 16g always has at least
// 16 GiB.
var memoryBuckets = []int64{128, 64, 32, 16, 8, 4}

// OS maps a Go operating system name to the label shown in the dashboard.
func OS(goos string) string {
	if strings.EqualFold(goos, "darwin") {
		return "macos"
	}
	return strings.ToLower(strings.TrimSpace(goos))
}

// Arch maps a Go architecture name to a short label.
func Arch(goarch string) string {
	switch strings.ToLower(strings.TrimSpace(goarch)) {
	case "amd64", "386":
		return "x86"
	case "arm64", "arm":
		return "arm"
	default:
		return strings.ToLower(strings.TrimSpace(goarch))
	}
}

// MemoryBucket returns the largest standard bucket that fits in bytes, or an
// empty string when the machine is below the smallest bucket or the size is
// unknown.
func MemoryBucket(bytes int64) string {
	if bytes <= 0 {
		return ""
	}
	for _, size := range memoryBuckets {
		if bytes >= size*gib {
			return strconv.FormatInt(size, 10) + "g"
		}
	}
	return ""
}

// Labels returns every capability label the control plane derives for an
// agent. Order is stable so the dashboard and tests can compare it.
func Labels(goos, goarch string, memBytes int64) []string {
	out := make([]string, 0, 3)
	if os := OS(goos); os != "" {
		out = append(out, os)
	}
	if arch := Arch(goarch); arch != "" {
		out = append(out, arch)
	}
	if bucket := MemoryBucket(memBytes); bucket != "" {
		out = append(out, bucket)
	}
	return out
}
