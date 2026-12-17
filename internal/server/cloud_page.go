package server

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

type onPremAgent struct {
	Name     string
	Labels   string
	OS       string
	Arch     string
	LastSeen string
}

func validateCloudFields(name, project, zone, machineType, image, network, subnet string) string {
	if !machineNamePattern.MatchString(name) || project == "" || zone == "" || machineType == "" || image == "" {
		return "All fields are required, and the name follows the machine name rules."
	}
	if !strings.HasPrefix(image, "projects/") {
		return "Image must look like projects/<project>/global/images/<name>."
	}
	for _, value := range []string{network, subnet} {
		if value != "" && !networkNamePattern.MatchString(value) {
			return "Network and subnet use letters, digits, dashes, underscores, dots and slashes."
		}
	}
	return ""
}

func (s *Server) handleCloudPage(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	accounts, err := s.store.CloudAccountsByUser(r.Context(), user.ID)
	if err != nil {
		slog.Error("load cloud accounts failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not load your cloud accounts.")
		return
	}
	open := make([]store.CloudAccount, 0, len(accounts))
	for _, account := range accounts {
		if account.IsOpen() {
			open = append(open, account)
		}
	}
	mode := ""
	var edit *store.CloudAccount
	if raw := strings.TrimSpace(r.URL.Query().Get("edit")); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			s.fail(w, r, http.StatusNotFound, "Cloud account not found.")
			return
		}
		account, err := s.store.CloudAccountByID(r.Context(), user.ID, id)
		if errors.Is(err, store.ErrNotFound) {
			s.fail(w, r, http.StatusNotFound, "Cloud account not found.")
			return
		}
		if err != nil {
			slog.Error("load cloud account failed", "error", err)
			s.fail(w, r, http.StatusInternalServerError, "Could not load the cloud account.")
			return
		}
		edit = &account
		mode = "edit"
	} else if r.URL.Query().Get("new") == "1" || len(open) == 0 {
		mode = "create"
	}

	agents, err := s.store.AgentsByUser(r.Context(), user.ID)
	if err != nil {
		slog.Warn("load agents for cloud page failed", "error", err)
	}
	cutoff := s.now().Add(-time.Hour)
	onPrem := make([]onPremAgent, 0)
	for _, agent := range agents {
		source := agent.Source
		if source == "" {
			source = "user"
		}
		if source != "user" || agent.LastSeenAt == nil || agent.LastSeenAt.Before(cutoff) {
			continue
		}
		onPrem = append(onPrem, onPremAgent{
			Name:     agent.Name,
			Labels:   agent.Labels,
			OS:       agent.OS,
			Arch:     agent.Arch,
			LastSeen: agent.LastSeenAt.UTC().Format("2006-01-02 15:04") + " UTC",
		})
	}
	sort.Slice(onPrem, func(i, j int) bool {
		if onPrem[i].Name != onPrem[j].Name {
			return onPrem[i].Name < onPrem[j].Name
		}
		return onPrem[i].LastSeen < onPrem[j].LastSeen
	})

	s.render(w, "cloud", pageData{
		Status:        http.StatusOK,
		User:          &user,
		ActiveNav:     "cloud",
		CloudAccounts: open,
		CloudFormMode: mode,
		CloudEdit:     edit,
		OnPremAgents:  onPrem,
		CSRF:          s.ensureCSRF(w, r),
	})
}

func (s *Server) handleUpdateCloudAccount(w http.ResponseWriter, r *http.Request) {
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
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		s.fail(w, r, http.StatusNotFound, "Cloud account not found.")
		return
	}
	account, existing, err := s.store.CloudAccountCredentials(r.Context(), user.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, http.StatusNotFound, "Cloud account not found.")
		return
	}
	if err != nil {
		slog.Error("load cloud account failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not load the cloud account.")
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
	if message := validateCloudFields(name, project, zone, machineType, image, network, subnet); message != "" {
		s.fail(w, r, http.StatusBadRequest, message)
		return
	}

	var sealed []byte
	if credentials == "" {
		plain, openErr := s.box.Open(existing)
		if openErr != nil {
			slog.Error("decrypt cloud credentials failed", "error", openErr)
			s.fail(w, r, http.StatusInternalServerError, "Could not read the saved cloud credentials.")
			return
		}
		if err := s.gcp.Validate(r.Context(), plain, project, zone, machineType, image); err != nil {
			slog.Warn("gcp validation failed", "error", err)
			s.fail(w, r, http.StatusBadGateway, "Could not validate the GCP credentials or resources. Nothing was saved.")
			return
		}
		sealed = existing
	} else {
		if err := s.gcp.Validate(r.Context(), []byte(credentials), project, zone, machineType, image); err != nil {
			slog.Warn("gcp validation failed", "error", err)
			s.fail(w, r, http.StatusBadGateway, "Could not validate the GCP credentials or resources. Nothing was saved.")
			return
		}
		sealed, err = s.box.Seal([]byte(credentials))
		if err != nil {
			slog.Error("encrypt gcp credentials failed", "error", err)
			s.fail(w, r, http.StatusInternalServerError, "Could not save the connection.")
			return
		}
	}

	updated, err := s.store.UpdateCloudAccount(r.Context(), user.ID, account.ID, name, project, zone, machineType, image, network, subnet, sealed, s.now())
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, http.StatusNotFound, "Cloud account not found.")
		return
	}
	if err != nil {
		slog.Error("update cloud account failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not save the connection.")
		return
	}
	if err := s.store.AddAudit(r.Context(), user.ID, "cloud_account_updated", fmt.Sprintf("gcp:%d", updated.ID)); err != nil {
		slog.Warn("audit cloud account update failed", "error", err)
	}
	http.Redirect(w, r, "/cloud", http.StatusFound)
}
