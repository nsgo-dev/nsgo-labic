package main

import (
	"context"

	"github.com/nsgo-dev/nsgo/core"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

// logFeed is the end of a build's log, which it follows while the build runs. Its lines stay in memory only.
type logFeed struct {
	owner
	h  *shell
	id string
	// size is how many lines the feed opens with. A short one keeps no more than that.
	size  int
	short bool
	// tail is the first request, which knows whether there is a log at all.
	tail   *remote[cloudapi.LogPage]
	lines  *core.Signal[[]cloudapi.LogLine]
	status *core.Signal[cloudapi.BuildStatus]
	done   *core.Signal[bool]
	lost   *core.Signal[bool]
	// refused is why the server ended the following of the log.
	refused *core.Signal[error]
	stop    context.CancelFunc
}

func newLogFeed(cx *core.Scope, h *shell, id string, size int) *logFeed {
	return &logFeed{owner: ownerOf(cx), h: h, id: id, size: size, tail: newRemote[cloudapi.LogPage](cx, h.a, h.s),
		lines:  core.NewSignalFunc(cx, []cloudapi.LogLine(nil), func(_, _ []cloudapi.LogLine) bool { return false }),
		status: core.NewSignal(cx, cloudapi.BuildStatus("")), done: core.NewSignal(cx, false), lost: core.NewSignal(cx, false),
		refused: core.NewSignalFunc[error](cx, nil, func(_, _ error) bool { return false }), stop: func() {}}
}

// open loads the end of the log and follows it until halt. then, which may be nil, runs once the end is there.
func (f *logFeed) open(then func(cloudapi.LogPage)) {
	f.stop()
	ctx, stop := context.WithCancel(f.ctx)
	f.stop = stop
	f.tail.load(func(context.Context) (cloudapi.LogPage, error) {
		return f.h.s.client.Logs(ctx, f.id, cloudapi.LogQuery{Tail: f.size})
	}, func(l cloudapi.LogPage) {
		if ctx.Err() != nil {
			return
		}
		f.refused.Set(nil)
		f.lost.Set(false)
		f.lines.Set(l.Lines)
		f.status.Set(l.Status)
		f.done.Set(l.Done)
		if then != nil {
			then(l)
		}
		if !l.Done {
			f.follow(ctx, l.Next)
		}
	})
}

// broken is why the end of the log could not be loaded, unless it is loading again.
func (f *logFeed) broken() error {
	if l := f.tail.get(); !l.loading {
		return l.err
	}
	return nil
}

// halt ends the request of the feed. What it loaded stays.
func (f *logFeed) halt() { f.stop() }

func (f *logFeed) follow(ctx context.Context, after string) {
	post := func(fn func()) {
		f.cx.Post(func() {
			if ctx.Err() == nil {
				fn()
			}
		})
	}
	run(owner{cx: f.cx, ctx: ctx}, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, f.h.s.client.FollowLogs(ctx, f.id, after, func(l cloudapi.LogPage) {
			post(func() {
				f.lost.Set(false)
				f.status.Set(l.Status)
				f.done.Set(l.Done)
				if len(l.Lines) > 0 {
					f.lines.Update(func(lines []cloudapi.LogLine) []cloudapi.LogLine { return f.kept(append(lines, l.Lines...)) })
				}
			})
		}, func(error) { post(func() { f.lost.Set(true) }) })
	}, func(_ struct{}, err error) {
		if ctx.Err() == nil && !f.h.a.heard(f.h.s, err) && err != nil {
			f.refused.Set(err)
		}
	})
}

func (f *logFeed) kept(lines []cloudapi.LogLine) []cloudapi.LogLine {
	if !f.short || len(lines) <= f.size {
		return lines
	}
	return append([]cloudapi.LogLine(nil), lines[len(lines)-f.size:]...)
}
