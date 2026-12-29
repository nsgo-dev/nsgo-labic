package server

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// billingOS maps the agent runtime OS to the rate table key.
func billingOS(osName string) string {
	switch strings.ToLower(strings.TrimSpace(osName)) {
	case "darwin", "macos":
		return "macos"
	case "windows":
		return "windows"
	default:
		return "linux"
	}
}

func (s *Server) agentRate(agent store.Agent) int64 {
	rate, ok := s.cfg.RateForOS(billingOS(agent.OS))
	if !ok || rate <= 0 {
		return 1
	}
	return rate
}

// ceilMinutes rounds wall-clock time up to whole minutes with a one minute
// minimum.
func ceilMinutes(start, end time.Time) int64 {
	seconds := end.Sub(start).Seconds()
	if seconds <= 0 {
		return 1
	}
	minutes := int64(seconds) / 60
	if seconds > float64(minutes*60) {
		minutes++
	}
	if minutes < 1 {
		minutes = 1
	}
	return minutes
}

// settleJobBilling charges the repository owner when a terminal job ran on a
// platform-sourced agent. The store makes repeated calls for one job a no-op.
func (s *Server) settleJobBilling(ctx context.Context, job store.Job) error {
	if !job.State.Terminal() || job.State == store.JobCancelled || job.AgentID == nil {
		return nil
	}
	start := job.StartedAt
	if start == nil {
		start = job.AcceptedAt
	}
	if start == nil {
		return nil
	}
	agent, err := s.store.AgentRecord(ctx, *job.AgentID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		slog.Warn("load job agent for billing failed", "job", job.ID, "error", err)
		return err
	}
	if agent.Source != "platform" {
		return nil
	}
	end := s.now()
	if job.FinishedAt != nil {
		end = *job.FinishedAt
	}
	minutes := ceilMinutes(*start, end)
	rate := s.agentRate(agent)
	charged, err := s.store.ChargeJobUsage(ctx, job.ID, job.UserID, -(minutes * rate), minutes, rate, billingOS(agent.OS))
	if err != nil {
		slog.Error("charge job usage failed", "job", job.ID, "error", err)
		return err
	}
	if !charged {
		return nil
	}
	if err := s.store.AddAudit(ctx, job.UserID, "credits_charged", "job:"+strconv.FormatInt(job.ID, 10)); err != nil {
		slog.Warn("audit job charge failed", "job", job.ID, "error", err)
	}
	return nil
}
