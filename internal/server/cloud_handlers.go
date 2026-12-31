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
	network := strings.TrimSpace(r.PostFormValue("network"))
	subnet := strings.TrimSpace(r.PostFormValue("subnet"))
	credentials := strings.TrimSpace(r.PostFormValue("credentials"))

	if field, message := validateCloudFields(name, project, zone, machineType, image, network, subnet); message != "" {
		s.refuseCloud(w, r, user, 0, "account", http.StatusBadRequest, field, message)
		return
	}
	if credentials == "" {
		s.refuseCloud(w, r, user, 0, "account", http.StatusBadRequest, "credentials", "This field is required.")
		return
	}

	if err := s.gcp.Validate(r.Context(), []byte(credentials), project, zone, machineType, image); err != nil {
		slog.Warn("gcp validation failed", "error", err)
		s.refuseCloud(w, r, user, 0, "account", http.StatusBadGateway, "", "Could not validate the GCP credentials or resources. Nothing was saved.")
		return
	}
	ciphertext, err := s.box.Seal([]byte(credentials))
	if err != nil {
		slog.Error("encrypt gcp credentials failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not save the connection.")
		return
	}
	account, err := s.store.CreateCloudAccount(r.Context(), user.ID, name, project, zone, machineType, image, network, subnet, ciphertext, s.now())
	if err != nil {
		slog.Error("save cloud account failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not save the connection.")
		return
	}
	if err := s.store.AddAudit(r.Context(), user.ID, "cloud_account_created", fmt.Sprintf("gcp:%d", account.ID)); err != nil {
		slog.Warn("audit cloud account failed", "error", err)
	}
	http.Redirect(w, r, "/cloud", http.StatusFound)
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
	if err != nil || id <= 0 {
		s.fail(w, r, http.StatusBadRequest, "Unknown cloud account.")
		return
	}
	owned, err := s.store.CloudAccountByID(r.Context(), user.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, http.StatusNotFound, "That cloud account is already revoked.")
		return
	}
	if err != nil {
		slog.Error("load cloud account failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not load the cloud account.")
		return
	}
	openAgents, err := s.store.CloudAgentsByAccount(r.Context(), owned.ID)
	if err != nil {
		slog.Error("load cloud agents failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not check the cloud hosts.")
		return
	}
	if len(openAgents) > 0 {
		s.refuseCloud(w, r, user, 0, "disconnect", http.StatusConflict, "", "Revoke the cloud hosts on this account before revoking it.")
		return
	}
	account, err := s.store.RevokeCloudAccount(r.Context(), user.ID, owned.ID, s.now())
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
	http.Redirect(w, r, "/cloud", http.StatusFound)
}
