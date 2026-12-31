package server

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// buildBudget is what the operator wants to spend on build machines, as machine time. It is zero without a budget.
func (s *Server) buildBudget() store.MachineTime {
	b := s.cfg.Builds
	if b.MachineHourUSD <= 0 {
		return store.MachineTime{}
	}
	timeFor := func(usd float64) time.Duration {
		return time.Duration(min(usd/b.MachineHourUSD*float64(time.Hour), math.MaxInt64/2))
	}
	return store.MachineTime{Day: timeFor(b.DailyBudgetUSD), Month: timeFor(b.MonthlyBudgetUSD)}
}

// budgetFor is the budget that builds of the plan have to fit into. The machines of all builds use it up, but only free builds stop for it.
func (s *Server) budgetFor(plan plans.Plan) store.MachineTime {
	if plan.Paid() {
		return store.MachineTime{}
	}
	return s.buildBudget()
}

// budgetResumes returns when a build that does not fit into the budget beside used can fit again, or false when it fits.
func budgetResumes(budget, used store.MachineTime, maxMinutes int64, now time.Time) (time.Time, bool) {
	switch {
	case budget.Admits(used, maxMinutes, now):
		return time.Time{}, false
	case !(store.MachineTime{Month: budget.Month}).Admits(used, maxMinutes, now):
		return store.MonthStart(now).AddDate(0, 1, 0), true
	}
	year, month, day := now.UTC().Date()
	return time.Date(year, month, day+1, 0, 0, 0, 0, time.UTC), true
}

// freeBuildsPaused says when the plan's builds can start again if the budget is used up. Time that machines hold and may not need is no reason to refuse a build, which can wait for it.
func (s *Server) freeBuildsPaused(ctx context.Context, plan plans.Plan) (time.Time, bool, error) {
	budget := s.budgetFor(plan)
	if budget == (store.MachineTime{}) {
		return time.Time{}, false, nil
	}
	now := s.now()
	use, err := s.store.MachineUse(ctx, now)
	if err != nil {
		return time.Time{}, false, err
	}
	resumes, paused := budgetResumes(budget, use.Used, plan.MaxMinutes, now)
	return resumes, paused, nil
}

// budgetWait says why the budget holds a queued build back, as the end of a sentence. It is empty when the budget does not.
func (s *Server) budgetWait(ctx context.Context, build store.Build) (string, error) {
	if build.Status != store.BuildQueued || build.Pool != store.PoolPlatform || build.HostOS != store.OSLinux || s.buildBudget() == (store.MachineTime{}) {
		return "", nil
	}
	plan, err := s.workspacePlan(ctx, build.WorkspaceID)
	if err != nil {
		return "", err
	}
	now := s.now()
	use, err := s.store.MachineUse(ctx, now)
	if err != nil {
		return "", err
	}
	budget := s.budgetFor(plan)
	if resumes, usedUp := budgetResumes(budget, use.Used, build.MaxMinutes, now); usedUp {
		return fmt.Sprintf("the spending limit for free builds is reached until %s (UTC)", resumes.Format(time.DateOnly)), nil
	}
	// The build can start as soon as those machines end, so no day is promised.
	if _, waits := budgetResumes(budget, use.Reserved, build.MaxMinutes, now); waits {
		return "the builds that run now may need the rest of the spending limit for free builds", nil
	}
	return "", nil
}

// budgetLevels are what the maintenance loop said last about the budget, so that it says it once for each day or month.
type budgetLevels struct{ day, month string }

// watchBudget tells the operator when most of the budget is used, and when free builds stop.
func (s *Server) watchBudget(ctx context.Context, now time.Time) {
	budget := s.buildBudget()
	if budget == (store.MachineTime{}) {
		return
	}
	use, err := s.store.MachineUse(ctx, now)
	if err != nil {
		slog.ErrorContext(ctx, "load the use of build machines failed", "error", err)
		return
	}
	watch := func(last *string, period string, used, limit time.Duration, stopped bool) {
		if limit <= 0 {
			return
		}
		level := ""
		switch share := float64(used) / float64(limit); {
		case stopped:
			level = "stopped"
		case share >= 0.8:
			level = "high"
		}
		// Close to the end of a period a short build fits again, which is no news after free builds stopped.
		if said := period + " " + level; level != "" && said != *last && *last != period+" stopped" {
			*last = said
			attrs := []any{"period", period, "used_usd", s.machineUSD(used), "budget_usd", s.machineUSD(limit)}
			if stopped {
				slog.ErrorContext(ctx, "the build budget is used up, so free builds stopped", attrs...)
			} else {
				slog.WarnContext(ctx, "80 percent of the build budget is used", attrs...)
			}
		}
	}
	free := plans.All[0].MaxMinutes
	watch(&s.budgetSaid.day, now.UTC().Format("2006-01-02"), use.Used.Day, budget.Day, !(store.MachineTime{Day: budget.Day}).Admits(use.Used, free, now))
	watch(&s.budgetSaid.month, now.UTC().Format("2006-01"), use.Used.Month, budget.Month, !(store.MachineTime{Month: budget.Month}).Admits(use.Used, free, now))
}

func (s *Server) machineUSD(used time.Duration) string {
	return fmt.Sprintf("%.2f", used.Hours()*s.cfg.Builds.MachineHourUSD)
}
