package server

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/nsgo-dev/nsgo-labic/internal/gcp"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func randomSuffix(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "unknown"
	}
	return hex.EncodeToString(buf)
}

func (s *Server) handleCreateCloudAccount(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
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
	project := strings.TrimSpace(r.PostFormValue("project"))
	zone := strings.TrimSpace(r.PostFormValue("zone"))
	machineType := strings.TrimSpace(r.PostFormValue("machine_type"))
	image := strings.TrimSpace(r.PostFormValue("image"))
	credentials := strings.TrimSpace(r.PostFormValue("credentials"))

	if !machineNamePattern.MatchString(name) || project == "" || zone == "" || machineType == "" || image == "" || credentials == "" {
		s.fail(w, r, http.StatusBadRequest, "All fields are required, and the name follows the machine name rules.")
		return
	}
	if !strings.HasPrefix(image, "projects/") {
		s.fail(w, r, http.StatusBadRequest, "Image must look like projects/<project>/global/images/<name>.")
		return
	}

	if err := s.gcp.Validate(r.Context(), []byte(credentials), project, zone, machineType, image); err != nil {
		slog.Warn("gcp validation failed", "error", err)
		s.fail(w, r, http.StatusBadGateway, "Could not validate the GCP credentials or resources. Nothing was saved.")
		return
	}
	ciphertext, err := s.box.Seal([]byte(credentials))
	if err != nil {
		slog.Error("encrypt gcp credentials failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not save the connection.")
		return
	}
	account, err := s.store.CreateCloudAccount(r.Context(), user.ID, name, project, zone, machineType, image, ciphertext, s.now())
	if err != nil {
		slog.Error("save cloud account failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not save the connection.")
		return
	}
	if err := s.store.AddAudit(r.Context(), user.ID, "cloud_account_created", fmt.Sprintf("gcp:%d", account.ID)); err != nil {
		slog.Warn("audit cloud account failed", "error", err)
	}
	http.Redirect(w, r, "/dashboard", http.StatusFound)
}

func (s *Server) handleRevokeCloudAccount(w http.ResponseWriter, r *http.Request) {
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
		s.fail(w, r, http.StatusBadRequest, "Unknown cloud account.")
		return
	}
	openAgents, err := s.store.CloudAgentsByAccount(r.Context(), id)
	if err != nil {
		slog.Error("load cloud agents failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not check the cloud hosts.")
		return
	}
	if len(openAgents) > 0 {
		s.fail(w, r, http.StatusConflict, "Revoke the cloud hosts on this account before revoking it.")
		return
	}
	account, err := s.store.RevokeCloudAccount(r.Context(), user.ID, id, s.now())
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, http.StatusNotFound, "That cloud account is already revoked.")
		return
	}
	if err != nil {
		slog.Error("revoke cloud account failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not revoke the cloud account.")
		return
	}
	if err := s.store.AddAudit(r.Context(), user.ID, "cloud_account_revoked", fmt.Sprintf("gcp:%d", account.ID)); err != nil {
		slog.Warn("audit cloud revoke failed", "error", err)
	}
	http.Redirect(w, r, "/dashboard", http.StatusFound)
}

// startupScript installs the agent from the configured artifact and starts it.
func (s *Server) startupScript(machineToken string) string {
	if s.cfg.GCP.AgentBootstrapURL == "" {
		return ""
	}
	return fmt.Sprintf(`#!/bin/sh
set -eu
curl -fsSL %q -o /usr/local/bin/labic-agent
echo %q  /usr/local/bin/labic-agent | sha256sum -c -
chmod +x /usr/local/bin/labic-agent
exec /usr/local/bin/labic-agent --url %q --machine-token %q --runner-dir /opt/actions-runner
`, s.cfg.GCP.AgentBootstrapURL, s.cfg.GCP.AgentBootstrapSHA256, s.cfg.BaseURL, machineToken)
}

// provisionCloudMachine creates a machine record and a Compute Engine instance.
func (s *Server) provisionCloudMachine(w http.ResponseWriter, r *http.Request, user store.User, repo store.Repository, accountID int64, label string) {
	now := s.now()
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

	rawToken, err := randomToken()
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "Could not create the runner.")
		return
	}
	machineName := "gcp-" + randomSuffix(4)
	machine, err := s.store.CreateMachine(r.Context(), user.ID, machineName, label, hashToken(rawToken), &account.ID)
	if err != nil {
		slog.Error("create cloud machine failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not create the machine.")
		return
	}
	if err := s.store.AddAudit(r.Context(), user.ID, "cloud_machine_created", fmt.Sprintf("machine:%d", machine.ID)); err != nil {
		slog.Warn("audit cloud machine failed", "error", err)
	}
	if _, err := s.store.CreateRunner(r.Context(), user.ID, repo.ID, &machine.ID, "", label, now.Add(s.cfg.RunnerTokenTTL), "user", "linux", 0); err != nil {
		slog.Error("create cloud runner failed", "error", err)
		_, _ = s.store.RevokeMachine(r.Context(), user.ID, machine.ID, now)
		s.fail(w, r, http.StatusInternalServerError, "Could not queue the runner.")
		return
	}

	instanceName := "labic-" + randomSuffix(6)
	metadata := map[string]string{
		"labic-url":           s.cfg.BaseURL,
		"labic-machine-token": rawToken,
		"labic-labels":        label,
	}
	if script := s.startupScript(rawToken); script != "" {
		metadata["startup-script"] = script
	}
	created, err := s.gcp.CreateInstance(r.Context(), credentials, gcp.Spec{
		Project:     account.Project,
		Zone:        account.Zone,
		MachineType: account.MachineType,
		Image:       account.Image,
		Name:        instanceName,
		Metadata:    metadata,
		Labels:      map[string]string{"managed-by": "labic"},
	})
	if err != nil {
		slog.Warn("gcp create instance failed", "error", err, "machine", machine.ID)
		_, _ = s.store.RevokeMachine(r.Context(), user.ID, machine.ID, now)
		_ = s.store.AddAudit(r.Context(), user.ID, "cloud_machine_failed", fmt.Sprintf("machine:%d", machine.ID))
		s.fail(w, r, http.StatusBadGateway, "GCP did not create the instance. The machine was revoked.")
		return
	}
	if err := s.store.SetMachineInstance(r.Context(), machine.ID, created); err != nil {
		slog.Error("record instance failed", "error", err)
	}
	http.Redirect(w, r, "/dashboard", http.StatusFound)
}

