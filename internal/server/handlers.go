package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func contextWithTimeout(r *http.Request, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), d)
}

func (s *Server) handleRoot(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.currentUser(r); ok {
		http.Redirect(w, r, s.homePage(), http.StatusFound)
		return
	}
	if s.cfg.Builds.Site != "" {
		title := "Build, sign and package NSGo apps"
		if s.sellsApple() {
			title = "Build and sign NSGo apps for every platform"
		}
		s.renderSite(w, r, "home", siteView{Title: title})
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
		http.Redirect(w, r, s.homePage(), http.StatusFound)
		return
	}
	s.render(w, "login", pageData{Status: http.StatusOK, CSRF: s.ensureCSRF(w, r)})
}

// handleAuthStart asks GitHub for an authorization. A signed-in user comes here
// when the stored one no longer works.
func (s *Server) handleAuthStart(w http.ResponseWriter, r *http.Request) {
	s.startSignIn(w, r, "")
}

// startSignIn leads to GitHub. request is the sign-in of a client that waits for it, if any.
func (s *Server) startSignIn(w http.ResponseWriter, r *http.Request, request string) {
	if request != "" {
		s.setCookie(w, signInReturnCookie, request, int(stateTTL.Seconds()), true)
	} else if _, err := r.Cookie(signInReturnCookie); err == nil {
		// A request that the person left must not come back after this sign-in.
		s.clearCookie(w, signInReturnCookie)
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
	current, signedIn := s.currentUser(r)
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
	token, err := s.github.ExchangeCode(r.Context(), code)
	if err != nil {
		slog.Warn("github token exchange failed", "error", err)
		s.fail(w, r, http.StatusBadGateway, "GitHub sign-in failed. Try again.")
		return
	}
	githubUser, err := s.github.User(r.Context(), token.Access)
	if err != nil {
		slog.Warn("github user lookup failed", "error", err)
		s.fail(w, r, http.StatusBadGateway, "Could not read your GitHub account. Try again.")
		return
	}
	if signedIn && githubUser.ID != current.GitHubID {
		s.fail(w, r, http.StatusForbidden, "GitHub answered for "+githubUser.Login+", but you are signed in as "+current.Login+". Sign out to use the other account.")
		return
	}
	if err := s.admit(r.Context(), githubUser); err != nil {
		s.refuseSignIn(w, r, err)
		return
	}

	user, err := s.store.UpsertUser(r.Context(), githubUser.ID, githubUser.Login, githubUser.Name, githubUser.AvatarURL)
	if err != nil {
		slog.Error("upsert user failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not save your account.")
		return
	}
	if !githubUser.CreatedAt.IsZero() {
		if err := s.store.SetGitHubCreatedAt(r.Context(), user.ID, githubUser.CreatedAt); err != nil {
			slog.Error("save github account age failed", "error", err)
		}
	}
	ciphertext, err := s.sealGitHubToken(token)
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
	s.syncAtSignIn(r.Context(), user.ID, token.Access)
	waiting := s.signInReturn(w, r)
	if signedIn {
		if err := s.store.AddAudit(r.Context(), user.ID, "github_reauthorized", githubUser.Login); err != nil {
			slog.Warn("audit authorization failed", "error", err)
		}
		// Most forms that need the authorization are on the builds page.
		page := s.homePage()
		if s.cfg.Builds.Enabled {
			page = "/builds"
		}
		if waiting != "" {
			page = waiting
		}
		http.Redirect(w, r, page, http.StatusFound)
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
	page := waiting
	if page == "" {
		page = s.firstPage(r.Context(), user)
	}
	http.Redirect(w, r, page, http.StatusFound)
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
	machines, err := s.store.MachinesByUser(r.Context(), user.ID, s.now())
	if err != nil {
		slog.Warn("load runner machines failed", "error", err)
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
		Pools:         s.poolViews(pendingJobs, poolAgents, machines),
		Balance:       balance,
		MaxActive:     s.cfg.RunnerMaxActive,
		OnDemand:      s.cfg.Runners.Enabled(),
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
	installationID, err := strconv.ParseInt(r.URL.Query().Get("installation_id"), 10, 64)
	if err != nil || installationID <= 0 {
		if r.URL.Query().Get("setup_action") == "request" {
			http.Redirect(w, r, "/repositories?requested=1", http.StatusFound)
			return
		}
		s.fail(w, r, http.StatusBadRequest, "GitHub did not return a valid installation.")
		return
	}
	// GitHub also comes here after a change in its settings, without our state.
	// That only syncs, because a link could bring a person here who did not
	// choose to run the installation's jobs.
	ownerID := int64(0)
	if s.stateMatches(r, installStateCookie) {
		ownerID = user.ID
	}
	s.clearCookie(w, installStateCookie)

	ctx, cancel := contextWithTimeout(r, githubSyncTime)
	defer cancel()
	token, err := s.userGitHubToken(ctx, user.ID)
	if err != nil {
		s.failGitHub(w, r, "Could not read your GitHub authorization. Try again.", err)
		return
	}
	installations, err := s.github.Installations(ctx, token)
	if err != nil {
		s.failGitHub(w, r, "Could not verify the installation with GitHub.", err)
		return
	}
	at := slices.IndexFunc(installations, func(i githubclient.Installation) bool { return i.ID == installationID })
	if at < 0 {
		s.fail(w, r, http.StatusForbidden, "This installation does not belong to your GitHub account.")
		return
	}
	if err := s.syncInstallation(ctx, user.ID, ownerID, token, installations[at]); err != nil {
		s.failGitHub(w, r, "Could not read the repositories in this installation. Try again.", err)
		return
	}
	if err := s.store.AddAudit(ctx, user.ID, "installation_synced", installations[at].AccountLogin); err != nil {
		slog.Warn("audit installation failed", "error", err)
	}
	http.Redirect(w, r, s.homePage(), http.StatusFound)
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
