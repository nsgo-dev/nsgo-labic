// Package agent runs one ephemeral GitHub Actions runner from an enrollment
// token. It enrolls once, configures the runner, reports the lifecycle, and
// exits after the job.
package agent

import (
	"context"
	"fmt"
	"log/slog"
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
}

type Runner interface {
	Configure(ctx context.Context, repositoryURL, registrationToken, labels string) error
	Run(ctx context.Context) error
}

type Agent struct {
	ControlPlane   ControlPlane
	Runner         Runner
	HeartbeatEvery time.Duration
	MachineIdle    time.Duration
	Log            *slog.Logger
}

func (a *Agent) logger() *slog.Logger {
	if a.Log != nil {
		return a.Log
	}
	return slog.Default()
}

// RunEnrollment runs one runner assignment and reports each transition.
func (a *Agent) RunEnrollment(ctx context.Context, enrollment Enrollment) error {
	return a.runJob(ctx, enrollment)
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
		case <-time.After(idle):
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
