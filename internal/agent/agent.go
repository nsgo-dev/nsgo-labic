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
}

type Runner interface {
	Configure(ctx context.Context, repositoryURL, registrationToken, labels string) error
	Run(ctx context.Context) error
}

type Agent struct {
	ControlPlane   ControlPlane
	Runner         Runner
	HeartbeatEvery time.Duration
	Log            *slog.Logger
}

func (a *Agent) logger() *slog.Logger {
	if a.Log != nil {
		return a.Log
	}
	return slog.Default()
}

// Run enrolls the token, runs exactly one job, and reports each transition.
func (a *Agent) Run(ctx context.Context, token string) error {
	log := a.logger()
	interval := a.HeartbeatEvery
	if interval <= 0 {
		interval = 30 * time.Second
	}

	enrollment, err := a.ControlPlane.Enroll(ctx, token)
	if err != nil {
		return fmt.Errorf("enroll: %w", err)
	}
	log.Info("runner enrolled", "runner", enrollment.RunnerID, "repository", enrollment.Repository, "label", enrollment.Label)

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
	log.Info("runner finished", "runner", enrollment.RunnerID)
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
