package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

type runnerRemoveRequest struct {
	RunnerName string `json:"runner_name"`
	Repository string `json:"repository"`
	Reason     string `json:"reason"`
}

func truncateError(err error, limit int) string {
	if err == nil {
		return ""
	}
	text := err.Error()
	if len(text) <= limit {
		return text
	}
	return text[:limit]
}

// unregisterRunner removes one registration on GitHub and records the outcome
// so a failure stays visible and can be retried.
func (s *Server) unregisterRunner(ctx context.Context, agent store.Agent, row store.AgentRunner, reason string) error {
	owner, name, split := strings.Cut(row.Repository, "/")
	var err error
	if !split || owner == "" || name == "" {
		err = errors.New("runner repository is malformed")
	} else {
		var installationID int64
		if _, _, installationID, err = s.store.RepositoryDispatch(ctx, row.Repository); err == nil {
			err = s.github.RemoveRunner(ctx, installationID, owner, name, row.RunnerName)
		}
	}
	if err != nil {
		_ = s.store.SetAgentRunnerRemoval(ctx, agent.ID, row.RunnerName, "failed", truncateError(err, 300), s.now())
		_ = s.store.AddAudit(ctx, agent.UserID, "runner_unregister_failed", "runner:"+row.RunnerName)
		return err
	}
	_ = s.store.SetAgentRunnerRemoval(ctx, agent.ID, row.RunnerName, "removed", "", s.now())
	_ = s.store.AddAudit(ctx, agent.UserID, "runner_unregistered", "runner:"+row.RunnerName)
	if reason == "rebalance" {
		_ = s.store.AddAudit(ctx, agent.UserID, "runner_rebalanced", "runner:"+row.RunnerName)
	}
	return nil
}

func (s *Server) handleRunnerRemove(w http.ResponseWriter, r *http.Request) {
	agent, _, ok := s.agentFromToken(w, r)
	if !ok {
		return
	}
	var req runnerRemoveRequest
	if err := decodeAgentJSON(w, r, &req); err != nil {
		writeAgentDecodeError(w, err)
		return
	}
	req.RunnerName = strings.TrimSpace(req.RunnerName)
	req.Repository = strings.TrimSpace(req.Repository)
	if !runnerNamePattern.MatchString(req.RunnerName) {
		writeJSONError(w, http.StatusBadRequest, "runner name is not valid")
		return
	}
	if owner, name, split := strings.Cut(req.Repository, "/"); !split || owner == "" || name == "" {
		writeJSONError(w, http.StatusBadRequest, "repository must look like owner/name")
		return
	}
	switch req.Reason {
	case "", "revoke", "rebalance":
	default:
		writeJSONError(w, http.StatusBadRequest, "unknown removal reason")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	row, err := s.store.AgentRunner(ctx, agent.ID, req.RunnerName)
	if errors.Is(err, store.ErrNotFound) {
		if other, ownerErr := s.store.AgentIDByRunnerName(ctx, req.RunnerName); ownerErr == nil && other != agent.ID {
			writeJSONError(w, http.StatusForbidden, "runner belongs to another agent")
			return
		}
		writeJSONError(w, http.StatusNotFound, "runner is not recorded for this agent")
		return
	}
	if err != nil {
		slog.Error("load runner failed", "error", err, "agent", agent.ID)
		writeJSONError(w, http.StatusInternalServerError, "could not load the runner")
		return
	}
	if row.Repository != req.Repository {
		writeJSONError(w, http.StatusForbidden, "runner belongs to another repository")
		return
	}
	if err := s.unregisterRunner(ctx, agent, row, req.Reason); err != nil {
		slog.Warn("runner removal failed", "error", err, "runner", row.RunnerName)
		writeJSONError(w, http.StatusBadGateway, "github did not remove the runner")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRunnerCleanup(w http.ResponseWriter, r *http.Request) {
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
	if err != nil || id <= 0 {
		s.fail(w, r, http.StatusBadRequest, "Unknown agent.")
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	agent, err := s.store.AgentRecord(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) || (err == nil && agent.UserID != user.ID) {
		s.fail(w, r, http.StatusNotFound, "That agent does not exist.")
		return
	}
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "Could not load the agent.")
		return
	}
	row, err := s.store.AgentRunner(r.Context(), agent.ID, name)
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, http.StatusNotFound, "That runner does not exist.")
		return
	}
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "Could not load the runner.")
		return
	}
	if row.RemovalState != "removed" {
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		if err := s.unregisterRunner(ctx, agent, row, ""); err != nil {
			s.fail(w, r, http.StatusBadGateway, "GitHub did not remove the runner. Try again.")
			return
		}
	}
	http.Redirect(w, r, "/dashboard", http.StatusFound)
}
