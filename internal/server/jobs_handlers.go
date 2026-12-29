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

type runnerPrepareRequest struct {
	Repository string   `json:"repository"`
	Labels     []string `json:"labels"`
}

type runnerPrepareResponse struct {
	Repository        string   `json:"repository"`
	RepositoryURL     string   `json:"repository_url"`
	Labels            []string `json:"labels"`
	RegistrationToken string   `json:"registration_token"`
	ExpiresAt         string   `json:"expires_at"`
}

type runnerEventRequest struct {
	RunnerName string   `json:"runner_name"`
	Repository string   `json:"repository"`
	Labels     []string `json:"labels"`
	Event      string   `json:"event"`
	Message    string   `json:"message"`
}

type runnerJobEventRequest struct {
	RunnerName string `json:"runner_name"`
	Event      string `json:"event"`
	Result     string `json:"result"`
	Message    string `json:"message"`
	OccurredAt string `json:"occurred_at"`
	EventKey   string `json:"event_key"`
}

func (s *Server) handleRunnerPrepare(w http.ResponseWriter, r *http.Request) {
	agent, _, ok := s.agentFromToken(w, r)
	if !ok {
		return
	}
	var req runnerPrepareRequest
	if err := decodeAgentJSON(w, r, &req); err != nil {
		writeAgentDecodeError(w, err)
		return
	}
	req.Repository = strings.TrimSpace(req.Repository)
	owner, name, split := strings.Cut(req.Repository, "/")
	if !split || owner == "" || name == "" {
		writeJSONError(w, http.StatusBadRequest, "repository must look like owner/name")
		return
	}
	labels := normalizeDispatchLabels(req.Labels)
	var repo store.Repository
	var installationID int64
	if agent.Source == "platform" {
		if !s.allocationFor(agent.ID, poolKey(req.Repository, labels)) {
			writeJSONError(w, http.StatusForbidden, "repository is not allocated to this agent")
			return
		}
		dispatchRepo, _, instID, err := s.store.RepositoryDispatch(r.Context(), req.Repository)
		if errors.Is(err, store.ErrNotFound) {
			writeJSONError(w, http.StatusForbidden, "repository is not authorized")
			return
		}
		if err != nil {
			slog.Error("load repository for runner failed", "error", err)
			writeJSONError(w, http.StatusInternalServerError, "could not load the repository")
			return
		}
		repo, installationID = dispatchRepo, instID
	} else {
		var err error
		repo, installationID, err = s.store.RepositoryForUser(r.Context(), agent.UserID, req.Repository)
		if errors.Is(err, store.ErrNotFound) {
			writeJSONError(w, http.StatusForbidden, "repository is not authorized")
			return
		}
		if err != nil {
			slog.Error("load repository for runner failed", "error", err)
			writeJSONError(w, http.StatusInternalServerError, "could not load the repository")
			return
		}
	}
	if !repo.Active {
		writeJSONError(w, http.StatusForbidden, "repository is not active")
		return
	}
	registrationToken, err := s.github.RegistrationToken(r.Context(), installationID, owner, name)
	if err != nil {
		slog.Warn("runner registration token failed", "error", err, "repository", repo.ID)
		writeJSONError(w, http.StatusBadGateway, "github did not issue a registration token")
		return
	}
	writeJSON(w, http.StatusOK, runnerPrepareResponse{
		Repository:        repo.FullName,
		RepositoryURL:     "https://github.com/" + repo.FullName,
		Labels:            labels,
		RegistrationToken: registrationToken,
		ExpiresAt:         s.now().Add(time.Hour).UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleRunnerEvent(w http.ResponseWriter, r *http.Request) {
	agent, _, ok := s.agentFromToken(w, r)
	if !ok {
		return
	}
	var req runnerEventRequest
	if err := decodeAgentJSON(w, r, &req); err != nil {
		writeAgentDecodeError(w, err)
		return
	}
	switch req.Event {
	case "started", "stopped", "configured", "failed":
	default:
		writeJSONError(w, http.StatusBadRequest, "unknown runner event")
		return
	}
	if !runnerNamePattern.MatchString(req.RunnerName) || len(req.Message) > 500 {
		writeJSONError(w, http.StatusBadRequest, "runner name or message is not valid")
		return
	}
	repository := strings.TrimSpace(req.Repository)
	if owner, name, split := strings.Cut(repository, "/"); !split || owner == "" || name == "" {
		writeJSONError(w, http.StatusBadRequest, "repository must look like owner/name")
		return
	}
	labels := normalizeDispatchLabels(req.Labels)
	if err := s.store.UpsertAgentRunner(r.Context(), agent.ID, req.RunnerName, repository,
		strings.Join(labels, ","), req.Event); err != nil {
		slog.Error("record runner event failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not record the runner event")
		return
	}
	eventUserID := agent.UserID
	if agent.Source == "platform" {
		if _, ownerID, _, err := s.store.RepositoryDispatch(r.Context(), repository); err == nil && ownerID > 0 {
			eventUserID = ownerID
		}
	}
	if err := s.store.RecordRunnerEvent(r.Context(), store.RunnerEvent{
		UserID:     eventUserID,
		AgentID:    agent.ID,
		RunnerName: req.RunnerName,
		Repository: repository,
		Labels:     strings.Join(labels, ","),
		Event:      req.Event,
		Message:    req.Message,
		OccurredAt: s.now(),
	}); err != nil {
		slog.Warn("record runner event log failed", "error", err)
	}
	if req.Event == "failed" {
		s.decrementAllocation(agent.ID, poolKey(repository, labels))
		go s.scheduleUserJobs(eventUserID)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRunnerJobEvent(w http.ResponseWriter, r *http.Request) {
	agent, _, ok := s.agentFromToken(w, r)
	if !ok {
		return
	}
	var req runnerJobEventRequest
	if err := decodeAgentJSON(w, r, &req); err != nil {
		writeAgentDecodeError(w, err)
		return
	}
	if req.Event != "started" && req.Event != "finished" {
		writeJSONError(w, http.StatusBadRequest, "unknown job event")
		return
	}
	if req.EventKey == "" || len(req.EventKey) > 128 || len(req.Message) > 500 || len(req.Result) > 64 {
		writeJSONError(w, http.StatusBadRequest, "event_key is required")
		return
	}
	runnerAgentID, err := s.store.AgentIDByRunnerName(r.Context(), req.RunnerName)
	if errors.Is(err, store.ErrNotFound) || (err == nil && runnerAgentID != agent.ID) {
		writeJSONError(w, http.StatusForbidden, "runner belongs to another agent")
		return
	}
	if err != nil {
		slog.Error("load runner owner failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not load the runner")
		return
	}
	job, err := s.store.JobByRunnerName(r.Context(), req.RunnerName)
	if errors.Is(err, store.ErrNotFound) {
		writeJSONError(w, http.StatusNotFound, "no open job for this runner")
		return
	}
	if err != nil {
		slog.Error("load job for runner failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not load the job")
		return
	}
	if job.UserID != agent.UserID && agent.Source != "platform" {
		writeJSONError(w, http.StatusForbidden, "job belongs to another user")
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
		slog.Error("record runner job event failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not record the job event")
		return
	}
	if inserted && req.Event == "started" {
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
	ledgerPath := "/jobs/" + strconv.FormatInt(job.ID, 10)
	ledger, ledgerPager, err := pagedList(r, ledgerPath, "ledger_page", "", "Execution ledger pagination",
		func(limit, offset int) ([]store.JobLedgerEntry, int, error) {
			return s.store.JobLedgerPage(r.Context(), job.ID, limit, offset)
		})
	if err != nil {
		slog.Error("load job ledger failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not load the job ledger.")
		return
	}
	logs, err := s.store.JobLogTail(r.Context(), job.ID, 200)
	if err != nil {
		slog.Warn("load job logs failed", "job", job.ID, "error", err)
	}
	var logsAfter int64
	if len(logs) > 0 {
		logsAfter = logs[len(logs)-1].ID
	}
	var machine *runnerView
	if job.RunnerClass != "" && job.RunnerName != "" {
		if found, err := s.store.MachineByName(r.Context(), job.RunnerName); err == nil && found.UserID == user.ID {
			view := machineView(found, s.now())
			machine = &view
		}
	}
	s.render(w, "job", pageData{
		Status:       http.StatusOK,
		User:         &user,
		ActiveNav:    "jobs",
		Job:          &job,
		JobMachine:   machine,
		JobLedger:    ledger,
		LedgerPager:  ledgerPager,
		JobLogs:      logs,
		JobLogsAfter: logsAfter,
		CSRF:         s.ensureCSRF(w, r),
	})
}
