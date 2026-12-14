// Command agent enrolls one self-hosted runner and runs a single job.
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
		token           = flag.String("token", "", "one-off enrollment token")
		machineTok      = flag.String("machine-token", "", "machine token for long-running mode")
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

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	hostMode := *registerToken != "" || *stateDir != "" || (*runnerDir == "" && *token == "" && *machineTok == "")
	var err error
	if hostMode {
		if *token != "" || *machineTok != "" {
			fmt.Fprintln(os.Stderr, "agent: host mode takes --register-token, --state-dir and optional --runner-dir, not --token or --machine-token")
			os.Exit(2)
		}
		if *stateDir == "" {
			fmt.Fprintln(os.Stderr, "agent: host mode requires --state-dir")
			os.Exit(2)
		}
		if *maxJobs <= 0 || *maxJobs > 64 {
			fmt.Fprintln(os.Stderr, "agent: --max-jobs must be between 1 and 64")
			os.Exit(2)
		}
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
		err = host.Run(ctx)
	} else {
		if (*token == "") == (*machineTok == "") || *runnerDir == "" {
			fmt.Fprintln(os.Stderr, "agent: pass exactly one of --token or --machine-token, plus --runner-dir")
			os.Exit(2)
		}
		runner := &agent.Agent{
			ControlPlane:   &agent.HTTPControlPlane{BaseURL: *baseURL},
			Runner:         &agent.ShellRunner{Dir: *runnerDir, WorkDir: *workDir, Name: *name, Out: os.Stdout},
			HeartbeatEvery: *heartbeat,
			Log:            logger,
		}
		if *machineTok != "" {
			err = runner.RunMachine(ctx, *machineTok)
		} else {
			err = runner.Run(ctx, *token)
		}
	}
	if err != nil {
		logger.Error("agent stopped", "error", err)
		os.Exit(1)
	}
}

func splitLabels(value string) []string {
	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}
