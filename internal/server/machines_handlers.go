package server

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

var machineNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,39}$`)

const maxMachineLabels = 8

// parseLabels validates a comma-separated label list.
func parseLabels(value string) (string, bool) {
	parts := strings.Split(value, ",")
	if len(parts) == 0 || len(parts) > maxMachineLabels {
		return "", false
	}
	labels := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.ToLower(strings.TrimSpace(part))
		if !labelPattern.MatchString(part) {
			return "", false
		}
		labels = append(labels, part)
	}
	return strings.Join(labels, ","), true
}

func (s *Server) handleCreateMachine(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	if !s.validCSRF(r) {
		s.fail(w, r, http.StatusForbidden, "The form expired. Reload the page.")
		return
	}
	name := strings.TrimSpace(r.PostFormValue("name"))
	if !machineNamePattern.MatchString(name) {
		s.fail(w, r, http.StatusBadRequest, "Machine names use letters, digits, spaces, dots, dashes and underscores, up to 40 characters.")
		return
	}
	labels, ok := parseLabels(r.PostFormValue("labels"))
	if !ok {
		s.fail(w, r, http.StatusBadRequest, "Labels use lowercase letters, digits and hyphens, up to 39 characters each.")
		return
	}
	raw, err := randomToken()
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "Could not create the machine.")
		return
	}
	machine, err := s.store.CreateMachine(r.Context(), user.ID, name, labels, hashToken(raw), nil)
	if err != nil {
		slog.Error("create machine failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not create the machine.")
		return
	}
	if err := s.store.AddAudit(r.Context(), user.ID, "machine_created", fmt.Sprintf("machine:%d", machine.ID)); err != nil {
		slog.Warn("audit machine creation failed", "error", err)
	}
	command := fmt.Sprintf("labic-agent --url %s --machine-token %s --runner-dir ./actions-runner", s.cfg.BaseURL, raw)
	s.render(w, "machine", pageData{
		Status:         http.StatusOK,
		User:           &user,
		Machine:        &machine,
		MachineToken:   raw,
		MachineCommand: command,
		CSRF:           s.ensureCSRF(w, r),
	})
}

func (s *Server) handleRevokeMachine(w http.ResponseWriter, r *http.Request) {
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
		s.fail(w, r, http.StatusBadRequest, "Unknown machine.")
		return
	}
	machine, err := s.store.RevokeMachine(r.Context(), user.ID, id, s.now())
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, http.StatusNotFound, "That machine is already revoked.")
		return
	}
	if err != nil {
		slog.Error("revoke machine failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not revoke the machine.")
		return
	}
	if err := s.store.AddAudit(r.Context(), user.ID, "machine_revoked", fmt.Sprintf("machine:%d", machine.ID)); err != nil {
		slog.Warn("audit machine revoke failed", "error", err)
	}
	if machine.CloudAccountID != nil && machine.InstanceName != "" {
		if err := s.deleteInstance(r, user.ID, machine); err != nil {
			slog.Warn("delete instance failed", "error", err, "machine", machine.ID)
			_ = s.store.SetMachineCleanupFailed(r.Context(), machine.ID, true)
			_ = s.store.AddAudit(r.Context(), user.ID, "cloud_cleanup_failed", fmt.Sprintf("machine:%d", machine.ID))
		} else {
			_ = s.store.SetMachineCleanupFailed(r.Context(), machine.ID, false)
		}
	}
	http.Redirect(w, r, "/dashboard", http.StatusFound)
}

func (s *Server) machineFromToken(w http.ResponseWriter, r *http.Request) (store.Machine, string, bool) {
	ip := s.clientIP(r)
	if s.authFailures.blocked(ip) || s.globalFailures.blocked("global") {
		writeJSONError(w, http.StatusTooManyRequests, "too many failed attempts")
		return store.Machine{}, "", false
	}
	failed := func(message string) (store.Machine, string, bool) {
		s.authFailures.hit(ip)
		s.globalFailures.hit("global")
		writeJSONError(w, http.StatusUnauthorized, message)
		return store.Machine{}, "", false
	}
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if token == "" || token == r.Header.Get("Authorization") {
		return failed("machine token is required")
	}
	hash := hashToken(token)
	machine, err := s.store.MachineByTokenHash(r.Context(), hash)
	if errors.Is(err, store.ErrNotFound) {
		return failed("machine token is not valid")
	}
	if err != nil {
		slog.Error("load machine failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not load the machine")
		return store.Machine{}, "", false
	}
	return machine, hash, true
}

func (s *Server) handleMachineHeartbeat(w http.ResponseWriter, r *http.Request) {
	machine, hash, ok := s.machineFromToken(w, r)
	if !ok {
		return
	}
	if _, err := s.store.TouchMachine(r.Context(), machine.ID, hash, s.now()); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeJSONError(w, http.StatusUnauthorized, "machine token is not valid")
			return
		}
		slog.Error("machine heartbeat failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not record heartbeat")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleMachineClaim(w http.ResponseWriter, r *http.Request) {
	machine, hash, ok := s.machineFromToken(w, r)
	if !ok {
		return
	}
	now := s.now()
	if _, err := s.store.TouchMachine(r.Context(), machine.ID, hash, now); err != nil {
		writeJSONError(w, http.StatusUnauthorized, "machine token is not valid")
		return
	}
	agentToken, err := randomToken()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not claim a job")
		return
	}
	runner, claimed, err := s.store.ClaimRunner(r.Context(), machine.ID, hashToken(agentToken), now)
	if err != nil {
		slog.Error("claim runner failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not claim a job")
		return
	}
	if !claimed {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if runner.ComputeSource == "platform" {
		balance, err := s.store.Balance(r.Context(), runner.UserID)
		if err == nil && balance < runner.CreditsPerMinute {
			_ = s.store.ReleaseRunner(r.Context(), runner.ID, now)
			writeJSONError(w, http.StatusPaymentRequired, "insufficient credits")
			return
		}
	}

	owner, name, split := strings.Cut(runner.RepositoryFullName, "/")
	if !split {
		_ = s.store.ReleaseRunner(r.Context(), runner.ID, now)
		writeJSONError(w, http.StatusInternalServerError, "repository name is malformed")
		return
	}
	registrationToken, err := s.github.RegistrationToken(r.Context(), runner.InstallationGitHubID, owner, name)
	if err != nil {
		slog.Warn("registration token failed", "error", err, "runner", runner.ID)
		_ = s.store.ReleaseRunner(r.Context(), runner.ID, now)
		writeJSONError(w, http.StatusBadGateway, "github did not issue a registration token")
		return
	}
	if err := s.store.AddAudit(r.Context(), runner.UserID, "runner_enrolled", subjectFor(runner.ID)); err != nil {
		slog.Warn("audit claim failed", "error", err)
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
