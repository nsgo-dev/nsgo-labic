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

const runnerPageSize = 10

type runnerFilter struct {
	Q          string
	State      string
	Source     string
	Repository string
}

func (f runnerFilter) Active() bool {
	return f.Q != "" || f.State != "" || f.Source != "" || f.Repository != ""
}

type runnerStats struct {
	Active     int
	Registered int
	Failed     int
}

type runnerView struct {
	RunnerName   string
	StateKey     string
	StateLabel   string
	Repository   string
	Labels       string
	AgentName    string
	Source       string
	UpdatedAgo   string
	UpdatedLabel string
	RemovalState string
	RemovalError string
	// Machine is the type and zone of an on-demand machine.
	Machine string
}

// machineView shows an on-demand machine as the runner that it is.
func machineView(m store.Machine, now time.Time) runnerView {
	updated := m.CreatedAt
	for _, at := range []*time.Time{m.LaunchedAt, m.StartedAt, m.EndedAt} {
		if at != nil {
			updated = *at
		}
	}
	view := runnerView{
		RunnerName: m.Name, StateKey: string(m.State), StateLabel: string(m.State), Repository: m.RepositoryFullName, Labels: m.Class, Source: "on-demand",
		UpdatedAgo: relativeTime(now, updated), UpdatedLabel: updated.UTC().Format("2006-01-02 15:04") + " UTC",
	}
	if m.Zone != "" {
		view.Machine = m.MachineType + " in " + m.Zone
	}
	switch {
	case m.State == store.MachineCreating:
		view.StateKey = "launching"
	case m.State == store.MachineEnded:
		view.StateKey, view.StateLabel = "failed", strings.ReplaceAll(m.Reason, "_", " ")
		if m.Reason == machineFinished || m.Reason == machineNotNeeded || m.Reason == machineInterrupted {
			view.StateKey = "stopped"
		}
	}
	return view
}

func normalizeRunnerState(state string) string {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "started", "running":
		return "running"
	case "configured", "stopped", "failed":
		return strings.ToLower(strings.TrimSpace(state))
	default:
		return "unknown"
	}
}

func relativeTime(now, at time.Time) string {
	if at.IsZero() {
		return "never"
	}
	d := now.Sub(at)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		n := int(d / time.Minute)
		if n == 1 {
			return "1 minute ago"
		}
		return fmt.Sprintf("%d minutes ago", n)
	case d < 24*time.Hour:
		n := int(d / time.Hour)
		if n == 1 {
			return "1 hour ago"
		}
		return fmt.Sprintf("%d hours ago", n)
	default:
		n := int(d / (24 * time.Hour))
		if n == 1 {
			return "1 day ago"
		}
		return fmt.Sprintf("%d days ago", n)
	}
}

