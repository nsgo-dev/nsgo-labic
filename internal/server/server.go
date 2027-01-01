// Package server serves the Labic control plane UI and API. It handles the
// GitHub sign-in flow, repository authorization and the audit trail.
package server

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/blob"
	"github.com/nsgo-dev/nsgo-labic/internal/buildhost"
	"github.com/nsgo-dev/nsgo-labic/internal/buildrunner"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/gcp"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/i18n"
	"github.com/nsgo-dev/nsgo-labic/internal/launcher"
	"github.com/nsgo-dev/nsgo-labic/internal/secretbox"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
	"github.com/nsgo-dev/nsgo-labic/internal/stripe"
)

//go:embed templates/*.html static/* scripts/*
var assets embed.FS

const (
	sessionCookie      = "labic_session"
	csrfCookie         = "labic_csrf"
	workspaceCookie    = "labic_workspace"
	loginStateCookie   = "labic_login_state"
	installStateCookie = "labic_install_state"
	signInReturnCookie = "labic_sign_in_return"
	stateTTL           = 10 * time.Minute
)

type Server struct {
	cfg              config.Config
	store            store.Store
	github           githubclient.Client
	gcp              gcp.Client
	box              *secretbox.Box
	now              func() time.Time
	pages            map[string]map[i18n.Lang]*template.Template
	specs            map[string]pageSpec
	docs             map[i18n.Lang][]siteDoc
	legal            map[i18n.Lang][]siteDoc
	handler          http.Handler
	agents           *agentHub
	enrollLimiter    *rateLimiter
	metricsLimiter   *rateLimiter
	logsLimiter      *rateLimiter
	formLimiter      *rateLimiter
	apiReadLimiter   *rateLimiter
	signInLimiter    *rateLimiter
	assignAckTimeout time.Duration

	// scheduleMu lets one scheduling pass run at a time. It is taken before jobMu.
	scheduleMu       sync.Mutex
	jobMu            sync.Mutex
	allocations      map[int64]map[string]int
	capacityDeclined map[int64]map[string]time.Time
	capacityRetry    time.Duration

	machines   *machinePool
	launcher   launcher.Launcher
	buildVault *secretbox.Vault
	packages   blob.Store
	stripe     *stripe.Client
	stripeMu   sync.Mutex
	// started is when this process began to listen to build runners.
	started time.Time
	// uploads holds the ids of builds whose package is being stored or checked.
	uploads sync.Map
	// working counts the work that a shutdown waits for, and stopping ends the launches before it.
	working   atomic.Int64
	stopping  atomic.Bool
	scheduler buildScheduler
	metrics   *metrics
	ready     readiness
	// outage belongs to the pass that checks builds. It is set while the database does not answer, and recovered is when it answered again.
	outage    bool
	recovered time.Time
	// budgetSaid belongs to the same pass.
	budgetSaid budgetLevels
	// redeliveries belongs to the maintenance loop.
	redeliveries redeliveries
	// mailer is nil when the deployment sends no mail.
	mailer      mailer
	pusher      pusher
	codeLimiter *rateLimiter
	codeWaits   codeWaits
	outbox      outboxPasses
	logWaits    logWaits
	// background runs work that outlives a request. Tests run it inline.
	background func(func())
}

