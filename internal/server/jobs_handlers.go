package server

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

type jobPrepareResponse struct {
	JobID             int64    `json:"job_id"`
	GitHubJobID       int64    `json:"github_job_id"`
	Repository        string   `json:"repository"`
	RepositoryURL     string   `json:"repository_url"`
	Labels            []string `json:"labels"`
	RegistrationToken string   `json:"registration_token"`
	ExpiresAt         string   `json:"expires_at"`
}

type jobLedgerRequest struct {
	Event      string `json:"event"`
	RunnerName string `json:"runner_name"`
	Result     string `json:"result"`
	Message    string `json:"message"`
	OccurredAt string `json:"occurred_at"`
	EventKey   string `json:"event_key"`
}

func (s *Server) handleJobPrepare(w http.ResponseWriter, r *http.Request) {
	agent, _, ok := s.agentFromToken(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "unknown job")
		return
	}
	job, err := s.store.JobByID(r.Context(), agent.UserID, id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSONError(w, http.StatusNotFound, "job is not available")
		return
	}
	if err != nil {
		slog.Error("load job for prepare failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not load the job")
		return
	}
	if job.AgentID == nil || *job.AgentID != agent.ID {
		writeJSONError(w, http.StatusForbidden, "job is assigned to another agent")
		return
	}
	if job.State.Terminal() {
		writeJSONError(w, http.StatusConflict, "job is already finished")
		return
	}
	owner, name, split := strings.Cut(job.RepositoryFullName, "/")
	if !split {
		writeJSONError(w, http.StatusInternalServerError, "repository name is malformed")
		return
	}
	registrationToken, err := s.github.RegistrationToken(r.Context(), job.InstallationGitHubID, owner, name)
	if err != nil {
		slog.Warn("job registration token failed", "error", err, "job", job.ID)
		writeJSONError(w, http.StatusBadGateway, "github did not issue a registration token")
		return
	}
	writeJSON(w, http.StatusOK, jobPrepareResponse{
		JobID:             job.ID,
		GitHubJobID:       job.GitHubJobID,
		Repository:        job.RepositoryFullName,
		RepositoryURL:     "https://github.com/" + job.RepositoryFullName,
		Labels:            splitLabels(job.Labels),
		RegistrationToken: registrationToken,
		ExpiresAt:         s.now().Add(time.Hour).UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleJobLedgerEvent(w http.ResponseWriter, r *http.Request) {
	agent, _, ok := s.agentFromToken(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "unknown job")
		return
	}
	var req jobLedgerRequest
	if err := decodeAgentJSON(w, r, &req); err != nil {
		writeAgentDecodeError(w, err)
		return
	}
	switch req.Event {
	case "accepted", "prepared", "started", "finished", "failed":
	default:
		writeJSONError(w, http.StatusBadRequest, "unknown ledger event")
		return
	}
	if req.EventKey == "" || len(req.EventKey) > 128 {
		writeJSONError(w, http.StatusBadRequest, "event_key is required")
		return
	}
	if len(req.RunnerName) > 128 || len(req.Result) > 64 || len(req.Message) > 500 {
		writeJSONError(w, http.StatusBadRequest, "ledger text is too long")
		return
	}
	occurred := s.now()
	if req.OccurredAt != "" {
		parsed, err := time.Parse(time.RFC3339, req.OccurredAt)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "occurred_at must be RFC3339")
			return
		}
		occurred = parsed
	}
	job, err := s.store.JobByID(r.Context(), agent.UserID, id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSONError(w, http.StatusNotFound, "job is not available")
		return
	}
	if err != nil {
		slog.Error("load job for ledger failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not load the job")
		return
	}
	if job.AgentID == nil || *job.AgentID != agent.ID {
		writeJSONError(w, http.StatusForbidden, "job is assigned to another agent")
		return
	}
	inserted, err := s.store.AddJobLedger(r.Context(), store.JobLedgerEntry{
		JobID:      job.ID,
		AgentID:    agent.ID,
		Event:      req.Event,
		RunnerName: req.RunnerName,
		Result:     req.Result,
		Message:    req.Message,
		EventKey:   req.EventKey,
		OccurredAt: occurred,
	})
	if err != nil {
		slog.Error("record job ledger failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not record the ledger event")
		return
	}
	if !inserted {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if req.RunnerName != "" {
		if err := s.store.SetJobRunner(r.Context(), job.ID, req.RunnerName); err != nil {
			slog.Warn("record job runner failed", "error", err)
		}
	}
	if req.Event == "started" {
		if _, err := s.store.StartJob(r.Context(), job.GitHubJobID, req.RunnerName, occurred); err != nil &&
			!errors.Is(err, store.ErrNotFound) {
			slog.Warn("mark job running failed", "error", err)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleJobPage(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, "Unknown job.")
		return
	}
	job, err := s.store.JobByID(r.Context(), user.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, http.StatusNotFound, "That job is not available.")
		return
	}
	if err != nil {
		slog.Error("load job page failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not load the job.")
		return
	}
	ledger, err := s.store.JobLedger(r.Context(), job.ID)
	if err != nil {
		slog.Error("load job ledger failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not load the job ledger.")
		return
	}
	s.render(w, "job", pageData{
		Status:    http.StatusOK,
		User:      &user,
		Job:       &job,
		JobLedger: ledger,
		CSRF:      s.ensureCSRF(w, r),
	})
}
