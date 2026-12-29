package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	maxWebhookBody = 1 << 20
	// A push lists its commits and an installation its repositories, so they can
	// be larger than other events.
	maxListBody = 8 << 20
)

type workflowJobEvent struct {
	Action      string `json:"action"`
	WorkflowJob struct {
		ID           int64    `json:"id"`
		RunID        int64    `json:"run_id"`
		Name         string   `json:"name"`
		Labels       []string `json:"labels"`
		Status       string   `json:"status"`
		Conclusion   string   `json:"conclusion"`
		RunnerID     int64    `json:"runner_id"`
		RunnerName   string   `json:"runner_name"`
		StartedAt    string   `json:"started_at"`
		CompletedAt  string   `json:"completed_at"`
		WorkflowName string   `json:"workflow_name"`
	} `json:"workflow_job"`
	Repository struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
		Private  bool   `json:"private"`
	} `json:"repository"`
	Installation struct {
		ID int64 `json:"id"`
	} `json:"installation"`
}

// validWebhookSignature checks the GitHub HMAC-SHA256 signature.
func validWebhookSignature(secret string, body []byte, header string) bool {
	const prefix = "sha256="
	if secret == "" || !strings.HasPrefix(header, prefix) {
		return false
	}
	sum := hmac.New(sha256.New, []byte(secret))
	sum.Write(body)
	expected := hex.EncodeToString(sum.Sum(nil))
	return hmac.Equal([]byte(expected), []byte(strings.TrimPrefix(header, prefix)))
}

func normalizeDispatchLabels(values []string) []string {
	out := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		label := labelValue(value)
		if label == "" || label == "unknown" || seen[label] {
			continue
		}
		seen[label] = true
		out = append(out, label)
	}
	return out
}

func hasLabel(labels []string, want string) bool {
	for _, label := range labels {
		if label == want {
			return true
		}
	}
	return false
}

func parseWebhookTime(value string) *time.Time {
	if value == "" {
		return nil
	}
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return nil
	}
	return &parsed
}