func New(cfg config.Config, st store.Store, gh githubclient.Client, cloud gcp.Client, box *secretbox.Box) (*Server, error) {
	static, err := fs.Sub(assets, "static")
	if err != nil {
		return nil, err
	}
	limits := cfg.Agents
	if limits.MaxStreams <= 0 {
		limits.MaxStreams = config.DefaultAgentLimits().MaxStreams
	}
	if limits.EnrollPerMinute <= 0 {
		limits.EnrollPerMinute = config.DefaultAgentLimits().EnrollPerMinute
	}
	if limits.MetricsPerMinute <= 0 {
		limits.MetricsPerMinute = config.DefaultAgentLimits().MetricsPerMinute
	}
	s := &Server{
		cfg:              cfg,
		store:            st,
		github:           gh,
		gcp:              cloud,
		box:              box,
		now:              time.Now,
		started:          time.Now(),
		pages:            map[string]map[i18n.Lang]*template.Template{},
		specs:            map[string]pageSpec{},
		agents:           newAgentHub(limits.MaxStreams),
		enrollLimiter:    newRateLimiter(limits.EnrollPerMinute, agentBurst(limits.EnrollPerMinute), 4096),
		metricsLimiter:   newRateLimiter(limits.MetricsPerMinute, agentBurst(limits.MetricsPerMinute), 4096),
		logsLimiter:      newRateLimiter(120, 20, 4096),
		formLimiter:      newRateLimiter(60, 60, 16384),
		apiReadLimiter:   newRateLimiter(120, 120, 16384),
		signInLimiter:    newRateLimiter(10, 10, 16384),
		assignAckTimeout: agentAssignAckTimeout,
		allocations:      map[int64]map[string]int{},
		capacityDeclined: map[int64]map[string]time.Time{},
		capacityRetry:    30 * time.Second,
		codeLimiter:      newCodeLimiter(),
		machines:         newMachinePool(),
		metrics:          newMetrics(),
	}
	s.background = s.inGoroutine
	if err := s.loadPages(); err != nil {
		return nil, err
	}
	if cfg.Builds.Site != "" {
		if err := s.loadSite(); err != nil {
			return nil, err
		}
	}

	if len(cfg.Support.Pages) > 0 {
		if err := s.loadLegal(); err != nil {
			return nil, err
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.handleRoot)
	mux.HandleFunc("POST /language", s.handleLanguage)
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /readyz", s.handleReady)
	mux.HandleFunc("GET /login", s.handleLoginPage)
	mux.HandleFunc("GET /auth/start", s.handleAuthStart)
	mux.HandleFunc("GET /auth/callback", s.handleCallback)
	mux.HandleFunc("POST /logout", s.handleLogout)
	mux.HandleFunc("GET /repositories", s.handleRepositories)
	mux.HandleFunc("POST /repositories/activate", s.handleRepositoryActivate)
	mux.HandleFunc("POST /repositories/refresh", s.handleRefreshRepositories)
	mux.HandleFunc("POST /repositories/{id}/active", s.handleRepositoryActive)
	mux.HandleFunc("GET /install", s.handleInstall)
	mux.HandleFunc("GET /setup", s.handleSetup)
	mux.HandleFunc("GET /api/repos", s.handleReposAPI)
	mux.HandleFunc("GET /api/repos/{id}", s.handleRepoAPI)
	mux.HandleFunc("POST /api/v1/github/webhook", s.handleGitHubWebhook)
	if cfg.JobsEnabled {
		mux.HandleFunc("GET /dashboard", s.handleDashboard)
		mux.HandleFunc("GET /agents", s.handleAgentsPage)
		mux.HandleFunc("GET /groups", s.handleGroupsPage)
		mux.HandleFunc("GET /queue", s.handleQueuePage)
		mux.HandleFunc("GET /jobs", s.handleJobsPage)
		mux.HandleFunc("GET /events", s.handleEventsPage)
		mux.HandleFunc("GET /runners", s.handleRunners)
		mux.HandleFunc("GET /jobs/{id}", s.handleJobPage)
		mux.HandleFunc("GET /jobs/{id}/logs", s.handleJobLogsAPI)
		mux.HandleFunc("GET /install.sh", s.handleInstallSh)
		mux.HandleFunc("GET /install.ps1", s.handleInstallPs1)
		mux.HandleFunc("GET /labic-agent/{target}/labic-agent", s.handleAgentBinary)
		mux.HandleFunc("GET /labic-agent/{target}/sha256", s.handleAgentSha256)
		mux.HandleFunc("POST /agent-tokens", s.handleCreateAgentToken)
		mux.HandleFunc("POST /agent-groups", s.handleCreateAgentGroup)
		mux.HandleFunc("POST /agent-groups/targets", s.handleSetPoolGroup)
		mux.HandleFunc("POST /agent-groups/targets/{id}/delete", s.handleDeletePoolGroup)
		mux.HandleFunc("POST /agents/{id}/revoke", s.handleRevokeAgent)
		mux.HandleFunc("POST /agents/{id}/cleanup", s.handleAgentCleanup)
		mux.HandleFunc("POST /agents/{id}/cloud/stop", s.handleStopCloudHost)
		mux.HandleFunc("POST /agents/{id}/cloud/start", s.handleStartCloudHost)
		mux.HandleFunc("POST /agents/{id}/group", s.handleAssignAgentGroup)
		mux.HandleFunc("POST /agents/{id}/runners/{name}/cleanup", s.handleRunnerCleanup)
		mux.HandleFunc("GET /api/agents", s.handleAgentsAPI)
		mux.HandleFunc("POST /api/v1/agent-enroll", s.handleAgentEnroll)
		mux.HandleFunc("POST /api/v1/agents/metrics", s.handleAgentMetrics)
		mux.HandleFunc("GET /api/v1/agents/stream", s.handleAgentStream)
		mux.HandleFunc("POST /api/v1/agents/runners/prepare", s.handleRunnerPrepare)
		mux.HandleFunc("POST /api/v1/agents/runners/events", s.handleRunnerEvent)
		mux.HandleFunc("POST /api/v1/agents/runners/jobs", s.handleRunnerJobEvent)
		mux.HandleFunc("POST /api/v1/agents/runners/logs", s.handleRunnerLogs)
		mux.HandleFunc("POST /api/v1/agents/runners/remove", s.handleRunnerRemove)
	}
	if cfg.CloudEnabled {
		mux.HandleFunc("GET /cloud", s.handleCloudPage)
		mux.HandleFunc("POST /cloud/gcp", s.handleCreateCloudAccount)
		mux.HandleFunc("POST /cloud/gcp/{id}/update", s.handleUpdateCloudAccount)
		mux.HandleFunc("POST /cloud/gcp/{id}/revoke", s.handleRevokeCloudAccount)
		mux.HandleFunc("POST /cloud/gcp/{id}/hosts", s.handleProvisionCloudHost)
	}
	if cfg.Builds.Enabled {
		routeAppLinks(mux, cfg.Builds.Links)
		mux.HandleFunc("GET /builds", s.handleBuildsPage)
		mux.HandleFunc("POST /builds", s.handleCreateBuild)
		mux.HandleFunc("GET /builds/new", s.handleNewBuildPage)
		mux.HandleFunc("POST /builds/new", s.handleNewBuildPage)
		mux.HandleFunc("GET /triggers", s.handleTriggersPage)
		mux.HandleFunc("GET /releases", s.handleTriggersPage)
		mux.HandleFunc("POST /releases", s.handleEnableRelease)
		mux.HandleFunc("GET /signing", s.handleSigningPage)
		mux.HandleFunc("GET /builds/{id}", s.handleBuildPage)
		mux.HandleFunc("GET /builds/{id}/logs", s.handleBuildLogsAPI)
		mux.HandleFunc("POST /builds/{id}/cancel", s.handleCancelBuild)
		mux.HandleFunc("POST /builds/{id}/retry", s.handleRetryBuild)
		mux.HandleFunc("POST /builds/{id}/approve", s.handleDecision(true))
		mux.HandleFunc("POST /builds/{id}/reject", s.handleDecision(false))
		mux.HandleFunc("GET /builds/{id}/packages/{artifact}", s.handleDownloadArtifact)
		mux.HandleFunc("POST /builds/triggers", s.handleCreateTrigger)
		mux.HandleFunc("POST /builds/triggers/{id}/delete", s.handleDeleteTrigger)
		mux.HandleFunc("POST /triggers/delete", s.handleDeleteTriggers)
		mux.HandleFunc("POST /builds/secrets", s.handleSetBuildSecret)
		mux.HandleFunc("POST /builds/credentials", s.handleSetCredential)
		mux.HandleFunc("POST /builds/signing-refs", s.handleSetSigningRules)
		mux.HandleFunc("POST /builds/signing-approval", s.handleSigningApproval)
		mux.HandleFunc("POST /builds/signing-pause", s.handlePauseSigning)
		mux.HandleFunc("POST /builds/secrets/{id}/delete", s.handleDeleteBuildSecret)
		mux.HandleFunc("POST /builds/secrets/{id}/targets", s.handleSetSecretScope)
		mux.HandleFunc("POST "+buildhost.SyncPath, s.handleBuildHostSync)
		if len(cfg.Builds.Publishers) > 0 {
			mux.HandleFunc("POST /publish/claim", s.handlePublisher)
			mux.HandleFunc("POST /publish/finish", s.handlePublisher)
		}
		mux.HandleFunc("POST /workspace/hosts", s.handleCreateBuildHost)
		mux.HandleFunc("POST /workspace/hosts/{id}/revoke", s.handleRevokeBuildHost)
		mux.HandleFunc("GET "+cloudapi.AuthorizePath, s.handleAuthorizePage)
		mux.HandleFunc("POST "+cloudapi.AuthorizePath, s.handleAuthorize)
		mux.HandleFunc("GET "+cloudapi.PairPath, s.handlePairPage)
		mux.HandleFunc("GET /devices", s.handleDevicesPage)
		mux.HandleFunc("POST /devices/pair", s.handleCreatePairingCode)
		mux.HandleFunc("POST /devices/{id}/revoke", s.handleEndSignIn)
		s.routeAPI(mux)
		mux.HandleFunc("GET /billing", s.handleBillingPage)
		mux.HandleFunc("GET /workspace", s.handleWorkspacePage)
		mux.HandleFunc("GET /workspace/audit.csv", s.handleWorkspaceAuditCSV)
		mux.HandleFunc("POST /workspaces", s.handleCreateWorkspace)
		mux.HandleFunc("POST /workspace/switch", s.handleSwitchWorkspace)
		mux.HandleFunc("POST /workspace/name", s.handleRenameWorkspace)
		mux.HandleFunc("POST /workspace/members/{id}/role", s.handleMemberRole)
		mux.HandleFunc("POST /workspace/members/{id}/remove", s.handleRemoveMember)
		mux.HandleFunc("POST /workspace/invitations", s.handleInvite)
		mux.HandleFunc("POST /workspace/invitations/{id}/delete", s.handleDeleteInvitation)
		mux.HandleFunc("POST /workspace/repositories/{id}/delete", s.handleDeleteWorkspaceRepository)
		mux.HandleFunc("POST /workspace/repositories/{id}/commit-statuses", s.handleCommitStatuses)
		mux.HandleFunc("POST /workspace/source-repositories", s.handleAllowSource)
		mux.HandleFunc("POST /workspace/source-repositories/delete", s.handleDisallowSource)
		mux.HandleFunc("POST /workspace/email", s.handleSetEmail)
		mux.HandleFunc("POST /workspace/email/confirm", s.handleConfirmEmail)
		mux.HandleFunc("POST /workspace/email/choices", s.handleMailChoices)
		mux.HandleFunc("POST /workspace/email/delete", s.handleDeleteEmail)
		mux.HandleFunc("POST /workspace/convert", s.handleConvertWorkspace)
		mux.HandleFunc("GET /workspace/export", s.handleWorkspaceExport)
		mux.HandleFunc("GET /workspace/delete", s.handleDeleteWorkspacePage)
		mux.HandleFunc("POST /workspace/delete", s.handleDeleteWorkspace)
		mux.HandleFunc("GET /account", s.handleAccountPage)
		mux.HandleFunc("POST /account/delete", s.handleDeleteAccount)
		if cfg.Builds.TermsVersion != "" {
			mux.HandleFunc("GET /terms", s.handleTermsPage)
			mux.HandleFunc("POST /terms", s.handleAcceptTerms)
		}
		mux.HandleFunc("POST /invitations/{id}/accept", s.handleAcceptInvitation)
		mux.HandleFunc("POST /invitations/{id}/decline", s.handleDeclineInvitation)
		if cfg.Builds.StripeKey != "" {
			mux.HandleFunc("POST /billing/plan", s.handlePlanCheckout)
			mux.HandleFunc("POST /billing/credits", s.handleCreditCheckout)
			mux.HandleFunc("POST /billing/manage", s.handlePlanPortal)
			mux.HandleFunc("POST /api/v1/stripe/webhook", s.handleStripeWebhook)
		}
		mux.HandleFunc("POST "+buildrunner.ClaimPath, s.handleBuildClaim)
		mux.HandleFunc("POST "+buildrunner.LogsPath, s.handleBuildLogs)
		mux.HandleFunc("POST "+buildrunner.StartPath, s.handleBuildStart)
		mux.HandleFunc("POST "+buildrunner.UploadPath, s.handleBuildUpload)
		mux.HandleFunc("POST "+buildrunner.CommitPath, s.handleBuildCommit)
		mux.HandleFunc("PUT "+buildrunner.ArtifactPath, s.handleBuildArtifact)
		mux.HandleFunc("POST "+buildrunner.FinishPath, s.handleBuildFinish)
	}
	if cfg.Builds.Site != "" {
		mux.HandleFunc("GET /pricing", s.handlePricing)
		for _, lang := range i18n.All {
			if lang != i18n.English {
				mux.HandleFunc("GET "+lang.Path()+"/{$}", inLanguage(lang, s.handleHome))
				mux.HandleFunc("GET "+lang.Path()+"/pricing", inLanguage(lang, s.handlePricing))
				mux.HandleFunc("GET "+lang.Path()+"/docs", inLanguage(lang, s.handleDocs))
				mux.HandleFunc("GET "+lang.Path()+"/docs/{page}", inLanguage(lang, s.handleDocs))
			}
		}
		mux.HandleFunc("GET /docs", s.handleDocs)
		mux.HandleFunc("GET /docs/{page}", s.handleDocs)
	}
	if len(s.legal) > 0 {
		mux.HandleFunc("GET "+config.LegalPath+"{page}", s.handleLegal)
		for _, lang := range i18n.All {
			if lang != i18n.English {
				mux.HandleFunc("GET "+lang.Path()+config.LegalPath+"{page}", inLanguage(lang, s.handleLegal))
			}
		}
	}
	mux.Handle("GET /static/", serveStatic(static))

	s.handler = s.observe(securityHeaders(mux, s.secureCookies()))
	return s, nil
}

func (s *Server) Handler() http.Handler { return s.handler }

// agentBurst keeps a burst of two for low rates and scales it with high rates,
// so a high configured limit does not behave like a low one.
func agentBurst(perMinute int) int {
	if perMinute > 4 {
		return perMinute / 2
	}
	return 2
}

func securityHeaders(next http.Handler, https bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy",
			"default-src 'self'; img-src 'self'; style-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		if https {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

type pageData struct {
	Brand string
	// Path is the page itself, to come back to after a change of the language.
	Path string
	// Title is the text of the browser's tab, without the brand. The page's own title stands for an empty one.
	Title string
	// Styles are the style sheets of the page besides app.css.
	Styles []string
	// Shell is set by render for a signed-in person.
	Shell   *shellView
	Edition string
	User    *store.User
	operatorPages
	Repos         []store.Repository
	CloudEnabled  bool
	BuildsEnabled bool
	JobsEnabled   bool
	CommitStatus  bool
	// Home is where the brand in the navigation leads.
	Home string
	// Apple is the state of Apple targets on the platform: config.AppleOff, AppleWaitlist or AppleOn.
	Apple        string
	Support      supportView
	BuildsPage   *buildsView
	NewBuild     *newBuildView
	TriggersPage *triggersView
	SigningPage  *signingView
	// BuildPause says why all builds wait. It is empty when they do not.
	BuildPause    string
	Build         *buildView
	WorkspacePage *workspaceView
	BillingPage   *billingView
	AccountPage   *accountView
	Repositories  *repositoriesView
	WorkspaceExit *workspaceExitView
	TermsPage     *termsView
	// TermsVersion is what a purchase accepts. It is empty when the server asks for nothing.
	TermsVersion string
	Site         *siteView
	Consent      *consentView
	DevicesPage  *devicesView
	ActiveNav    string
	CSRF         string
	Message      string
	// Fix is what a person can do about the message of an error page.
	Fix    pageLink
	Status int
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, page string, data pageData) {
	lang := s.languageOf(r)
	spec := s.specs[page]
	if spec.operator {
		// The pages for operators of runners are in English only.
		lang = i18n.English
	}
	tmpl, ok := s.pages[page][lang]
	if !ok {
		http.Error(w, "unknown page", http.StatusInternalServerError)
		return
	}
	data.Brand = s.cfg.Brand
	data.Edition = string(s.cfg.Edition)
	data.CloudEnabled = s.cfg.CloudEnabled
	data.BuildsEnabled, data.JobsEnabled = s.cfg.Builds.Enabled, s.cfg.JobsEnabled
	data.CommitStatus, data.Apple, data.TermsVersion = s.cfg.Builds.CommitStatus, s.cfg.Builds.Apple, s.cfg.Builds.TermsVersion
	data.Home, data.Support = s.homePage(), s.support()
	if data.Title == "" {
		data.Title = spec.title
	}
	data.Title, data.Path = lang.T(data.Title), pagePath(r)
	data.Styles = append(data.Styles, spec.styles...)
	if data.User != nil && data.Site == nil && !spec.alone {
		data.Shell = s.shellOf(r, *data.User, spec.operator)
	}
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "layout", data); err != nil {
		slog.Error("render page failed", "page", page, "error", err)
		http.Error(w, "render error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if data.Status != 0 {
		w.WriteHeader(data.Status)
	}
	w.Write(buf.Bytes())
}

// fail shows an error page. A signed-in user keeps the navigation around it.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, status int, message string) {
	s.failWith(w, r, status, message, pageLink{})
}

func (s *Server) failWith(w http.ResponseWriter, r *http.Request, status int, message string, fix pageLink) {
	data := pageData{Status: status, Message: message, Fix: fix, CSRF: s.csrfToken(r)}
	if user, ok := s.currentUser(r); ok {
		data.User = &user
	}
	s.render(w, r, "error", data)
}

func randomToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (s *Server) secureCookies() bool {
	return strings.HasPrefix(s.cfg.BaseURL, "https://")
}

func (s *Server) setCookie(w http.ResponseWriter, name, value string, maxAge int, httpOnly bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: httpOnly,
		Secure:   s.secureCookies(),
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) clearCookie(w http.ResponseWriter, name string) {
	s.setCookie(w, name, "", -1, true)
}

func (s *Server) csrfToken(r *http.Request) string {
	cookie, err := r.Cookie(csrfCookie)
	if err != nil {
		return ""
	}
	return cookie.Value
}

func (s *Server) ensureCSRF(w http.ResponseWriter, r *http.Request) string {
	if token := s.csrfToken(r); token != "" {
		return token
	}
	token, err := randomToken()
	if err != nil {
		return ""
	}
	s.setCookie(w, csrfCookie, token, int((7 * 24 * time.Hour).Seconds()), true)
	return token
}

func (s *Server) validCSRF(r *http.Request) bool {
	cookie, err := r.Cookie(csrfCookie)
	if err != nil || cookie.Value == "" {
		return false
	}
	form := r.PostFormValue("csrf")
	return subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(form)) == 1
}

