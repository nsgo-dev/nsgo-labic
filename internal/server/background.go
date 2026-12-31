package server

import (
	"context"
	"log/slog"
	"runtime/debug"
	"time"
)

// guard runs work and survives a panic in it, which would end the whole process in a goroutine of its own.
func (s *Server) guard(name string, work func()) {
	defer func() {
		if cause := recover(); cause != nil {
			s.metrics.panics.WithLabelValues(name).Inc()
			slog.Error("background work panicked", "work", name, "panic", cause, "stack", string(debug.Stack()))
		}
	}()
	work()
}

// inGoroutine runs work that outlives the request or the pass that asks for it. A shutdown waits for it.
func (s *Server) inGoroutine(work func()) {
	s.working.Add(1)
	go func() {
		defer s.working.Add(-1)
		s.guard("background", work)
	}()
}

// pass is one of the jobs that a loop repeats.
type pass struct {
	name string
	// every is the pause between two runs, and limit the time that one of them may take.
	every, limit time.Duration
	run          func(context.Context) error
	// now runs it at the start as well, instead of after the first pause.
	now bool
}

// repeat runs a pass until the context ends. Every pass has a loop of its own, so a slow one delays no other.
func (s *Server) repeat(ctx context.Context, p pass) {
	ticker := time.NewTicker(p.every)
	defer ticker.Stop()
	if p.now {
		s.runPass(ctx, p)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.runPass(ctx, p)
		}
	}
}

// runPass runs a pass of the builds once. A shutdown waits for it.
func (s *Server) runPass(ctx context.Context, p pass) {
	s.working.Add(1)
	defer s.working.Add(-1)
	ctx, cancel := context.WithTimeout(ctx, p.limit)
	defer cancel()
	failed := true
	defer func() { s.metrics.ranPass(p.name, failed, s.now()) }()
	s.guard(p.name, func() {
		err := p.run(ctx)
		failed = err != nil
		if failed {
			slog.Warn("maintenance builds failed", "pass", p.name, "error", err)
		}
	})
}
