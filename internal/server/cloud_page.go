package server

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// cloudView is the page of the cloud accounts, and of the machines that are not in one.
type cloudView struct {
	Accounts []store.CloudAccount
	// Edit is the account that the form changes. The form is for a new one without it.
	Edit *store.CloudAccount
	// Open is set when the page has the form.
	Open bool
	// OnPrem are the machines that people enrolled themselves and that reported in the last hour.
	OnPrem []agentRow
	// Form has what was typed into a refused form. Its ID is account, or host- with the id of the account.
	Form formState
}

// Value is the text of a field of the form for an account.
func (v cloudView) Value(field string) string {
	account := store.CloudAccount{Zone: "us-central1-a", MachineType: "e2-standard-4"}
	if v.Edit != nil {
		account = *v.Edit
	}
	saved := map[string]string{
		"name": account.Name, "project": account.Project, "zone": account.Zone, "machine_type": account.MachineType,
		"image": account.Image, "network": account.Network, "subnet": account.Subnet,
	}
	return v.Form.Value("account", field, saved[field])
}

// HostForm is the id of the form that makes a host in an account.
func (v cloudView) HostForm(id int64) string { return "host-" + strconv.FormatInt(id, 10) }

// validateCloudFields returns the first field of an account that is wrong, and why.
func validateCloudFields(name, project, zone, machineType, image, network, subnet string) (field, message string) {
	if !machineNamePattern.MatchString(name) {
		return "name", "Names use letters, digits, spaces, dots, dashes and underscores, up to 40 characters."
	}
	for _, required := range []struct{ field, value string }{{"project", project}, {"zone", zone}, {"machine_type", machineType}, {"image", image}} {
		if required.value == "" {
			return required.field, "This field is required."
		}
	}
	if !strings.HasPrefix(image, "projects/") {
		return "image", "Image must look like projects/<project>/global/images/<name>."
	}
	for _, optional := range []struct{ field, value string }{{"network", network}, {"subnet", subnet}} {
		if optional.value != "" && !networkNamePattern.MatchString(optional.value) {
			return optional.field, "Network and subnet use letters, digits, dashes, underscores, dots and slashes."
		}
	}
	return "", ""
}

func (s *Server) handleCloudPage(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	edit := int64(0)
	if raw := strings.TrimSpace(r.URL.Query().Get("edit")); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			s.fail(w, r, http.StatusNotFound, "Cloud account not found.")
			return
		}
		edit = id
	}
	s.renderCloud(w, r, user, edit, formState{})
}

// refuseCloud shows a refused form of the page for clouds again. The key of an account is not among what it shows.
func (s *Server) refuseCloud(w http.ResponseWriter, r *http.Request, user store.User, edit int64, id string, status int, field, message string) {
	s.renderCloud(w, r, user, edit, formState{Section: "cloud", ID: id, Refused: &cloudapi.Error{Code: cloudapi.CodeInvalidField, Field: field, Message: message, Status: status}, values: r.PostForm})
}

// renderCloud shows the clouds. The form is open for the account with the id edit, for a new one, and as long as there is none.
func (s *Server) renderCloud(w http.ResponseWriter, r *http.Request, user store.User, edit int64, form formState) {
	ctx, view := r.Context(), &cloudView{Form: form}
	accounts, err := s.store.CloudAccountsByUser(ctx, user.ID)
	if err != nil {
		slog.Error("load cloud accounts failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not load your cloud accounts.")
		return
	}
	for _, account := range accounts {
		if account.IsOpen() {
			view.Accounts = append(view.Accounts, account)
		}
	}
	if edit > 0 {
		account, err := s.store.CloudAccountByID(ctx, user.ID, edit)
		if errors.Is(err, store.ErrNotFound) {
			s.fail(w, r, http.StatusNotFound, "Cloud account not found.")
			return
		}
		if err != nil {
			slog.Error("load cloud account failed", "error", err)
			s.fail(w, r, http.StatusInternalServerError, "Could not load the cloud account.")
			return
		}
		view.Edit = &account
	}
	view.Open = edit > 0 || form.ID == "account" || r.URL.Query().Get("new") == "1" || len(view.Accounts) == 0

	agents, err := s.store.AgentsByUser(ctx, user.ID)
	if err != nil {
		slog.Warn("load agents for cloud page failed", "error", err)
	}
	cutoff := s.now().Add(-time.Hour)
	onPrem := []store.Agent{}
	for _, agent := range agents {
		source := agent.Source
		if source == "" {
			source = "user"
		}
		if source != "user" || agent.LastSeenAt == nil || agent.LastSeenAt.Before(cutoff) {
			continue
		}
		onPrem = append(onPrem, agent)
	}
	slices.SortFunc(onPrem, func(a, b store.Agent) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), a.LastSeenAt.Compare(*b.LastSeenAt))
	})
	active, err := s.store.ActiveJobsByUser(ctx, user.ID)
	optional(ctx, "active jobs", err)
	view.OnPrem = s.agentRows(onPrem, activeAgentJobs(active))
	s.render(w, r, "cloud", pageData{
		Status: form.status(), User: &user, ActiveNav: "cloud", CSRF: s.ensureCSRF(w, r), operatorPages: operatorPages{CloudPage: view},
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
	if field, message := validateCloudFields(name, project, zone, machineType, image, network, subnet); message != "" {
		s.refuseCloud(w, r, user, id, "account", http.StatusBadRequest, field, message)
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
			s.refuseCloud(w, r, user, id, "account", http.StatusBadGateway, "", "Could not validate the GCP credentials or resources. Nothing was saved.")
			return
		}
		sealed = existing
	} else {
		if err := s.gcp.Validate(r.Context(), []byte(credentials), project, zone, machineType, image); err != nil {
			slog.Warn("gcp validation failed", "error", err)
			s.refuseCloud(w, r, user, id, "account", http.StatusBadGateway, "", "Could not validate the GCP credentials or resources. Nothing was saved.")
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
