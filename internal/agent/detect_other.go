//go:build !linux && !darwin

package agent

// Other platforms report no media type. Overrides still apply.
func detectMemType() string {
	return ""
}

func detectDiskType(string) string {
	return ""
}
