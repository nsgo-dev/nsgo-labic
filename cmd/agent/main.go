// Command agent enrolls a host once and serves runner capacity for pools.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/agent"
)

func main() {
	var (
		baseURL         = flag.String("url", "http://localhost:8080", "control plane URL")
		runnerDir       = flag.String("runner-dir", "", "directory with an unpacked actions runner")
		registerToken   = flag.String("register-token", "", "one-time token that enrolls this host")
		stateDir        = flag.String("state-dir", "", "directory that stores the host identity")
		metricsInterval = flag.Duration("metrics-interval", time.Minute, "host metric report interval")
		workDir         = flag.String("work", "_work", "runner work directory")
		name            = flag.String("name", "labic-runner", "runner name")
		heartbeat       = flag.Duration("heartbeat", 30*time.Second, "heartbeat interval")
		labels          = flag.String("labels", "", "comma separated runner labels this host serves")
		maxJobs         = flag.Int("max-jobs", 1, "concurrent runner jobs this host accepts")
	)
	flag.Parse()

	if *stateDir == "" {
		fmt.Fprintln(os.Stderr, "agent: --state-dir is required")
		os.Exit(2)
	}
	if *maxJobs <= 0 || *maxJobs > 64 {
		fmt.Fprintln(os.Stderr, "agent: --max-jobs must be between 1 and 64")
		os.Exit(2)
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	host := &agent.HostRunner{
		Client:         &agent.HostClient{BaseURL: *baseURL},
		StateDir:       *stateDir,
		RegisterToken:  *registerToken,
		MetricsEvery:   *metricsInterval,
		RunnerDir:      *runnerDir,
		WorkDir:        *workDir,
		RunnerName:     *name,
		HeartbeatEvery: *heartbeat,
		Out:            os.Stdout,
		Labels:         splitLabels(*labels),
		MaxJobs:        *maxJobs,
		Log:            logger,
	}
	if err := host.Run(ctx); err != nil {
		logger.Error("agent stopped", "error", err)
		os.Exit(1)
	}
}

func splitLabels(value string) []string {
	parts := []string{}
	for _, part := range strings.Split(value, ",") {
		if part = strings.TrimSpace(part); part != "" {
			parts = append(parts, part)
		}
	}
	return parts
}