func (s *Server) handleRunners(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	rows, err := s.store.AgentRunnersByUser(r.Context(), user.ID)
	if err != nil {
		slog.ErrorContext(r.Context(), "load runners failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not load your runners.")
		return
	}
	agents, err := s.store.AgentsByUser(r.Context(), user.ID)
	if err != nil {
		slog.WarnContext(r.Context(), "load agents for runners failed", "error", err)
	}
	agentByID := make(map[int64]store.Agent, len(agents))
	for _, agent := range agents {
		agentByID[agent.ID] = agent
	}
	now := s.now()
	stats := runnerStats{}
	repoSet := map[string]bool{}
	views := make([]runnerView, 0, len(rows))
	for _, row := range rows {
		stateKey := normalizeRunnerState(row.State)
		view := runnerView{
			RunnerName:   row.RunnerName,
			StateKey:     stateKey,
			StateLabel:   stateKey,
			Repository:   row.Repository,
			Labels:       row.Labels,
			AgentName:    row.AgentName,
			Source:       "user",
			UpdatedAgo:   relativeTime(now, row.UpdatedAt),
			UpdatedLabel: row.UpdatedAt.UTC().Format("2006-01-02 15:04") + " UTC",
			RemovalState: row.RemovalState,
			RemovalError: row.RemovalError,
		}
		if agent, ok := agentByID[row.AgentID]; ok {
			if agent.Source != "" {
				view.Source = agent.Source
			}
		}
		if view.Repository != "" {
			repoSet[view.Repository] = true
		}
		stats.Registered++
		if view.StateKey == "running" {
			stats.Active++
		}
		if view.StateKey == "failed" {
			stats.Failed++
		}
		views = append(views, view)
	}

	machines, err := s.store.MachinesByUser(r.Context(), user.ID, now.Add(-24*time.Hour))
	if err != nil {
		slog.ErrorContext(r.Context(), "load runner machines failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not load your runners.")
		return
	}
	machineViews := make([]runnerView, 0, len(machines))
	for _, machine := range machines {
		view := machineView(machine, now)
		repoSet[view.Repository] = true
		if machine.State != store.MachineEnded {
			stats.Registered++
		}
		if view.StateKey == "running" {
			stats.Active++
		}
		if view.StateKey == "failed" {
			stats.Failed++
		}
		machineViews = append(machineViews, view)
	}
	views = append(machineViews, views...)

	filter := runnerFilter{
		Q:          strings.TrimSpace(r.URL.Query().Get("q")),
		State:      strings.ToLower(strings.TrimSpace(r.URL.Query().Get("state"))),
		Source:     strings.ToLower(strings.TrimSpace(r.URL.Query().Get("source"))),
		Repository: strings.TrimSpace(r.URL.Query().Get("repository")),
	}
	matched := make([]runnerView, 0, len(views))
	needle := strings.ToLower(filter.Q)
	for _, view := range views {
		if filter.State != "" && view.StateKey != filter.State {
			continue
		}
		if filter.Source != "" && view.Source != filter.Source {
			continue
		}
		if filter.Repository != "" && view.Repository != filter.Repository {
			continue
		}
		if needle != "" && !strings.Contains(strings.ToLower(view.RunnerName+" "+view.Repository+" "+view.AgentName+" "+view.Labels+" "+view.Machine), needle) {
			continue
		}
		matched = append(matched, view)
	}

	page := parsePage(r, "page")
	pages := pageCount(len(matched), runnerPageSize)
	page = clampPage(page, pages)
	start := (page - 1) * runnerPageSize
	end := start + runnerPageSize
	if start > len(matched) {
		start = len(matched)
	}
	if end > len(matched) {
		end = len(matched)
	}
	pager := pagerView{Label: "Runners pagination", Page: page, Pages: pages, Total: len(matched), PerPage: runnerPageSize}
	if page > 1 {
		pager.PrevURL = pageURL(r, "/runners", "page", page-1, "")
	}
	if page < pages {
		pager.NextURL = pageURL(r, "/runners", "page", page+1, "")
	}
	repos := make([]string, 0, len(repoSet))
	for name := range repoSet {
		repos = append(repos, name)
	}
	sort.Strings(repos)

	s.render(w, "runners", pageData{
		Status:       http.StatusOK,
		User:         &user,
		ActiveNav:    "runners",
		Runners:      matched[start:end],
		RunnerStats:  stats,
		RunnerFilter: filter,
		RunnerRepos:  repos,
		RunnerPager:  pager,
		CSRF:         s.ensureCSRF(w, r),
	})
}

func (s *Server) handleRepositories(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	if !s.termsAccepted(w, r, user) {
		return
	}
	repos, err := s.store.RepositoriesByUser(r.Context(), user.ID)
	if err != nil {
		slog.ErrorContext(r.Context(), "load repositories failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not load your repositories.")
		return
	}
	inactive := 0
	for _, repo := range repos {
		if !repo.Active {
			inactive++
		}
	}
	s.allowGitHubRedirect(w)
	s.render(w, "repositories", pageData{
		Status:           http.StatusOK,
		User:             &user,
		ActiveNav:        "repositories",
		Repos:            repos,
		InactiveRepos:    inactive,
		InstallRequested: r.URL.Query().Get("requested") != "",
		CSRF:             s.ensureCSRF(w, r),
	})
}

func (s *Server) handleRepositoryActive(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	if !s.validCSRF(r) {
		s.fail(w, r, http.StatusForbidden, "The form expired. Reload the page.")
		return
	}
	githubID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || githubID <= 0 {
		s.fail(w, r, http.StatusBadRequest, "Invalid repository.")
		return
	}
	var active bool
	switch strings.TrimSpace(r.PostFormValue("active")) {
	case "true":
		active = true
	case "false":
		active = false
	default:
		s.fail(w, r, http.StatusBadRequest, "Invalid repository state.")
		return
	}
	s.applyRepositoryActive(w, r, user, githubID, active)
}

func (s *Server) handleRepositoryActivate(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	if !s.validCSRF(r) {
		s.fail(w, r, http.StatusForbidden, "The form expired. Reload the page.")
		return
	}
	githubID, err := strconv.ParseInt(strings.TrimSpace(r.PostFormValue("repository")), 10, 64)
	if err != nil || githubID <= 0 {
		s.fail(w, r, http.StatusBadRequest, "Choose a repository to activate.")
		return
	}
	s.applyRepositoryActive(w, r, user, githubID, true)
}

func (s *Server) applyRepositoryActive(w http.ResponseWriter, r *http.Request, user store.User, githubID int64, active bool) {
	repo, err := s.store.SetRepositoryActive(r.Context(), user.ID, githubID, active)
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, http.StatusNotFound, "Repository not found.")
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "update repository active failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not update the repository.")
		return
	}
	action := "repository_paused"
	if active {
		action = "repository_activated"
	}
	if err := s.store.AddAudit(r.Context(), user.ID, action, repo.FullName); err != nil {
		slog.WarnContext(r.Context(), "audit repository state failed", "error", err)
	}
	http.Redirect(w, r, "/repositories", http.StatusSeeOther)
}
