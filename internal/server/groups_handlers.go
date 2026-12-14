package server

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

var groupNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,39}$`)

func (s *Server) handleCreateGroup(w http.ResponseWriter, r *http.Request) {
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
	if !groupNamePattern.MatchString(name) {
		s.fail(w, r, http.StatusBadRequest, "Group names use letters, digits, spaces, dots, dashes and underscores, up to 40 characters.")
		return
	}
	group, err := s.store.CreateAgentGroup(r.Context(), user.ID, name)
	if errors.Is(err, store.ErrConflict) {
		s.fail(w, r, http.StatusBadRequest, "A group with that name already exists.")
		return
	}
	if err != nil {
		slog.Error("create group failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not create the group.")
		return
	}
	if err := s.store.AddAudit(r.Context(), user.ID, "agent_group_created", fmt.Sprintf("group:%d", group.ID)); err != nil {
		slog.Warn("audit group creation failed", "error", err)
	}
	http.Redirect(w, r, "/dashboard", http.StatusFound)
}

func (s *Server) handleAssignMachineGroup(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	if !s.validCSRF(r) {
		s.fail(w, r, http.StatusForbidden, "The form expired. Reload the page.")
		return
	}
	machineID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || machineID <= 0 {
		s.fail(w, r, http.StatusBadRequest, "Unknown machine.")
		return
	}
	var groupID *int64
	if value := r.PostFormValue("group_id"); value != "" && value != "0" {
		parsed, err := strconv.ParseInt(value, 10, 64)
		if err != nil || parsed <= 0 {
			s.fail(w, r, http.StatusBadRequest, "Unknown group.")
			return
		}
		groupID = &parsed
	}
	if err := s.store.AssignMachineGroup(r.Context(), user.ID, machineID, groupID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.fail(w, r, http.StatusNotFound, "That machine or group is not yours.")
			return
		}
		slog.Error("assign group failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not move the machine.")
		return
	}
	action := "machine_group_cleared"
	if groupID != nil {
		action = "machine_group_assigned"
	}
	if err := s.store.AddAudit(r.Context(), user.ID, action, fmt.Sprintf("machine:%d", machineID)); err != nil {
		slog.Warn("audit group assignment failed", "error", err)
	}
	http.Redirect(w, r, "/dashboard", http.StatusFound)
}
