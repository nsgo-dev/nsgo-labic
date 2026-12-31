package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/gcp"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// cloudHostStartupScript runs the platform installer on a new VM. The image
// keeps the pre-baked actions runner at /opt/actions-runner.
func (s *Server) cloudHostStartupScript(enrollToken, labels string, maxJobs int) string {
	return fmt.Sprintf("#!/bin/sh\nset -eu\ncurl -fsSL %q | sh -s -- --url %q --token %q --labels %q --max-jobs %d --runner-dir /opt/actions-runner\n",
		s.cfg.BaseURL+"/install.sh", s.cfg.BaseURL, enrollToken, labels, maxJobs)
}

func (s *Server) handleProvisionCloudHost(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	if !s.validCSRF(r) {
		s.fail(w, r, http.StatusForbidden, "The form expired. Reload the page.")
		return
	}
	accountID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || accountID <= 0 {
		s.fail(w, r, http.StatusBadRequest, "Unknown cloud account.")
		return
	}
	form := cloudView{}.HostForm(accountID)
	rawLabels := strings.TrimSpace(r.PostFormValue("labels"))
	if rawLabels == "" {
		rawLabels = "labic-linux-x64"
	}
	normalized := normalizeDispatchLabels(strings.Split(rawLabels, ","))
	if len(normalized) == 0 || len(normalized) > 8 {
		s.refuseCloud(w, r, user, 0, form, http.StatusBadRequest, "labels", "Enter 1 to 8 labels of letters, digits and dashes, with commas between them.")
		return
	}
	for _, label := range normalized {
		if !labelPattern.MatchString(label) {
			s.refuseCloud(w, r, user, 0, form, http.StatusBadRequest, "labels", "Enter 1 to 8 labels of letters, digits and dashes, with commas between them.")
			return
		}
	}
	labels := strings.Join(normalized, ",")
	maxJobs := 1
	if value := strings.TrimSpace(r.PostFormValue("max_jobs")); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 1 || parsed > 64 {
			s.refuseCloud(w, r, user, 0, form, http.StatusBadRequest, "max_jobs", "Enter a number from 1 to 64.")
			return
		}
		maxJobs = parsed
	}
	account, ciphertext, err := s.store.CloudAccountCredentials(r.Context(), user.ID, accountID)
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, http.StatusForbidden, "That cloud account is not authorized.")
		return
	}
	if err != nil {
		slog.Error("load cloud account failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not load the cloud account.")
		return
	}
	credentials, err := s.box.Open(ciphertext)
	if err != nil {
		slog.Error("decrypt cloud credentials failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not read the cloud credentials.")
		return
	}
	instanceName := "labic-" + randomSuffix(6)
	placeholder, err := s.store.CreateCloudAgentPlaceholder(r.Context(), user.ID, account.ID, instanceName, labels, maxJobs)
	if err != nil {
		slog.Error("create cloud agent placeholder failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not create the cloud host.")
		return
	}
	rawToken, err := randomToken()
	if err != nil {
		_, _ = s.store.RevokeAgent(r.Context(), user.ID, placeholder.ID, s.now())
		s.fail(w, r, http.StatusInternalServerError, "Could not create the cloud host.")
		return
	}
	ttl := s.cfg.Agents.EnrollTTL
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	if _, err := s.store.CreateCloudEnrollToken(r.Context(), user.ID, account.ID, instanceName, hashToken(rawToken), s.now().Add(ttl)); err != nil {
		slog.Error("create cloud enroll token failed", "error", err)
		_, _ = s.store.RevokeAgent(r.Context(), user.ID, placeholder.ID, s.now())
		s.fail(w, r, http.StatusInternalServerError, "Could not create the cloud host.")
		return
	}
	metadata := map[string]string{
		"labic-url":          s.cfg.BaseURL,
		"labic-enroll-token": rawToken,
		"labic-labels":       labels,
		"labic-max-jobs":     strconv.Itoa(maxJobs),
		"startup-script":     s.cloudHostStartupScript(rawToken, labels, maxJobs),
	}
	_, err = s.gcp.CreateInstance(r.Context(), credentials, gcp.Spec{
		Project:     account.Project,
		Zone:        account.Zone,
		MachineType: account.MachineType,
		Image:       account.Image,
		Name:        instanceName,
		Metadata:    metadata,
		Labels:      map[string]string{"managed-by": "labic"},
		Network:     account.Network,
		Subnet:      account.Subnet,
		// The user's network may have no NAT.
		PublicAddress: true,
	})
	if err != nil {
		slog.Warn("gcp create cloud host failed", "error", err, "agent", placeholder.ID)
		_, _ = s.store.RevokeAgent(r.Context(), user.ID, placeholder.ID, s.now())
		_ = s.store.AddAudit(r.Context(), user.ID, "cloud_host_failed", fmt.Sprintf("agent:%d", placeholder.ID))
		s.fail(w, r, http.StatusBadGateway, "GCP did not create the instance. The host was revoked.")
		return
	}
	if err := s.store.AddAudit(r.Context(), user.ID, "cloud_host_created", fmt.Sprintf("agent:%d", placeholder.ID)); err != nil {
		slog.Warn("audit cloud host failed", "error", err)
	}
	http.Redirect(w, r, "/cloud", http.StatusFound)
}