func (s *Server) handleGitHubWebhook(w http.ResponseWriter, r *http.Request) {
	if s.cfg.GitHub.WebhookSecret == "" {
		http.Error(w, "webhook is not configured", http.StatusServiceUnavailable)
		return
	}
	event, limit := r.Header.Get("X-GitHub-Event"), int64(maxWebhookBody)
	if event == "push" && s.cfg.Builds.Enabled || event == "installation" || event == "installation_repositories" {
		limit = maxListBody
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "webhook body is too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "could not read webhook body", http.StatusBadRequest)
		return
	}
	if !validWebhookSignature(s.cfg.GitHub.WebhookSecret, body, r.Header.Get("X-Hub-Signature-256")) {
		http.Error(w, "signature is not valid", http.StatusUnauthorized)
		return
	}
	delivery := r.Header.Get("X-GitHub-Delivery")
	if delivery == "" {
		http.Error(w, "delivery id is required", http.StatusBadRequest)
		return
	}
	inserted, err := s.store.InsertWebhookDelivery(r.Context(), delivery, event, s.now())
	if err != nil {
		slog.Error("record webhook delivery failed", "error", err)
		http.Error(w, "could not record webhook", http.StatusInternalServerError)
		return
	}
	if !inserted {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	s.pruneWebhookDeliveries(r.Context())
	switch event {
	case "push":
		if s.cfg.Builds.Enabled {
			s.handlePush(r.Context(), body)
		}
	case "installation", "installation_repositories", "repository":
		s.handleAccessChange(r.Context(), event, body)
	}
	if event != "workflow_job" {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	var payload workflowJobEvent
	if err := json.Unmarshal(body, &payload); err != nil {
		slog.Warn("ignored malformed workflow_job webhook", "error", err)
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if payload.WorkflowJob.ID == 0 || payload.Repository.FullName == "" {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	switch payload.Action {
	case "queued":
		s.handleQueuedWebhook(r.Context(), payload)
	case "in_progress", "completed":
		s.applyJobEvent(r.Context(), payload)
	}
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) handleQueuedWebhook(ctx context.Context, payload workflowJobEvent) {
	labels := normalizeDispatchLabels(payload.WorkflowJob.Labels)
	class, refused := s.jobClass(payload)
	if class == "" && !hasLabel(labels, "self-hosted") {
		if refused != "" {
			s.recordIgnoredJob(ctx, payload, refused)
		}
		return
	}
	repo, userID, err := s.store.RepositoryOwner(ctx, payload.Repository.FullName, payload.Installation.ID)
	if errors.Is(err, store.ErrNotFound) {
		s.recordIgnoredJob(ctx, payload, "repository is not connected")
		return
	}
	if err != nil {
		slog.Error("resolve webhook repository failed", "error", err)
		return
	}
	if !repo.Active {
		s.recordIgnoredJob(ctx, payload, "repository is not active")
		return
	}
	job, err := s.store.UpsertJob(ctx, store.Job{
		GitHubJobID:          payload.WorkflowJob.ID,
		RunID:                payload.WorkflowJob.RunID,
		UserID:               userID,
		RepositoryID:         repo.ID,
		InstallationGitHubID: payload.Installation.ID,
		WorkflowName:         payload.WorkflowJob.WorkflowName,
		JobName:              payload.WorkflowJob.Name,
		Labels:               strings.Join(labels, ","),
		RunnerClass:          class,
	}, s.now())
	if err != nil {
		slog.Error("store queued job failed", "error", err)
		return
	}
	if err := s.store.AddAudit(ctx, userID, "job_queued", fmtJobSubject(job.ID)); err != nil {
		slog.Warn("audit queued job failed", "error", err)
	}
	if class != "" {
		s.background(s.settleMachines)
		return
	}
	go s.scheduleUserJobs(userID)
}

func (s *Server) handleStartedWebhook(ctx context.Context, payload workflowJobEvent) {
	job, err := s.store.JobByGitHubID(ctx, payload.WorkflowJob.ID)
	if errors.Is(err, store.ErrNotFound) {
		return
	}
	if err != nil {
		slog.Error("load started job failed", "error", err)
		return
	}
	runnerName := strings.TrimSpace(payload.WorkflowJob.RunnerName)
	if job.AgentID == nil && runnerName != "" {
		if agentID, err := s.store.AgentIDByRunnerName(ctx, runnerName); err == nil {
			if agent, err := s.store.AgentRecord(ctx, agentID); err == nil &&
				(agent.UserID == job.UserID || agent.Source == "platform") {
				if err := s.store.SetJobAgent(ctx, job.ID, agentID); err != nil {
					slog.Warn("attach job agent failed", "error", err)
				}
			}
		}
	}
	started := s.now()
	if parsed := parseWebhookTime(payload.WorkflowJob.StartedAt); parsed != nil {
		started = *parsed
	}
	updated, err := s.store.StartJob(ctx, payload.WorkflowJob.ID, runnerName, started)
	if errors.Is(err, store.ErrNotFound) {
		return
	}
	if err != nil {
		slog.Error("start job failed", "error", err)
		return
	}
	if job.State != store.JobRunning {
		if err := s.store.AddAudit(ctx, updated.UserID, "job_started", fmtJobSubject(updated.ID)); err != nil {
			slog.Warn("audit started job failed", "error", err)
		}
	}
}

func (s *Server) handleCompletedWebhook(ctx context.Context, payload workflowJobEvent) {
	if _, err := s.store.JobByGitHubID(ctx, payload.WorkflowJob.ID); errors.Is(err, store.ErrNotFound) {
		return
	} else if err != nil {
		slog.Error("load completed job failed", "error", err)
		return
	}
	state, action := jobTerminalState(payload.WorkflowJob.Conclusion)
	finished := s.now()
	if parsed := parseWebhookTime(payload.WorkflowJob.CompletedAt); parsed != nil {
		finished = *parsed
	}
	updated, err := s.store.FinishJob(ctx, payload.WorkflowJob.ID, state, payload.WorkflowJob.Conclusion, finished)
	if errors.Is(err, store.ErrNotFound) {
		return
	}
	if err != nil {
		slog.Error("finish job failed", "error", err)
		return
	}
	if err := s.store.AddAudit(ctx, updated.UserID, action, fmtJobSubject(updated.ID)); err != nil {
		slog.Warn("audit finished job failed", "error", err)
	}
	s.settleJobBilling(ctx, updated)
	if updated.RunnerClass == "" {
		go s.scheduleUserJobs(updated.UserID)
	}
}

func jobTerminalState(conclusion string) (store.JobState, string) {
	switch strings.ToLower(conclusion) {
	case "success":
		return store.JobCompleted, "job_completed"
	case "cancelled":
		return store.JobCancelled, "job_cancelled"
	default:
		return store.JobFailed, "job_failed"
	}
}

func fmtJobSubject(id int64) string {
	return "job:" + strconv.FormatInt(id, 10)
}

// pruneWebhookDeliveries drops delivery ids older than the configured
// retention window. It runs opportunistically when a new delivery arrives.
func (s *Server) pruneWebhookDeliveries(ctx context.Context) {
	retention := s.cfg.WebhookRetention
	if retention <= 0 {
		retention = 30 * 24 * time.Hour
	}
	pruneCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	removed, err := s.store.PruneWebhookDeliveries(pruneCtx, s.now().Add(-retention))
	if err != nil {
		slog.Warn("prune webhook deliveries failed", "error", err)
		return
	}
	if removed > 0 {
		slog.Debug("pruned webhook deliveries", "removed", removed)
	}
}

// recordIgnoredJob stores a queued job that cannot run so the account owner
// sees a notice instead of the job disappearing.
func (s *Server) recordIgnoredJob(ctx context.Context, payload workflowJobEvent, reason string) {
	labels := normalizeDispatchLabels(payload.WorkflowJob.Labels)
	job := store.IgnoredJob{
		GitHubJobID:          payload.WorkflowJob.ID,
		InstallationGitHubID: payload.Installation.ID,
		Repository:           payload.Repository.FullName,
		JobName:              payload.WorkflowJob.Name,
		Labels:               strings.Join(labels, ","),
		Reason:               reason,
	}
	if owner, err := s.store.UserIDByInstallationGitHubID(ctx, payload.Installation.ID); err == nil {
		if s.mayNotice(ctx, owner, payload) {
			job.UserID = &owner
			if err := s.store.AddAudit(ctx, owner, "job_ignored", payload.Repository.FullName); err != nil {
				slog.Warn("audit ignored job failed", "error", err)
			}
		}
	} else {
		job.Reason = "installation is not connected"
	}
	if err := s.store.RecordIgnoredJob(ctx, job, s.now()); err != nil {
		slog.Warn("record ignored job failed", "job", payload.WorkflowJob.ID, "error", err)
	}
	if _, err := s.store.PruneIgnoredJobs(ctx, s.now().Add(-7*24*time.Hour)); err != nil {
		slog.Warn("prune ignored jobs failed", "error", err)
	}
}

// mayNotice reports whether the owner of an installation may see the name of a
// job's repository. The webhook also covers private repositories that only other
// members can read.
func (s *Server) mayNotice(ctx context.Context, ownerID int64, payload workflowJobEvent) bool {
	repo := payload.Repository
	if !repo.Private {
		return true
	}
	if _, err := s.store.RepositoryByGitHubID(ctx, ownerID, repo.ID); err == nil {
		return true
	}
	user, err := s.store.UserByID(ctx, ownerID)
	if err != nil {
		slog.Warn("load installation owner failed", "error", err)
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	allowed, err := s.github.CanRead(ctx, payload.Installation.ID, repo.ID, repo.FullName, githubclient.User{ID: user.GitHubID, Login: user.Login})
	if err != nil {
		slog.Warn("check ignored job access failed", "job", payload.WorkflowJob.ID, "error", err)
	}
	return allowed
}
