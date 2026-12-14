//go:build linux

package agent

import (
	"os"
	"os/exec"
	"strings"
)

// detectMemType reads the DIMM type from dmidecode. It needs root, so an
// unprivileged agent reports an empty value instead of guessing.
func detectMemType() string {
	out, err := exec.Command("dmidecode", "-t", "memory").Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		value := strings.TrimSpace(strings.TrimPrefix(line, "Type:"))
		if value == line {
			continue
		}
		if strings.HasPrefix(value, "DDR") || strings.HasPrefix(value, "LPDDR") {
			return strings.ToLower(value)
		}
	}
	return ""
}

// detectDiskType reports whether the first fixed block device is solid state.
func detectDiskType(string) string {
	entries, err := os.ReadDir("/sys/block")
	if err != nil {
		return ""
	}
	var rotating bool
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, "loop") || strings.HasPrefix(name, "ram") {
			continue
		}
		if strings.HasPrefix(name, "nvme") {
			return "ssd"
		}
		body, err := os.ReadFile("/sys/block/" + name + "/queue/rotational")
		if err != nil {
			continue
		}
		if strings.TrimSpace(string(body)) == "0" {
			return "ssd"
		}
		rotating = true
	}
	if rotating {
		return "hdd"
	}
	return ""
}
