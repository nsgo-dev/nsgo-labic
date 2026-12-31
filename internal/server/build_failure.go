package server

import (
	"context"
	"log/slog"
	"regexp"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	// failureLines is how many lines show why a build failed, and failureTail how many of them follow the error.
	failureLines = 20
	failureTail  = 5
)

// errorLine matches what compilers, tests and nsgo print about an error.
var errorLine = regexp.MustCompile(`(?i)\b(error|fatal|panic|exception)\b|^\s*--- FAIL|\.\w+:\d+(:\d+)?: `)

// failurePart returns the first and the last line around the last error of a log, or its end when no line names one.
func failurePart(lines []store.BuildLogLine) (from, to int64) {
	end := len(lines)
	for i := len(lines) - 1; i >= 0; i-- {
		if errorLine.MatchString(lines[i].Text) {
			end = min(i+1+failureTail, len(lines))
			break
		}
	}
	return lines[max(end-failureLines, 0)].ID, lines[end-1].ID
}

// markFailure remembers which part of the log shows why a build fails. It keeps the ids alone, so the text is the masked one of the log and ends with it. It runs before the build ends, so nobody sees a failed build without it.
func (s *Server) markFailure(ctx context.Context, buildID int64) {
	lines, err := s.store.BuildLogsBefore(ctx, buildID, 0, maxAPILogLines)
	if err == nil && len(lines) > 0 {
		from, to := failurePart(lines)
		err = s.store.SetBuildFailure(ctx, buildID, from, to)
	}
	if err != nil {
		slog.ErrorContext(ctx, "mark the error of a build failed", "build", buildID, "error", err)
	}
}