func (s *Server) handleMachineCleanup(w http.ResponseWriter, r *http.Request) {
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
	machine, err := s.store.MachineByID(r.Context(), user.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, http.StatusNotFound, "That machine does not exist.")
		return
	}
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "Could not load the machine.")
		return
	}
	if err := s.deleteInstance(r, user.ID, machine); err != nil {
		_ = s.store.SetMachineCleanupFailed(r.Context(), machine.ID, true)
		slog.Warn("cleanup failed", "error", err, "machine", machine.ID)
		s.fail(w, r, http.StatusBadGateway, "GCP did not delete the instance. Try again.")
		return
	}
	_ = s.store.SetMachineCleanupFailed(r.Context(), machine.ID, false)
	http.Redirect(w, r, "/dashboard", http.StatusFound)
}

func (s *Server) deleteInstance(r *http.Request, userID int64, machine store.Machine) error {
	if machine.CloudAccountID == nil || machine.InstanceName == "" {
		return nil
	}
	account, ciphertext, err := s.store.CloudAccountCredentials(r.Context(), userID, *machine.CloudAccountID)
	if err != nil {
		// The account may already be revoked; without credentials the instance
		// cannot be deleted from here.
		return fmt.Errorf("cloud account unavailable: %w", err)
	}
	credentials, err := s.box.Open(ciphertext)
	if err != nil {
		return err
	}
	return s.gcp.DeleteInstance(r.Context(), credentials, account.Project, account.Zone, machine.InstanceName)
}

// chargeRunner bills wall-clock time for a platform runner, rounded up to a
// whole minute with a one minute minimum.
func (s *Server) chargeRunner(r *http.Request, runner store.Runner) {
	finished := s.now()
	start := finished
	if runner.EnrolledAt != nil {
		start = *runner.EnrolledAt
	}
	seconds := finished.Sub(start).Seconds()
	minutes := int64(seconds) / 60
	if seconds > float64(minutes*60) || minutes < 1 {
		minutes++
	}
	credits := minutes * runner.CreditsPerMinute
	if err := s.store.AddCredits(r.Context(), runner.UserID, -credits, runner.OS, minutes, runner.CreditsPerMinute, "runner time", &runner.ID); err != nil {
		slog.Error("charge runner failed", "error", err, "runner", runner.ID)
		return
	}
	if err := s.store.RecordRunnerBilling(r.Context(), runner.ID, minutes, credits); err != nil {
		slog.Warn("record billing failed", "error", err, "runner", runner.ID)
	}
	if err := s.store.AddAudit(r.Context(), runner.UserID, "credits_charged", subjectFor(runner.ID)); err != nil {
		slog.Warn("audit charge failed", "error", err)
	}
}

// createPlatformRunner queues a runner on an operator-owned machine and checks
// that the user can pay for at least one minute.
func (s *Server) createPlatformRunner(w http.ResponseWriter, r *http.Request, user store.User, repo store.Repository, os, label string) {
	rate, ok := s.cfg.RateForOS(os)
	if !ok {
		s.fail(w, r, http.StatusBadRequest, "Unknown platform operating system.")
		return
	}
	balance, err := s.store.Balance(r.Context(), user.ID)
	if err != nil {
		slog.Error("load balance failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not check your credits.")
		return
	}
	if balance < rate {
		s.fail(w, r, http.StatusPaymentRequired, "Your credits are below one minute on this platform machine.")
		return
	}
	machine, err := s.store.OpenSystemMachineByOS(r.Context(), os)
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, http.StatusServiceUnavailable, "No platform machine is available for this operating system.")
		return
	}
	if err != nil {
		slog.Error("load platform machine failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not find a platform machine.")
		return
	}
	now := s.now()
	if err := s.store.ExpireRunners(r.Context(), now); err != nil {
		slog.Warn("expire runners failed", "error", err)
	}
	active, err := s.store.ActiveRunnerCount(r.Context(), user.ID)
	if err != nil || active >= s.cfg.RunnerMaxActive {
		s.fail(w, r, http.StatusTooManyRequests, "Too many open runners.")
		return
	}
	runner, err := s.store.CreateRunner(r.Context(), user.ID, repo.ID, &machine.ID, "", label, now.Add(s.cfg.RunnerTokenTTL), "platform", os, rate)
	if err != nil {
		slog.Error("create platform runner failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not create the runner.")
		return
	}
	if err := s.store.AddAudit(r.Context(), user.ID, "runner_created", subjectFor(runner.ID)); err != nil {
		slog.Warn("audit runner creation failed", "error", err)
	}
	http.Redirect(w, r, "/dashboard", http.StatusFound)
}
