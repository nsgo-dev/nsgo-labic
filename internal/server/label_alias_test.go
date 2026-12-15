package server

import (
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func TestLabelsMatchAgentMacOSAlias(t *testing.T) {
	agent := store.Agent{Labels: "labic-macos-arm64", OS: "darwin", Arch: "arm64"}
	for _, labels := range [][]string{
		{"self-hosted", "macos", "arm64", "labic-macos-arm64"},
		{"self-hosted", "darwin", "arm64", "labic-macos-arm64"},
	} {
		if !labelsMatchAgent(labels, agent) {
			t.Fatalf("labels %v did not match darwin agent", labels)
		}
	}
	if labelsMatchAgent([]string{"self-hosted", "linux", "arm64"}, agent) {
		t.Fatal("linux job matched darwin agent")
	}
	linux := store.Agent{Labels: "labic-linux-x64", OS: "linux", Arch: "amd64"}
	if !labelsMatchAgent([]string{"self-hosted", "linux", "x64"}, linux) {
		t.Fatal("linux labels did not match linux agent")
	}
	if labelsMatchAgent([]string{"self-hosted", "macos", "x64"}, linux) {
		t.Fatal("macos label matched linux agent")
	}
}
