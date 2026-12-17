package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func contextWithTimeout(r *http.Request, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), d)
}

func (s *Server) handleRoot(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.currentUser(r); ok {
		http.Redirect(w, r, "/dashboard", http.StatusFound)
		return
	}
	http.Redirect(w, r, "/login", http.StatusFound)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := contextWithTimeout(r, 2*time.Second)
	defer cancel()
	if err := s.store.Ping(ctx); err != nil {
		http.Error(w, "database unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write([]byte("ok"))
}

func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.currentUser(r); ok {
		http.Redirect(w, r, "/dashboard", http.StatusFound)
		return
	}
	s.render(w, "login", pageData{Status: http.StatusOK, CSRF: s.ensureCSRF(w, r)})
}

func (s *Server) handleAuthStart(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.currentUser(r); ok {
		http.Redirect(w, r, "/dashboard", http.StatusFound)
		return
	}
	state, err := s.newState()
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "Could not start the sign-in flow.")
		return
	}
	s.setCookie(w, loginStateCookie, state, int(stateTTL.Seconds()), true)
	http.Redirect(w, r, s.github.AuthorizeURL(state), http.StatusFound)
}

func (s *Server) handleCallback(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.currentUser(r); ok {
		http.Redirect(w, r, "/dashboard", http.StatusFound)
		return
	}
	if !s.stateMatches(r, loginStateCookie) {
		s.fail(w, r, http.StatusBadRequest, "The sign-in request expired. Start again.")
		return
	}
	s.clearCookie(w, loginStateCookie)

	code := r.URL.Query().Get("code")
	if code == "" {
		s.fail(w, r, http.StatusBadRequest, "GitHub did not return an authorization code.")
		return
	}
	accessToken, err := s.github.ExchangeCode(r.Context(), code)
	if err != nil {
		slog.Warn("github token exchange failed", "error", err)
		s.fail(w, r, http.StatusBadGateway, "GitHub sign-in failed. Try again.")
		return
	}
	githubUser, err := s.github.User(r.Context(), accessToken)
	if err != nil {
		slog.Warn("github user lookup failed", "error", err)
		s.fail(w, r, http.StatusBadGateway, "Could not read your GitHub account. Try again.")
		return
	}
	if !s.cfg.AllowSignup(githubUser.Login) {
		s.fail(w, r, http.StatusForbidden, "This deployment does not allow new accounts.")
		return
	}

	user, err := s.store.UpsertUser(r.Context(), githubUser.ID, githubUser.Login, githubUser.Name, githubUser.AvatarURL)
	if err != nil {
		slog.Error("upsert user failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not save your account.")
		return
	}
	ciphertext, err := s.box.Seal([]byte(accessToken))
	if err != nil {
		slog.Error("encrypt github token failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not save your account.")
		return
	}
	if err := s.store.SaveGitHubToken(r.Context(), user.ID, ciphertext); err != nil {
		slog.Error("save github token failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not save your account.")
		return
	}
	if err := s.createSession(w, r, user.ID); err != nil {
		slog.Error("create session failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not start your session.")
		return
	}
	if err := s.store.AddAudit(r.Context(), user.ID, "login", githubUser.Login); err != nil {
		slog.Warn("audit login failed", "error", err)
	}
	http.Redirect(w, r, "/dashboard", http.StatusFound)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	if !s.validCSRF(r) {
		s.fail(w, r, http.StatusForbidden, "The form expired. Reload the page.")
		return
	}
	cookie, _ := r.Cookie(sessionCookie)
	if cookie != nil {
		if err := s.store.DeleteSession(r.Context(), hashToken(cookie.Value)); err != nil {
			slog.Warn("delete session failed", "error", err)
		}
	}
	if err := s.store.AddAudit(r.Context(), user.ID, "logout", user.Login); err != nil {
		slog.Warn("audit logout failed", "error", err)
	}
	s.clearCookie(w, sessionCookie)
	http.Redirect(w, r, "/login", http.StatusFound)
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	installations, err := s.store.InstallationsByUser(r.Context(), user.ID)
	if err != nil {
		slog.Error("load installations failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not load your repositories.")
		return
	}
	repos, err := s.store.RepositoriesByUser(r.Context(), user.ID)
	if err != nil {
		slog.Error("load repositories failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not load your repositories.")
		return
	}
	events, auditPager, err := pagedList(r, "/dashboard", "audit_page", "audit", "Audit pagination",
		func(limit, offset int) ([]store.AuditEvent, int, error) {
			return s.store.AuditPageByUser(r.Context(), user.ID, limit, offset)
		})
	if err != nil {
		slog.Warn("load audit failed", "error", err)
		events = []store.AuditEvent{}
		auditPager = buildPager(r, "/dashboard", "audit_page", "audit", "Audit pagination", 1, 0)
	}
	balance, err := s.store.Balance(r.Context(), user.ID)
	if err != nil {
		slog.Error("load balance failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not load your credits.")
		return
	}
	cloudAccounts := []store.CloudAccount{}
	if s.cfg.CloudEnabled {
		cloudAccounts, err = s.store.CloudAccountsByUser(r.Context(), user.ID)
		if err != nil {
			slog.Error("load cloud accounts failed", "error", err)
			s.fail(w, r, http.StatusInternalServerError, "Could not load your cloud accounts.")
			return
		}
	}
	jobs, jobPager, err := pagedList(r, "/dashboard", "jobs_page", "jobs", "Jobs pagination",
		func(limit, offset int) ([]store.Job, int, error) {
			return s.store.JobsPageByUser(r.Context(), user.ID, limit, offset)
		})
	if err != nil {
		slog.Error("load jobs failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not load your jobs.")
		return
	}
	activeJobs, err := s.store.ActiveJobsByUser(r.Context(), user.ID)
	if err != nil {
		slog.Warn("load active jobs failed", "error", err)
	}
	pendingJobs, err := s.store.PendingJobs(r.Context(), user.ID)
	if err != nil {
		slog.Warn("load pending jobs failed", "error", err)
	}
	agents, agentPager, err := pagedList(r, "/dashboard", "agents_page", "agents", "Agents pagination",
		func(limit, offset int) ([]store.Agent, int, error) {
			return s.store.AgentsPageByUser(r.Context(), user.ID, limit, offset)
		})
	if err != nil {
		slog.Error("load agents failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not load your agents.")
		return
	}
	allAgents, err := s.store.AgentsByUser(r.Context(), user.ID)
	if err != nil {
		slog.Error("load agents failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not load your agents.")
		return
	}
	platformAgents, err := s.store.PlatformAgents(r.Context())
	if err != nil {
		slog.Warn("load platform agents failed", "error", err)
	}
	poolAgents := append(append([]store.Agent{}, allAgents...), platformAgents...)
	cleanupAgents, err := s.store.CleanupAgentsByUser(r.Context(), user.ID)
	if err != nil {
		slog.Warn("load cleanup agents failed", "error", err)
	}
	runnerCleanup, err := s.store.AgentRunnersPendingRemovalByUser(r.Context(), user.ID)
	if err != nil {
		slog.Warn("load runner cleanup failed", "error", err)
	}
	ignoredJobs, err := s.store.IgnoredJobsByUser(r.Context(), user.ID, 10)
	if err != nil {
		slog.Warn("load ignored jobs failed", "error", err)
	}
	agentGroups, err := s.store.AgentGroupsByUser(r.Context(), user.ID)
	if err != nil {
		slog.Error("load agent groups failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not load your agent groups.")
		return
	}
	poolGroups, err := s.store.PoolGroupsByUser(r.Context(), user.ID)
	if err != nil {
		slog.Warn("load pool groups failed", "error", err)
	}
	s.render(w, "dashboard", pageData{
		Status:        http.StatusOK,
		User:          &user,
		ActiveNav:     "dashboard",
		Installations: installations,
		Repos:         repos,
		Events:        events,
		Jobs:          jobs,
		Agents:        agents,
		CleanupAgents: cleanupAgents,
		RunnerCleanup: runnerCleanup,
		IgnoredJobs:   ignoredJobs,
		AgentPager:    agentPager,
		JobPager:      jobPager,
		AuditPager:    auditPager,
		AgentGroups:   agentGroups,
		PoolGroups:    poolGroups,
		AgentOnline:   s.agents.onlineIDs(),
		AgentBusy:     busyAgentIDs(activeJobs),
		AgentActive:   activeAgentJobs(activeJobs),
		Pools:         s.poolViews(pendingJobs, poolAgents),
		CloudAccounts: cloudAccounts,
		Balance:       balance,
		MaxActive:     s.cfg.RunnerMaxActive,
		CSRF:          s.ensureCSRF(w, r),
	})
}

