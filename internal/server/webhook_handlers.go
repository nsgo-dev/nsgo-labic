package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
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
	// lateEventTime is how old a job is when its queued event is no longer taken at its word.
	lateEventTime = time.Minute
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
		CreatedAt    string   `json:"created_at"`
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
	if !slices.ContainsFunc(append([]string{s.cfg.GitHub.WebhookSecret}, s.cfg.GitHub.OldWebhookSecrets...), func(secret string) bool {
		return validWebhookSignature(secret, body, r.Header.Get("X-Hub-Signature-256"))
	}) {
		http.Error(w, "signature is not valid", http.StatusUnauthorized)
		return
	}
	delivery := r.Header.Get("X-GitHub-Delivery")
	if delivery == "" {
		http.Error(w, "delivery id is required", http.StatusBadRequest)
		return
	}
	if event == "workflow_job" && !s.cfg.JobsEnabled {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if event == "workflow_job" {
		if err := s.handleWorkflowJob(r.Context(), delivery, body); err != nil {
			slog.Error("apply workflow_job webhook failed", "delivery", delivery, "error", err)
			http.Error(w, "could not apply webhook", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if event == "push" && s.cfg.Builds.Enabled {
		if err := s.recordPush(r.Context(), delivery, body); err != nil {
			slog.Error("record push webhook failed", "delivery", delivery, "error", err)
			http.Error(w, "could not record webhook", http.StatusInternalServerError)
			return
		}
		s.pruneWebhookDeliveries(r.Context())
		w.WriteHeader(http.StatusAccepted)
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
	case "installation", "installation_repositories", "repository":
		s.handleAccessChange(r.Context(), event, body)
	}
	w.WriteHeader(http.StatusAccepted)
}

// handleWorkflowJob applies an event unless an earlier delivery did. It records the delivery last: after an error, or when the process ends halfway, the event must work when GitHub sends it again. All of it can run twice.
func (s *Server) handleWorkflowJob(ctx context.Context, delivery string, body []byte) error {
	seen, err := s.store.HasWebhookDelivery(ctx, delivery)
	if err != nil || seen {
		return err
	}
	var payload workflowJobEvent
	if err := json.Unmarshal(body, &payload); err != nil {
		slog.Warn("ignored malformed workflow_job webhook", "error", err)
	} else if payload.WorkflowJob.ID != 0 && payload.Repository.FullName != "" {
		switch payload.Action {
		case "queued":
			err = s.handleQueuedWebhook(ctx, payload)
		case "in_progress", "completed":
			err = s.applyJobEvent(ctx, payload)
		}
		if err != nil {
			return err
		}
	}
	if _, err := s.store.InsertWebhookDelivery(ctx, delivery, "workflow_job", s.now()); err != nil {
		return err
	}
	s.pruneWebhookDeliveries(ctx)
	return nil
}

// jobOf returns the record of a job that agents or on-demand machines can run. Without one it returns why the job is refused, or nothing when the job is not meant for them.
func (s *Server) jobOf(ctx context.Context, payload workflowJobEvent) (*store.Job, string, error) {
	labels := normalizeDispatchLabels(payload.WorkflowJob.Labels)
	class, refused := s.jobClass(payload)
	if class == "" && !hasLabel(labels, "self-hosted") {
		return nil, refused, nil
	}
	repo, userID, err := s.store.RepositoryOwner(ctx, payload.Repository.FullName, payload.Installation.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, "repository is not connected", nil
	}
	if err != nil {
		return nil, "", fmt.Errorf("resolve webhook repository: %w", err)
	}
	if !repo.Active {
		return nil, "repository is not active", nil
	}
	return &store.Job{
		GitHubJobID:          payload.WorkflowJob.ID,
		RunID:                payload.WorkflowJob.RunID,
		UserID:               userID,
		RepositoryID:         repo.ID,
		InstallationGitHubID: payload.Installation.ID,
		WorkflowName:         payload.WorkflowJob.WorkflowName,
		JobName:              payload.WorkflowJob.Name,
		Labels:               strings.Join(labels, ","),
		RunnerClass:          class,
	}, "", nil
}

func (s *Server) handleQueuedWebhook(ctx context.Context, payload workflowJobEvent) error {
	found, refused, err := s.jobOf(ctx, payload)
	if err != nil {
		return err
	}
	if found == nil {
		if refused != "" {
			s.recordIgnoredJob(ctx, payload, refused)
		}
		return nil
	}
	if created := parseWebhookTime(payload.WorkflowJob.CreatedAt); created != nil && s.now().Sub(*created) > lateEventTime {
		waits, err := s.jobStillWaits(ctx, &payload)
		if err != nil {
			return err
		}
		if !waits {
			return s.applyJobEvent(ctx, payload)
		}
	}
	job, err := s.store.UpsertJob(ctx, *found, s.now())
	if err != nil {
		return fmt.Errorf("store queued job: %w", err)
	}
	if err := s.store.AddAudit(ctx, job.UserID, "job_queued", fmtJobSubject(job.ID)); err != nil {
		slog.Warn("audit queued job failed", "error", err)
	}
	if job.RunnerClass != "" {
		s.background(s.settleMachines)
		return nil
	}
	go s.scheduleUserJobs(job.UserID)
	return nil
}

// jobStillWaits asks GitHub about a job whose queued event comes late, because it can have run elsewhere or been cancelled since. When it no longer waits, the payload becomes the event that is true now.
func (s *Server) jobStillWaits(ctx context.Context, payload *workflowJobEvent) (bool, error) {
	// GitHub waits ten seconds for the answer to the webhook.
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	owner, repo, _ := strings.Cut(payload.Repository.FullName, "/")
	found, err := s.github.WorkflowJob(ctx, payload.Installation.ID, owner, repo, payload.WorkflowJob.ID)
	if errors.Is(err, githubclient.ErrGone) {
		// Someone deleted the run, which GitHub only allows after its end.
		found, err = githubclient.WorkflowJob{Status: "completed", Conclusion: "cancelled"}, nil
	}
	if err != nil {
		return false, fmt.Errorf("check late job: %w", err)
	}
	return !payload.become(found), nil
}

// become turns the event into the one that GitHub sent, or will send, for what it knows about the job now. It returns false for a job that has not started.
func (event *workflowJobEvent) become(found githubclient.WorkflowJob) bool {
	if found.Status != "completed" && found.Status != "in_progress" {
		return false
	}
	event.Action = found.Status
	event.WorkflowJob.RunnerName, event.WorkflowJob.Conclusion = found.RunnerName, found.Conclusion
	event.WorkflowJob.StartedAt, event.WorkflowJob.CompletedAt = found.StartedAt, found.CompletedAt
	return true
}

func (s *Server) handleStartedWebhook(ctx context.Context, payload workflowJobEvent) error {
	job, err := s.store.JobByGitHubID(ctx, payload.WorkflowJob.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load started job: %w", err)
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
		return nil
	}
	if err != nil {
		return fmt.Errorf("start job: %w", err)
	}
	if job.State != store.JobRunning {
		if err := s.store.AddAudit(ctx, updated.UserID, "job_started", fmtJobSubject(updated.ID)); err != nil {
			slog.Warn("audit started job failed", "error", err)
		}
	}
	return nil
}

func (s *Server) handleCompletedWebhook(ctx context.Context, payload workflowJobEvent) error {
	if _, err := s.store.JobByGitHubID(ctx, payload.WorkflowJob.ID); errors.Is(err, store.ErrNotFound) {
		return nil
	} else if err != nil {
		return fmt.Errorf("load completed job: %w", err)
	}
	state, action := jobTerminalState(payload.WorkflowJob.Conclusion)
	finished := s.now()
	if parsed := parseWebhookTime(payload.WorkflowJob.CompletedAt); parsed != nil {
		finished = *parsed
	}
	updated, err := s.store.FinishJob(ctx, payload.WorkflowJob.ID, state, payload.WorkflowJob.Conclusion, finished)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("finish job: %w", err)
	}
	if err := s.store.AddAudit(ctx, updated.UserID, action, fmtJobSubject(updated.ID)); err != nil {
		slog.Warn("audit finished job failed", "error", err)
	}
	err = s.settleJobBilling(ctx, updated)
	if updated.RunnerClass == "" {
		go s.scheduleUserJobs(updated.UserID)
	}
	return err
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
	access, err := s.github.Access(ctx, payload.Installation.ID, repo.ID, repo.FullName, githubclient.User{ID: user.GitHubID, Login: user.Login})
	if err != nil {
		slog.Warn("check ignored job access failed", "job", payload.WorkflowJob.ID, "error", err)
	}
	return access >= githubclient.Read
}
