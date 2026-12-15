package agent

import (
	"runtime"
	"testing"
)

func TestServesLabelsMacOSAlias(t *testing.T) {
	host := &HostRunner{Labels: []string{"labic-macos-arm64"}}
	if runtime.GOOS != "darwin" {
		return
	}
	for _, labels := range [][]string{
		{"self-hosted", "macos", "arm64", "labic-macos-arm64"},
		{"self-hosted", "darwin", "arm64", "labic-macos-arm64"},
	} {
		if !host.servesLabels(labels) {
			t.Fatalf("labels %v were not served on darwin", labels)
		}
	}
	if host.servesLabels([]string{"self-hosted", "linux", "arm64", "labic-macos-arm64"}) {
		t.Fatal("linux labels were served on darwin")
	}
}