func (s *Server) handleInstall(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.currentUser(r); !ok {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	state, err := s.newState()
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "Could not start the installation flow.")
		return
	}
	s.setCookie(w, installStateCookie, state, int(stateTTL.Seconds()), true)
	http.Redirect(w, r, s.github.InstallURL(state), http.StatusFound)
}

func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	if !s.stateMatches(r, installStateCookie) {
		s.fail(w, r, http.StatusBadRequest, "The installation request expired. Start again from the dashboard.")
		return
	}
	s.clearCookie(w, installStateCookie)

	installationID, err := strconv.ParseInt(r.URL.Query().Get("installation_id"), 10, 64)
	if err != nil || installationID <= 0 {
		s.fail(w, r, http.StatusBadRequest, "GitHub did not return a valid installation.")
		return
	}

	ciphertext, err := s.store.GitHubToken(r.Context(), user.ID)
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, "Sign in again to connect repositories.")
		return
	}
	accessToken, err := s.box.Open(ciphertext)
	if err != nil {
		slog.Error("decrypt github token failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not read your GitHub authorization.")
		return
	}

	installations, err := s.github.Installations(r.Context(), string(accessToken))
	if err != nil {
		slog.Warn("github installations failed", "error", err)
		s.fail(w, r, http.StatusBadGateway, "Could not verify the installation with GitHub.")
		return
	}
	var account string
	for _, installation := range installations {
		if installation.ID == installationID {
			account = installation.AccountLogin
			break
		}
	}
	if account == "" {
		s.fail(w, r, http.StatusForbidden, "This installation does not belong to your GitHub account.")
		return
	}

	repos, err := s.github.InstallationRepositories(r.Context(), string(accessToken), installationID)
	if err != nil {
		slog.Warn("github repositories failed", "error", err)
		s.fail(w, r, http.StatusBadGateway, "Could not read the repositories in this installation.")
		return
	}

	installation, err := s.store.UpsertInstallation(r.Context(), user.ID, installationID, account)
	if err != nil {
		slog.Error("save installation failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not save the installation.")
		return
	}
	rows := make([]store.Repository, 0, len(repos))
	for _, repo := range repos {
		rows = append(rows, store.Repository{
			InstallationID: installation.ID,
			GitHubID:       repo.ID,
			FullName:       repo.FullName,
			Private:        repo.Private,
		})
	}
	if err := s.store.ReplaceRepositories(r.Context(), installation.ID, rows); err != nil {
		slog.Error("save repositories failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not save the repositories.")
		return
	}
	if err := s.store.AddAudit(r.Context(), user.ID, "installation_synced", account); err != nil {
		slog.Warn("audit installation failed", "error", err)
	}
	http.Redirect(w, r, "/dashboard", http.StatusFound)
}

type repoJSON struct {
	ID       int64  `json:"id"`
	FullName string `json:"full_name"`
	Private  bool   `json:"private"`
}

func (s *Server) handleReposAPI(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(r)
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "sign in required")
		return
	}
	repos, err := s.store.RepositoriesByUser(r.Context(), user.ID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not load repositories")
		return
	}
	out := make([]repoJSON, 0, len(repos))
	for _, repo := range repos {
		out = append(out, repoJSON{ID: repo.GitHubID, FullName: repo.FullName, Private: repo.Private})
	}
	writeJSON(w, http.StatusOK, map[string]any{"repositories": out})
}

func (s *Server) handleRepoAPI(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(r)
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "sign in required")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid repository id")
		return
	}
	repo, err := s.store.RepositoryByGitHubID(r.Context(), user.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSONError(w, http.StatusForbidden, "repository is not authorized")
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not load repository")
		return
	}
	writeJSON(w, http.StatusOK, repoJSON{ID: repo.GitHubID, FullName: repo.FullName, Private: repo.Private})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
