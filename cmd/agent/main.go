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
		baseURL    = flag.String("url", "http://localhost:8080", "control plane URL")
		token      = flag.String("token", "", "one-off enrollment token")
		machineTok = flag.String("machine-token", "", "machine token for long-running mode")
		runnerDir  = flag.String("runner-dir", "", "directory with an unpacked actions runner")
		workDir    = flag.String("work", "_work", "runner work directory")
		name       = flag.String("name", "labic-runner", "runner name")
		heartbeat  = flag.Duration("heartbeat", 30*time.Second, "heartbeat interval")
		telemetry  = flag.Duration("telemetry", 60*time.Second, "usage report interval")
		memType    = flag.String("mem-type", "", "memory type override, for example ddr4")
		diskType   = flag.String("disk-type", "", "disk type override, for example ssd")
	)
	flag.Parse()

	if (*token == "") == (*machineTok == "") || *runnerDir == "" {
		fmt.Fprintln(os.Stderr, "agent: pass exactly one of --token or --machine-token, plus --runner-dir")
		os.Exit(2)
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	runner := &agent.Agent{
		ControlPlane:   &agent.HTTPControlPlane{BaseURL: *baseURL},
		Runner:         &agent.ShellRunner{Dir: *runnerDir, WorkDir: *workDir, Name: *name, Out: os.Stdout},
		Stats:          &agent.SystemCollector{MemTypeOverride: *memType, DiskTypeOverride: *diskType},
		HeartbeatEvery: *heartbeat,
		TelemetryEvery: *telemetry,
		Log:            logger,
	}
	var err error
	if *machineTok != "" {
		err = runner.RunMachine(ctx, *machineTok)
	} else {
		err = runner.Run(ctx, *token)
	}
	if err != nil {
		logger.Error("agent stopped", "error", err)
		os.Exit(1)
	}
}
