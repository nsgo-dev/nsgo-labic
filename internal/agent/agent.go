// Package agent runs one ephemeral GitHub Actions runner from an enrollment
// token. It enrolls once, configures the runner, reports the lifecycle, and
// exits after the job.
package agent

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"time"
)

type Enrollment struct {
	RunnerID          int64  `json:"runner_id"`
	AgentToken        string `json:"agent_token"`
	RegistrationToken string `json:"registration_token"`
	Repository        string `json:"repository"`
	RepositoryURL     string `json:"repository_url"`
	Label             string `json:"label"`
	ExpiresAt         string `json:"expires_at"`
}

type ControlPlane interface {
	Enroll(ctx context.Context, token string) (Enrollment, error)
	Heartbeat(ctx context.Context, runnerID int64, agentToken, state string) error
	MachineHeartbeat(ctx context.Context, machineToken string) error
	ClaimJob(ctx context.Context, machineToken string) (Enrollment, bool, error)
	ReportSpecs(ctx context.Context, machineToken string, specs Specs) error
	ReportUsage(ctx context.Context, machineToken string, usage Usage) error
	Stream(ctx context.Context, machineToken string, onJob func()) error
}

type Runner interface {
	Configure(ctx context.Context, repositoryURL, registrationToken, labels string) error
	Run(ctx context.Context) error
}

type Agent struct {
	ControlPlane   ControlPlane
	Runner         Runner
	Stats          Collector
	HeartbeatEvery time.Duration
	MachineIdle    time.Duration
	TelemetryEvery time.Duration
	Log            *slog.Logger
}

func (a *Agent) logger() *slog.Logger {
	if a.Log != nil {
		return a.Log
	}
	return slog.Default()
}

// Run enrolls a one-off token, runs exactly one job, and reports each transition.
func (a *Agent) Run(ctx context.Context, token string) error {
	enrollment, err := a.ControlPlane.Enroll(ctx, token)
	if err != nil {
		return fmt.Errorf("enroll: %w", err)
	}
	a.logger().Info("runner enrolled", "runner", enrollment.RunnerID, "repository", enrollment.Repository, "label", enrollment.Label)
	return a.runJob(ctx, enrollment)
}

// RunMachine serves an authorized machine until the context ends. It claims
// pending runners one at a time and reports each lifecycle.
func (a *Agent) RunMachine(ctx context.Context, machineToken string) error {
	idle := a.MachineIdle
	if idle <= 0 {
		idle = 15 * time.Second
	}
	log := a.logger()
	jobs := make(chan struct{}, 1)
	go a.stream(ctx, machineToken, jobs)
	go a.reportSpecs(ctx, machineToken)
	go a.telemetry(ctx, machineToken)
	for {
		if ctx.Err() != nil {
			return nil
		}
		if err := a.ControlPlane.MachineHeartbeat(ctx, machineToken); err != nil && ctx.Err() == nil {
			log.Warn("machine heartbeat failed", "error", err)
		}
		enrollment, claimed, err := a.ControlPlane.ClaimJob(ctx, machineToken)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			log.Warn("claim failed", "error", err)
		} else if claimed {
			log.Info("runner claimed", "runner", enrollment.RunnerID, "repository", enrollment.Repository)
			if err := a.runJob(ctx, enrollment); err != nil {
				log.Error("job failed", "error", err, "runner", enrollment.RunnerID)
			}
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-jobs:
		case <-time.After(idle):
		}
	}
}

// stream keeps the WebSocket open. A dropped stream is retried with jittered
// exponential backoff, so a restart does not synchronise every agent.
func (a *Agent) stream(ctx context.Context, machineToken string, jobs chan<- struct{}) {
	log := a.logger()
	backoff := time.Second
	for ctx.Err() == nil {
		started := time.Now()
		err := a.ControlPlane.Stream(ctx, machineToken, func() {
			select {
			case jobs <- struct{}{}:
			default:
			}
		})
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > 10*time.Second {
			backoff = time.Second
		}
		log.Warn("stream closed", "error", err)
		delay := backoff + rand.N(500*time.Millisecond)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

// reportSpecs sends the inventory once. It retries only until the control
// plane accepts it, then stops for the life of this process.
func (a *Agent) reportSpecs(ctx context.Context, machineToken string) {
	if a.Stats == nil {
		return
	}
	log := a.logger()
	for ctx.Err() == nil {
		specs, err := a.Stats.Specs()
		if err == nil {
			err = a.ControlPlane.ReportSpecs(ctx, machineToken, specs)
		}
		if err == nil {
			log.Info("inventory reported", "arch", specs.Arch, "memory", specs.MemBytes)
			return
		}
		log.Warn("inventory report failed", "error", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}
	}
}

// telemetry reports one usage snapshot per interval.
func (a *Agent) telemetry(ctx context.Context, machineToken string) {
	if a.Stats == nil {
		return
	}
	interval := a.TelemetryEvery
	if interval <= 0 {
		interval = 60 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			usage, err := a.Stats.Usage()
			if err == nil {
				err = a.ControlPlane.ReportUsage(ctx, machineToken, usage)
			}
			if err != nil && ctx.Err() == nil {
				a.logger().Warn("usage report failed", "error", err)
			}
		}
	}
}

func (a *Agent) runJob(ctx context.Context, enrollment Enrollment) error {
	interval := a.HeartbeatEvery
	if interval <= 0 {
		interval = 30 * time.Second
	}
	if err := a.Runner.Configure(ctx, enrollment.RepositoryURL, enrollment.RegistrationToken, enrollment.Label); err != nil {
		a.report(enrollment, "failed")
		return fmt.Errorf("configure runner: %w", err)
	}
	a.report(enrollment, "running")

	beatCtx, stop := context.WithCancel(ctx)
	defer stop()
	go a.beat(beatCtx, enrollment, interval)

	runErr := a.Runner.Run(ctx)
	stop()
	if runErr != nil {
		a.report(enrollment, "failed")
		return fmt.Errorf("run job: %w", runErr)
	}
	a.report(enrollment, "completed")
	a.logger().Info("runner finished", "runner", enrollment.RunnerID)
	return nil
}

func (a *Agent) beat(ctx context.Context, enrollment Enrollment, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.report(enrollment, "running")
		}
	}
}

func (a *Agent) report(enrollment Enrollment, state string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := a.ControlPlane.Heartbeat(ctx, enrollment.RunnerID, enrollment.AgentToken, state); err != nil {
		a.logger().Warn("heartbeat failed", "state", state, "error", err)
	}
}
