package server

import (
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// repositoriesView is the page with the repositories that a person connected and those of the selected workspace.
type repositoriesView struct {
	Rows []repositoryRow
	// Workspace is the id of the selected workspace. It is empty on a server without builds, whose repositories belong to people alone.
	Workspace string
	// Name is the name of the workspace.
	Name string
	// InstallRequested is set after GitHub asked an owner of the organization to approve the installation.
	InstallRequested bool
	// Waiting is set while GitHub shares every repository of an account and the person has not chosen among them.
	Waiting   bool
	CanManage bool
	// Joined is set when a repository is in the workspace, and Connected when the person connected one.
	Joined, Connected bool
	Form              formState
}

type repositoryRow struct {
	ID       string
	FullName string
	Private  bool
	// Connected is set for a repository in the person's own list, which the person can pause for themselves.
	Connected, Active bool
	// Joined is set for a repository of the workspace. It joins with its first build or signing credential.
	Joined bool
	// CommitStatuses is set when builds of everyone, and not only of people who can push, show their result on the commit.
	CommitStatuses bool
}

// repositoryRows puts both lists together, in the order of their names.
func repositoryRows(connected []store.Repository, joined []store.WorkspaceRepository) []repositoryRow {
	rows := []repositoryRow{}
	for _, repo := range connected {
		rows = append(rows, repositoryRow{ID: apiID(repo.GitHubID), FullName: repo.FullName, Private: repo.Private, Connected: true, Active: repo.Active})
	}
	for _, repo := range joined {
		id := apiID(repo.GitHubID)
		at := slices.IndexFunc(rows, func(row repositoryRow) bool { return row.ID == id })
		if at < 0 {
			at = len(rows)
			rows = append(rows, repositoryRow{ID: id, FullName: repo.FullName, Private: repo.Private})
		}
		rows[at].Joined, rows[at].CommitStatuses = true, repo.CommitStatuses
		// The workspace builds it already, so nobody has to choose it again.
		rows[at].Active = rows[at].Active || slices.ContainsFunc(connected, func(r store.Repository) bool { return r.GitHubID == repo.GitHubID && r.Waiting })
	}
	slices.SortStableFunc(rows, func(a, b repositoryRow) int {
		return strings.Compare(strings.ToLower(a.FullName), strings.ToLower(b.FullName))
	})
	return rows
}

func (s *Server) renderRepositories(w http.ResponseWriter, r *http.Request, user store.User, form formState) {
	ctx := r.Context()
	failed := func(err error) {
		slog.ErrorContext(ctx, "load repositories failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not load your repositories.")
	}
	connected, err := s.store.RepositoriesByUser(ctx, user.ID)
	if err != nil {
		failed(err)
		return
	}
	view := &repositoriesView{InstallRequested: r.URL.Query().Get("requested") != "", Form: form}
	joined := []store.WorkspaceRepository{}
	if s.cfg.Builds.Enabled {
		workspace, err := s.currentWorkspace(r, user.ID)
		if err == nil {
			joined, err = s.store.WorkspaceRepositories(ctx, workspace.ID)
		}
		if err != nil {
			failed(err)
			return
		}
		view.Workspace, view.Name, view.CanManage = apiID(workspace.ID), workspace.Name, workspace.Role.AtLeast(store.RoleAdmin)
	}
	view.Rows, view.Joined, view.Connected = repositoryRows(connected, joined), len(joined) > 0, len(connected) > 0
	view.Waiting = slices.ContainsFunc(connected, func(r store.Repository) bool { return r.Waiting })
	s.allowGitHubRedirect(w)
	s.render(w, r, "repositories", pageData{
		Status: form.status(), User: &user, ActiveNav: "repositories", CSRF: s.ensureCSRF(w, r), Repositories: view,
	})
}

// refuseOnRepositories shows a refused form of the page with the repositories again.
func (s *Server) refuseOnRepositories(w http.ResponseWriter, r *http.Request, user store.User, workspace store.Membership, id, message string, err error) {
	if form, ok := s.refusedForm(r, "repositories", id, workspace.Role, err); ok {
		s.renderRepositories(w, r, user, form)
		return
	}
	s.buildFailure(w, r, message, err)
}
