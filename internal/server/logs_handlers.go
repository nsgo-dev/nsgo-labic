package server

import (
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	maxLogLinesPerBatch = 64
	maxLogLineBytes     = 500
	maxLogBatchBytes    = 12 << 10
	maxJobLogLines      = 2000
	jobLogRetention     = 7 * 24 * time.Hour
	jobLogPollGrace     = 5 * time.Second
)

var (
	runnerLogFilePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	logSecretPatterns    = []struct {
		re   *regexp.Regexp
		repl string
	}{
		{regexp.MustCompile(`gh[pousr]_[A-Za-z0-9_]{20,}`), "[redacted]"},
		{regexp.MustCompile(`github_pat_[A-Za-z0-9_]{20,}`), "[redacted]"},
		{regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9._~+/=-]{10,}`), "Bearer [redacted]"},
		{regexp.MustCompile(`(?i)\b(token|password|secret|api[_-]?key)\s*[:=]\s*[^\s"']+`), "${1}=[redacted]"},
	}
)

// redactLogLine masks credential-shaped substrings before a line is stored or
// rendered.
func redactLogLine(line string) string {
	for _, pattern := range logSecretPatterns {
		line = pattern.re.ReplaceAllString(line, pattern.repl)
	}
	return line
}

func sanitizeLogLine(line string) string {
	line = strings.ReplaceAll(line, "\r", "")
	line = redactLogLine(line)
	if len(line) <= maxLogLineBytes {
		return line
	}
	cut := 0
	for index := range line {
		if index > maxLogLineBytes {
			break
		}
		cut = index
	}
	if cut == 0 {
		cut = maxLogLineBytes
	}
	for !utf8.ValidString(line[:cut]) && cut > 0 {
		cut--
	}
	return line[:cut] + "…"
}

type runnerLogsRequest struct {
	RunnerName  string   `json:"runner_name"`
	LogFile     string   `json:"log_file"`
	StartOffset int64    `json:"start_offset"`
	Lines       []string `json:"lines"`
}

func (s *Server) handleRunnerLogs(w http.ResponseWriter, r *http.Request) {
	agent, hash, ok := s.agentFromToken(w, r)
	if !ok {
		return
	}
	if ok, retry := s.logsLimiter.allow(hash); !ok {
		setRetryAfter(w, retry)
		writeJSONError(w, http.StatusTooManyRequests, "too many log batches")
		return
	}
	var req runnerLogsRequest
	if err := decodeAgentJSON(w, r, &req); err != nil {
		writeAgentDecodeError(w, err)
		return
	}
	if !runnerNamePattern.MatchString(req.RunnerName) {
		writeJSONError(w, http.StatusBadRequest, "runner name is not valid")
		return
	}
	if !runnerLogFilePattern.MatchString(req.LogFile) || strings.Contains(req.LogFile, "..") {
		writeJSONError(w, http.StatusBadRequest, "log file is not valid")
		return
	}
	if req.StartOffset < 0 || len(req.Lines) == 0 || len(req.Lines) > maxLogLinesPerBatch {
		writeJSONError(w, http.StatusBadRequest, "log batch is not valid")
		return
	}
	total := 0
	clean := make([]string, 0, len(req.Lines))
	for _, line := range req.Lines {
		if len(line) > maxLogBatchBytes {
			writeJSONError(w, http.StatusBadRequest, "log line is too long")
			return
		}
		total += len(line)
		clean = append(clean, sanitizeLogLine(line))
	}
	if total > maxLogBatchBytes {
		writeJSONError(w, http.StatusBadRequest, "log batch is too large")
		return
	}

	ctx, cancel := contextWithTimeout(r, 5*time.Second)
	defer cancel()
	if runnerAgentID, err := s.store.AgentIDByRunnerName(ctx, req.RunnerName); err == nil && runnerAgentID != agent.ID {
		writeJSONError(w, http.StatusForbidden, "runner belongs to another agent")
		return
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		slog.Error("load runner owner failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not load the runner")
		return
	}
	job, err := s.store.JobByRunnerName(ctx, req.RunnerName)
	if errors.Is(err, store.ErrNotFound) {
		job, err = s.store.LatestJobByRunnerName(ctx, agent.ID, req.RunnerName)
	}
	if errors.Is(err, store.ErrNotFound) {
		writeJSONError(w, http.StatusNotFound, "no job for this runner")
		return
	}
	if err != nil {
		slog.Error("load job for logs failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not load the job")
		return
	}
	if job.AgentID == nil || *job.AgentID != agent.ID {
		writeJSONError(w, http.StatusForbidden, "job belongs to another agent")
		return
	}
	now := s.now()
	if _, err := s.store.AppendJobLogs(ctx, job.ID, agent.ID, req.RunnerName, req.LogFile, req.StartOffset, clean, now); err != nil {
		slog.Error("append job logs failed", "job", job.ID, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not store the logs")
		return
	}
	if err := s.store.TrimJobLogs(ctx, job.ID, maxJobLogLines); err != nil {
		slog.Warn("trim job logs failed", "job", job.ID, "error", err)
	}
	if _, err := s.store.PruneJobLogs(ctx, now.Add(-jobLogRetention)); err != nil {
		slog.Warn("prune job logs failed", "error", err)
	}
	w.WriteHeader(http.StatusNoContent)
}

type jobLogJSON struct {
	ID   int64  `json:"id"`
	Text string `json:"text"`
}

func (s *Server) handleJobLogsAPI(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(r)
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "sign in required")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "unknown job")
		return
	}
	ctx, cancel := contextWithTimeout(r, 5*time.Second)
	defer cancel()
	job, err := s.store.JobByID(ctx, user.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSONError(w, http.StatusNotFound, "that job is not available")
		return
	}
	if err != nil {
		slog.Error("load job for logs failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not load the job")
		return
	}
	after := int64(0)
	if value := strings.TrimSpace(r.URL.Query().Get("after")); value != "" {
		if parsed, err := strconv.ParseInt(value, 10, 64); err == nil && parsed > 0 {
			after = parsed
		}
	}
	lines, err := s.store.JobLogsAfter(ctx, job.ID, after, 500)
	if err != nil {
		slog.Error("load job logs failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not load the logs")
		return
	}
	out := make([]jobLogJSON, 0, len(lines))
	for _, line := range lines {
		out = append(out, jobLogJSON{ID: line.ID, Text: line.Text})
	}
	done := job.State.Terminal() && len(lines) == 0
	if done && job.FinishedAt != nil && s.now().Sub(*job.FinishedAt) < jobLogPollGrace {
		done = false
	}
	writeJSON(w, http.StatusOK, map[string]any{"lines": out, "state": string(job.State), "done": done})
}
