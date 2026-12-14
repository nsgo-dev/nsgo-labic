package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

var labelPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,38}$`)

const maxJSONBody = 8 << 10

func (s *Server) handleCreateRunner(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	if !s.validCSRF(r) {
		s.fail(w, r, http.StatusForbidden, "The form expired. Reload the page.")
		return
	}
	repoID, err := strconv.ParseInt(r.PostFormValue("repository_id"), 10, 64)
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, "Choose a repository.")
		return
	}
	label := strings.TrimSpace(r.PostFormValue("label"))
	if !labelPattern.MatchString(label) {
		s.fail(w, r, http.StatusBadRequest, "Labels use lowercase letters, digits and hyphens, up to 39 characters.")
		return
	}
	repo, err := s.store.RepositoryByGitHubID(r.Context(), user.ID, repoID)
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, http.StatusForbidden, "That repository is not authorized.")
		return
	}
	if err != nil {
		slog.Error("load repository failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not load the repository.")
		return
	}

	now := s.now()
	if err := s.store.ExpireRunners(r.Context(), now); err != nil {
		slog.Warn("expire runners failed", "error", err)
	}
	active, err := s.store.ActiveRunnerCount(r.Context(), user.ID)
	if err != nil {
		slog.Error("count runners failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not create the runner.")
		return
	}
	if active >= s.cfg.RunnerMaxActive {
		s.fail(w, r, http.StatusTooManyRequests,
			fmt.Sprintf("You already have %d open runners. Revoke one before creating another.", active))
		return
	}

	raw, err := randomToken()
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "Could not create the runner.")
		return
	}
	target := strings.TrimSpace(r.PostFormValue("machine_id"))
	if strings.HasPrefix(target, "agent:") {
		agentID, err := strconv.ParseInt(strings.TrimPrefix(target, "agent:"), 10, 64)
		if err != nil {
			s.fail(w, r, http.StatusBadRequest, "Choose a valid agent.")
			return
		}
		agent, err := s.store.AgentByID(r.Context(), user.ID, agentID)
		if errors.Is(err, store.ErrNotFound) {
			s.fail(w, r, http.StatusForbidden, "That agent is not authorized.")
			return
		}
		if err != nil {
			slog.Error("load agent failed", "error", err)
			s.fail(w, r, http.StatusInternalServerError, "Could not load the agent.")
			return
		}
		runner, err := s.store.CreateAgentRunner(r.Context(), user.ID, repo.ID, agent.ID, label, now.Add(s.cfg.RunnerTokenTTL))
		if err != nil {
			slog.Error("create agent runner failed", "error", err)
			s.fail(w, r, http.StatusInternalServerError, "Could not create the runner.")
			return
		}
		if err := s.store.AddAudit(r.Context(), user.ID, "runner_created", subjectFor(runner.ID)); err != nil {
			slog.Warn("audit runner creation failed", "error", err)
		}
		s.agents.wake(agent.ID)
		http.Redirect(w, r, "/dashboard", http.StatusFound)
		return
	}
	if strings.HasPrefix(target, "platform:") {
		s.createPlatformRunner(w, r, user, repo, strings.TrimPrefix(target, "platform:"), label)
		return
	}
	if strings.HasPrefix(target, "gcp:") {
		accountID, err := strconv.ParseInt(strings.TrimPrefix(target, "gcp:"), 10, 64)
		if err != nil {
			s.fail(w, r, http.StatusBadRequest, "Choose a valid cloud account.")
			return
		}
		s.provisionCloudMachine(w, r, user, repo, accountID, label)
		return
	}
	var machineID *int64
	if value := target; value != "" {
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			s.fail(w, r, http.StatusBadRequest, "Choose a valid machine.")
			return
		}
		machines, err := s.store.MachinesByUser(r.Context(), user.ID)
		if err != nil {
			s.fail(w, r, http.StatusInternalServerError, "Could not load your machines.")
			return
		}
		found := false
		for _, machine := range machines {
			if machine.ID == id && machine.IsOpen() {
				found = true
			}
		}
		if !found {
			s.fail(w, r, http.StatusForbidden, "That machine is not authorized.")
			return
		}
		machineID = &id
	}

	tokenHash := hashToken(raw)
	if machineID != nil {
		tokenHash = ""
	}
	runner, err := s.store.CreateRunner(r.Context(), user.ID, repo.ID, machineID, tokenHash, label, now.Add(s.cfg.RunnerTokenTTL), "user", "linux", 0)
	if err != nil {
		slog.Error("create runner failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not create the runner.")
		return
	}
	if err := s.store.AddAudit(r.Context(), user.ID, "runner_created", subjectFor(runner.ID)); err != nil {
		slog.Warn("audit runner creation failed", "error", err)
	}
	if machineID != nil {
		http.Redirect(w, r, "/dashboard", http.StatusFound)
		return
	}

	command := fmt.Sprintf("labic-agent --url %s --token %s --runner-dir ./actions-runner", s.cfg.BaseURL, raw)
	s.render(w, "runner", pageData{
		Status:       http.StatusOK,
		User:         &user,
		Runner:       &runner,
		Token:        raw,
		AgentCommand: command,
		MaxActive:    s.cfg.RunnerMaxActive,
		CSRF:         s.ensureCSRF(w, r),
	})
}

func (s *Server) handleRevokeRunner(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	if !s.validCSRF(r) {
		s.fail(w, r, http.StatusForbidden, "The form expired. Reload the page.")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, "Unknown runner.")
		return
	}
	runner, err := s.store.RevokeRunner(r.Context(), user.ID, id, s.now())
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, http.StatusNotFound, "That runner is not open.")
		return
	}
	if err != nil {
		slog.Error("revoke runner failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not revoke the runner.")
		return
	}
	if err := s.store.AddAudit(r.Context(), user.ID, "runner_revoked", subjectFor(runner.ID)); err != nil {
		slog.Warn("audit runner revoke failed", "error", err)
	}
	if runner.AgentID != nil {
		s.agents.wake(*runner.AgentID)
	}
	http.Redirect(w, r, "/dashboard", http.StatusFound)
}

type enrollRequest struct {
	Token string `json:"token"`
}

type enrollResponse struct {
	RunnerID          int64  `json:"runner_id"`
	AgentToken        string `json:"agent_token"`
	RegistrationToken string `json:"registration_token"`
	Repository        string `json:"repository"`
	RepositoryURL     string `json:"repository_url"`
	Label             string `json:"label"`
	ExpiresAt         string `json:"expires_at"`
}

func (s *Server) handleEnroll(w http.ResponseWriter, r *http.Request) {
	var req enrollRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxJSONBody)).Decode(&req); err != nil || req.Token == "" {
		writeJSONError(w, http.StatusBadRequest, "token is required")
		return
	}
	agentToken, err := randomToken()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not start enrollment")
		return
	}
	runner, err := s.store.EnrollRunner(r.Context(), hashToken(req.Token), hashToken(agentToken), s.now())
	if errors.Is(err, store.ErrNotFound) {
		s.rejectEnrollment(w, r, req.Token)
		return
	}
	if err != nil {
		slog.Error("enroll failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not enroll")
		return
	}

	owner, name, ok := strings.Cut(runner.RepositoryFullName, "/")
	if !ok {
		_ = s.store.ReleaseRunner(r.Context(), runner.ID, s.now())
		writeJSONError(w, http.StatusInternalServerError, "repository name is malformed")
		return
	}
	registrationToken, err := s.github.RegistrationToken(r.Context(), runner.InstallationGitHubID, owner, name)
	if err != nil {
		slog.Warn("registration token failed", "error", err, "runner", runner.ID)
		_ = s.store.ReleaseRunner(r.Context(), runner.ID, s.now())
		writeJSONError(w, http.StatusBadGateway, "github did not issue a registration token")
		return
	}
	if err := s.store.AddAudit(r.Context(), runner.UserID, "runner_enrolled", subjectFor(runner.ID)); err != nil {
		slog.Warn("audit enrollment failed", "error", err)
	}

	writeJSON(w, http.StatusOK, enrollResponse{
		RunnerID:          runner.ID,
		AgentToken:        agentToken,
		RegistrationToken: registrationToken,
		Repository:        runner.RepositoryFullName,
		RepositoryURL:     "https://github.com/" + runner.RepositoryFullName,
		Label:             runner.Label,
		ExpiresAt:         runner.ExpiresAt.UTC().Format(time.RFC3339),
	})
}

// rejectEnrollment separates a used or unknown token (401) from an expired one (410).
func (s *Server) rejectEnrollment(w http.ResponseWriter, r *http.Request, token string) {
	runner, err := s.store.RunnerByTokenHash(r.Context(), hashToken(token))
	if err != nil {
		writeJSONError(w, http.StatusUnauthorized, "token is not valid")
		return
	}
	if runner.State == store.RunnerExpired {
		writeJSONError(w, http.StatusGone, "token expired")
		return
	}
	if runner.State == store.RunnerPending && !runner.ExpiresAt.After(s.now()) {
		writeJSONError(w, http.StatusGone, "token expired")
		return
	}
	writeJSONError(w, http.StatusUnauthorized, "token was already used")
}

type heartbeatRequest struct {
	State string `json:"state"`
}

func (s *Server) handleHeartbeat(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if token == "" || token == r.Header.Get("Authorization") {
		writeJSONError(w, http.StatusUnauthorized, "agent token is required")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "unknown runner")
		return
	}
	var req heartbeatRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxJSONBody)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid body")
		return
	}
	next := store.RunnerState(req.State)
	switch next {
	case store.RunnerRunning, store.RunnerCompleted, store.RunnerFailed:
	default:
		writeJSONError(w, http.StatusBadRequest, "unknown state")
		return
	}
	runner, changed, err := s.store.Heartbeat(r.Context(), id, hashToken(token), next, s.now())
	if errors.Is(err, store.ErrNotFound) {
		writeJSONError(w, http.StatusUnauthorized, "runner or token is not valid")
		return
	}
	if err != nil {
		slog.Error("heartbeat failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not record heartbeat")
		return
	}
	if changed && runner.ComputeSource == "platform" && (next == store.RunnerCompleted || next == store.RunnerFailed) {
		s.chargeRunner(r, runner)
	}
	if changed {
		action := map[store.RunnerState]string{
			store.RunnerRunning:   "runner_started",
			store.RunnerCompleted: "runner_completed",
			store.RunnerFailed:    "runner_failed",
		}[next]
		if err := s.store.AddAudit(r.Context(), runner.UserID, action, subjectFor(runner.ID)); err != nil {
			slog.Warn("audit heartbeat failed", "error", err)
		}
	}
	if changed && runner.AgentID != nil && (next == store.RunnerCompleted || next == store.RunnerFailed) {
		s.agents.wake(*runner.AgentID)
	}
	w.WriteHeader(http.StatusNoContent)
}

func subjectFor(id int64) string {
	return fmt.Sprintf("runner:%d", id)
}