func (s *Server) deleteCloudAgentInstance(ctx context.Context, userID int64, agent store.Agent) error {
	if agent.CloudAccountID == nil || agent.InstanceName == "" {
		return nil
	}
	account, ciphertext, err := s.store.CloudAccountCredentials(ctx, userID, *agent.CloudAccountID)
	if err != nil {
		return fmt.Errorf("cloud account unavailable: %w", err)
	}
	credentials, err := s.box.Open(ciphertext)
	if err != nil {
		return err
	}
	return s.gcp.DeleteInstance(ctx, credentials, account.Project, account.Zone, agent.InstanceName)
}

func (s *Server) handleStopCloudHost(w http.ResponseWriter, r *http.Request) {
	s.handleCloudHostPower(w, r, "stop")
}

func (s *Server) handleStartCloudHost(w http.ResponseWriter, r *http.Request) {
	s.handleCloudHostPower(w, r, "start")
}

func (s *Server) handleCloudHostPower(w http.ResponseWriter, r *http.Request, action string) {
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
	agent, err := s.store.AgentRecord(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) || (err == nil && agent.UserID != user.ID) {
		s.fail(w, r, http.StatusNotFound, "That agent does not exist.")
		return
	}
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "Could not load the agent.")
		return
	}
	if agent.Source != "cloud" || agent.CloudAccountID == nil || agent.InstanceName == "" {
		s.fail(w, r, http.StatusBadRequest, "Only cloud hosts can be stopped or started.")
		return
	}
	account, ciphertext, err := s.store.CloudAccountCredentials(r.Context(), user.ID, *agent.CloudAccountID)
	if err != nil {
		slog.Warn("load cloud account for host failed", "error", err, "agent", agent.ID)
		s.fail(w, r, http.StatusBadGateway, "GCP did not "+action+" the instance. Try again.")
		return
	}
	credentials, err := s.box.Open(ciphertext)
	if err != nil {
		slog.Warn("decrypt cloud credentials for host failed", "error", err, "agent", agent.ID)
		s.fail(w, r, http.StatusBadGateway, "GCP did not "+action+" the instance. Try again.")
		return
	}
	auditAction := "cloud_host_stopped"
	if action == "stop" {
		err = s.gcp.StopInstance(r.Context(), credentials, account.Project, account.Zone, agent.InstanceName)
	} else {
		auditAction = "cloud_host_started"
		err = s.gcp.StartInstance(r.Context(), credentials, account.Project, account.Zone, agent.InstanceName)
	}
	if err != nil {
		slog.Warn("gcp cloud host action failed", "action", action, "error", err, "agent", agent.ID)
		s.fail(w, r, http.StatusBadGateway, "GCP did not "+action+" the instance. Try again.")
		return
	}
	if action == "stop" {
		s.agents.disconnect(agent.ID, "cloud host stopped")
	}
	if err := s.store.AddAudit(r.Context(), user.ID, auditAction, fmt.Sprintf("agent:%d", agent.ID)); err != nil {
		slog.Warn("audit cloud host action failed", "action", action, "error", err)
	}
	http.Redirect(w, r, "/agents", http.StatusSeeOther)
}

func (s *Server) handleAgentCleanup(w http.ResponseWriter, r *http.Request) {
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
	agent, err := s.store.AgentRecord(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) || (err == nil && agent.UserID != user.ID) {
		s.fail(w, r, http.StatusNotFound, "That agent does not exist.")
		return
	}
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "Could not load the agent.")
		return
	}
	if err := s.deleteCloudAgentInstance(r.Context(), user.ID, agent); err != nil {
		slog.Warn("agent cleanup failed", "error", err, "agent", agent.ID)
		_ = s.store.SetAgentCleanupFailed(r.Context(), agent.ID, true)
		s.fail(w, r, http.StatusBadGateway, "GCP did not delete the instance. Try again.")
		return
	}
	_ = s.store.SetAgentCleanupFailed(r.Context(), agent.ID, false)
	http.Redirect(w, r, "/agents", http.StatusFound)
}
