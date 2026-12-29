// Command build-runner runs one hosted build and exits. The launcher starts it
// on a disposable machine.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/nsgo-dev/nsgo-labic/internal/buildrunner"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	work, err := os.MkdirTemp("", "labic-build-")
	if err != nil {
		slog.Error("create the work directory failed", "error", err)
		os.Exit(1)
	}
	runner := &buildrunner.Runner{
		URL:         os.Getenv("LABIC_URL"),
		LaunchToken: os.Getenv("LABIC_LAUNCH_TOKEN"),
		WorkDir:     filepath.Join(work, "build"),
		Command:     "nsgo",
		Go:          "go",
		Security:    "/usr/bin/security",
	}
	err = runner.Run(ctx)
	os.RemoveAll(work)
	if err != nil {
		slog.Error("build runner stopped", "error", err)
		os.Exit(1)
	}
}
