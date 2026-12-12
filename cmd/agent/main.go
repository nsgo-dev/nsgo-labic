// Command agent enrolls one self-hosted runner and runs a single job.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/agent"
)

func main() {
	var (
		baseURL   = flag.String("url", "http://localhost:8080", "control plane URL")
		token     = flag.String("token", "", "enrollment token")
		runnerDir = flag.String("runner-dir", "", "directory with an unpacked actions runner")
		workDir   = flag.String("work", "_work", "runner work directory")
		name      = flag.String("name", "labic-runner", "runner name")
		heartbeat = flag.Duration("heartbeat", 30*time.Second, "heartbeat interval")
	)
	flag.Parse()

	if *token == "" || *runnerDir == "" {
		fmt.Fprintln(os.Stderr, "agent: --token and --runner-dir are required")
		os.Exit(2)
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	runner := &agent.Agent{
		ControlPlane:   &agent.HTTPControlPlane{BaseURL: *baseURL},
		Runner:         &agent.ShellRunner{Dir: *runnerDir, WorkDir: *workDir, Name: *name, Out: os.Stdout},
		HeartbeatEvery: *heartbeat,
		Log:            logger,
	}
	if err := runner.Run(ctx, *token); err != nil {
		logger.Error("agent stopped", "error", err)
		os.Exit(1)
	}
}
