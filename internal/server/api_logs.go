package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	// maxAPILogLines is the most lines after a line or at the end of a log, and maxEarlierLines those before a line.
	maxAPILogLines  = 1000
	maxEarlierLines = 500
	// maxLogPageBytes keeps an answer below the 8 MiB that clients read. A character can take six bytes in JSON.
	maxLogPageBytes = 1 << 20
	// logPoll is how often a waiting request looks for a new line. It holds no connection of the database in between.
	logPoll = 500 * time.Millisecond
	// tokenLogWaits is how many log requests of one token may wait at a time, and maxLogWaits how many of all. Beyond the second, a request is answered at once.
	tokenLogWaits = 2
	maxLogWaits   = 200
)

func apiLogLine(line store.BuildLogLine) cloudapi.LogLine {
	return cloudapi.LogLine{ID: apiID(line.ID), Text: line.Text}
}

// logRequest is the part of a log that a client asks for.
type logRequest struct {
	after, before, tail int64
	wait                time.Duration
}

func readLogRequest(q url.Values) (logRequest, error) {
	numbers := [4]int64{}
	for i, name := range []string{"after", "before", "tail", "wait"} {
		value := q.Get(name)
		if value == "" {
			continue
		}
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil || n < 0 {
			return logRequest{}, refuseField(cloudapi.CodeInvalidField, name, "That is no part of a log.")
		}
		numbers[i] = n
	}
	wait := time.Duration(min(numbers[3], int64(cloudapi.LongestLogWait/time.Second))) * time.Second
	return logRequest{after: numbers[0], before: numbers[1], tail: numbers[2], wait: wait}, nil
}

// logWaits counts the log requests that wait.
type logWaits struct {
	mu      sync.Mutex
	byToken map[int64]int
	all     int
}

// enter reports whether a request may wait. leave is nil when it may not.
func (w *logWaits) enter(token int64) (leave func(), err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.byToken[token] >= tokenLogWaits {
		refused := refuse(cloudapi.CodeRateLimited, "Too many log requests of this sign-in wait.")
		refused.RetryAfter = time.Second
		return nil, refused
	}
	if w.all >= maxLogWaits {
		return nil, nil
	}
	if w.byToken == nil {
		w.byToken = map[int64]int{}
	}
	w.byToken[token]++
	w.all++
	return func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.all--
		if w.byToken[token]--; w.byToken[token] == 0 {
			delete(w.byToken, token)
		}
	}, nil
}

func (s *Server) apiBuildLog(r *http.Request, caller apiCaller) (any, error) {
	in, err := readLogRequest(r.URL.Query())
	if err != nil {
		return nil, err
	}
	ctx, id := r.Context(), r.PathValue("id")
	build, _, err := s.memberBuild(ctx, caller.user, id, store.RoleViewer)
	if err != nil {
		return nil, err
	}
	waited, err := s.awaitLog(ctx, caller, build, in)
	if err != nil {
		return nil, err
	}
	if waited {
		// The token, the membership and the build can have changed meanwhile.
		if caller, err = s.signedInCaller(r); err != nil {
			return nil, err
		}
		if build, _, err = s.memberBuild(ctx, caller.user, id, store.RoleViewer); err != nil {
			return nil, err
		}
	}
	return s.logPage(ctx, build, in)
}

// awaitLog waits until the log has a line after the one that the client knows, the build changes its state, the time is over or the server stops. It reports whether it waited.
func (s *Server) awaitLog(ctx context.Context, caller apiCaller, build store.Build, in logRequest) (bool, error) {
	if in.wait == 0 || build.Status.Terminal() {
		return false, nil
	}
	changed := func() (bool, error) {
		status, more, err := s.store.BuildLogState(ctx, build.ID, in.after)
		if errors.Is(err, store.ErrNotFound) {
			return true, nil
		}
		return more || status != build.Status, err
	}
	if now, err := changed(); now || err != nil {
		return now, err
	}
	leave, err := s.logWaits.enter(caller.token.ID)
	if leave == nil {
		return false, err
	}
	defer leave()
	deadline, poll := time.NewTimer(in.wait), time.NewTicker(logPoll)
	defer deadline.Stop()
	defer poll.Stop()
	for !s.stopping.Load() {
		select {
		case <-ctx.Done():
			return true, ctx.Err()
		case <-deadline.C:
			return true, nil
		case <-poll.C:
			if now, err := changed(); now || err != nil {
				return true, err
			}
		}
	}
	return true, nil
}

// logPage reads a part of a log. The build was loaded before, so the log of an ended one is complete.
func (s *Server) logPage(ctx context.Context, build store.Build, in logRequest) (cloudapi.LogPage, error) {
	var lines []store.BuildLogLine
	var err error
	next := int64(0)
	switch {
	case in.before > 0:
		lines, err = s.store.BuildLogsBefore(ctx, build.ID, in.before, maxEarlierLines)
		lines = lastLines(lines)
	case in.tail > 0:
		lines, err = s.store.BuildLogsBefore(ctx, build.ID, 0, int(min(in.tail, maxAPILogLines)))
		lines = lastLines(lines)
	default:
		next = in.after
		lines, err = s.store.BuildLogsAfter(ctx, build.ID, in.after, maxAPILogLines)
		lines = firstLines(lines)
	}
	page := cloudapi.LogPage{Lines: apiAll(lines, apiLogLine), Status: cloudapi.BuildStatus(build.Status)}
	if err != nil {
		return page, err
	}
	if len(lines) > 0 {
		next = lines[len(lines)-1].ID
	}
	page.Next = apiID(next)
	if build.Status.Terminal() {
		_, more, err := s.store.BuildLogState(ctx, build.ID, next)
		page.Done = !more
		return page, err
	}
	return page, nil
}

// firstLines returns the lines that fit into an answer, and at least one.
func firstLines(lines []store.BuildLogLine) []store.BuildLogLine {
	size := 0
	for i, line := range lines {
		if size += len(line.Text); size > maxLogPageBytes {
			return lines[:max(i, 1)]
		}
	}
	return lines
}

// lastLines is firstLines from the end.
func lastLines(lines []store.BuildLogLine) []store.BuildLogLine {
	size := 0
	for i := len(lines) - 1; i >= 0; i-- {
		if size += len(lines[i].Text); size > maxLogPageBytes {
			return lines[min(i+1, len(lines)-1):]
		}
	}
	return lines
}
