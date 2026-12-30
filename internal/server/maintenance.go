package server

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const defaultStaleJobAfter = 2 * time.Hour

func (s *Server) staleJobAfter() time.Duration {
	if s.cfg.StaleJobAfter > 0 {
		return s.cfg.StaleJobAfter
	}
	return defaultStaleJobAfter
}

// ReconcileStaleJobs fails jobs that never received a terminal webhook after
// the stale window and settles platform billing once for their elapsed time.
func (s *Server) ReconcileStaleJobs(ctx context.Context, now time.Time) (int, error) {
	jobs, err := s.store.StaleJobs(ctx, now.Add(-s.staleJobAfter()), 100)
	if err != nil {
		return 0, err
	}
	reconciled := 0
	for _, job := range jobs {
		if s.finishStaleJob(ctx, job, now) {
			reconciled++
		}
	}
	return reconciled, nil
}

func (s *Server) finishStaleJob(ctx context.Context, job store.Job, now time.Time) bool {
	updated, err := s.store.FinishJob(ctx, job.GitHubJobID, store.JobFailed, "stale", now)
	if errors.Is(err, store.ErrNotFound) {
		return false
	}
	if err != nil {
		slog.Warn("reconcile stale job failed", "job", job.ID, "error", err)
		return false
	}
	if err := s.store.AddAudit(ctx, updated.UserID, "job_reconciled", fmtJobSubject(updated.ID)); err != nil {
		slog.Warn("audit reconciled job failed", "job", job.ID, "error", err)
	}
	s.settleJobBilling(ctx, updated)
	return true
}

// RunMaintenance runs periodic reconciliation until the context ends. The first pass comes after one interval, when a new pod is reachable for the webhooks that it asks for.
func (s *Server) RunMaintenance(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// It only asks for events of jobs.
			if s.cfg.GitHub.WebhookSecret != "" && s.cfg.JobsEnabled {
				webhookCtx, cancelWebhooks := context.WithTimeout(ctx, 2*time.Minute)
				sent, err := s.RedeliverWebhooks(webhookCtx)
				cancelWebhooks()
				if err != nil {
					slog.Warn("maintenance webhook redelivery failed", "error", err)
				}
				if sent > 0 {
					slog.Info("asked github to send job events again", "count", sent)
				}
			}
			runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			reconciled, err := s.ReconcileStaleJobs(runCtx, s.now())
			cancel()
			if err != nil {
				slog.Warn("maintenance reconcile failed", "error", err)
			} else if reconciled > 0 {
				slog.Info("reconciled stale jobs", "count", reconciled)
			}
			checkCtx, cancelCheck := context.WithTimeout(ctx, 30*time.Second)
			unhealthy, err := s.CheckCloudHosts(checkCtx, s.now())
			cancelCheck()
			if err != nil {
				slog.Warn("maintenance cloud host check failed", "error", err)
			} else if unhealthy > 0 {
				slog.Info("marked unhealthy cloud hosts", "count", unhealthy)
			}
			if s.cfg.Builds.Enabled {
				buildCtx, cancelBuilds := context.WithTimeout(ctx, 5*time.Minute)
				if err := s.MaintainBuilds(buildCtx); err != nil {
					slog.Warn("maintenance builds failed", "error", err)
				}
				cancelBuilds()
				exitCtx, cancelExits := context.WithTimeout(ctx, 5*time.Minute)
				if err := s.MaintainExits(exitCtx); err != nil {
					slog.Warn("maintenance of deleted workspaces and accounts failed", "error", err)
				}
				cancelExits()
			}
		}
	}
}
