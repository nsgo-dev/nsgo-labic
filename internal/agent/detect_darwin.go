//go:build darwin

package agent

import (
	"os/exec"
	"strings"
)

// detectMemType has no unprivileged source on macOS, so it reports an empty
// value. Operators can pass the type on the command line.
func detectMemType() string {
	return ""
}

func detectDiskType(mount string) string {
	out, err := exec.Command("diskutil", "info", mount).Output()
	if err != nil {
		return ""
	}
	text := string(out)
	switch {
	case strings.Contains(text, "Solid State: Yes"):
		return "ssd"
	case strings.Contains(text, "Solid State: No"):
		return "hdd"
	case strings.Contains(text, "NVMe"):
		return "ssd"
	}
	return ""
}