func (s *Server) newState() (string, error) {
	nonce, err := randomToken()
	if err != nil {
		return "", err
	}
	expiry := s.now().Add(stateTTL).Unix()
	return nonce + "." + strconv.FormatInt(expiry, 10) + "." + s.signState(nonce, expiry), nil
}

func (s *Server) signState(nonce string, expiry int64) string {
	return stateSignature(s.cfg.SecretKey, nonce, expiry)
}

func stateSignature(key []byte, nonce string, expiry int64) string {
	mac := hmac.New(sha256.New, key)
	fmt.Fprintf(mac, "%s.%d", nonce, expiry)
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) validState(value string) bool {
	parts := strings.Split(value, ".")
	if len(parts) != 3 {
		return false
	}
	expiry, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || s.now().Unix() > expiry {
		return false
	}
	return slices.ContainsFunc(append([][]byte{s.cfg.SecretKey}, s.cfg.OldSecretKeys...), func(key []byte) bool {
		return hmac.Equal([]byte(stateSignature(key, parts[0], expiry)), []byte(parts[2]))
	})
}

func (s *Server) stateMatches(r *http.Request, cookieName string) bool {
	cookie, err := r.Cookie(cookieName)
	if err != nil || cookie.Value == "" {
		return false
	}
	query := r.URL.Query().Get("state")
	return subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(query)) == 1 && s.validState(cookie.Value)
}

func (s *Server) currentUser(r *http.Request) (store.User, bool) {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil || cookie.Value == "" {
		return store.User{}, false
	}
	session, err := s.store.SessionByHash(r.Context(), hashToken(cookie.Value))
	if err != nil {
		return store.User{}, false
	}
	if !session.ExpiresAt.After(s.now()) {
		_ = s.store.DeleteSession(r.Context(), session.TokenHash)
		return store.User{}, false
	}
	user, err := s.store.UserByID(r.Context(), session.UserID)
	if err != nil || s.stillAdmitted(r.Context(), user) != nil {
		return store.User{}, false
	}
	return user, true
}

func (s *Server) createSession(w http.ResponseWriter, r *http.Request, userID int64) error {
	raw, err := randomToken()
	if err != nil {
		return err
	}
	if _, err := s.store.CreateSession(r.Context(), userID, hashToken(raw), s.now().Add(s.cfg.SessionTTL)); err != nil {
		return err
	}
	s.setCookie(w, sessionCookie, raw, int(s.cfg.SessionTTL.Seconds()), true)
	s.ensureCSRF(w, r)
	_ = s.store.DeleteExpiredSessions(r.Context(), s.now())
	return nil
}
