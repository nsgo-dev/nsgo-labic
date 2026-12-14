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
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/gcp"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/secretbox"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

//go:embed templates/*.html static/*
var assets embed.FS

const (
	sessionCookie      = "labic_session"
	csrfCookie         = "labic_csrf"
	loginStateCookie   = "labic_login_state"
	installStateCookie = "labic_install_state"
	stateTTL           = 10 * time.Minute
)

type Server struct {
	cfg     config.Config
	store   store.Store
	github  githubclient.Client
	gcp     gcp.Client
	box     *secretbox.Box
	now     func() time.Time
	pages   map[string]*template.Template
	handler http.Handler

	hub            *streamHub
	conns          *connLimiter
	authFailures   *fixedWindow
	globalFailures *fixedWindow
	reports        *fixedWindow
	closeOnce      sync.Once
	closed         chan struct{}
}

func New(cfg config.Config, st store.Store, gh githubclient.Client, cloud gcp.Client, box *secretbox.Box) (*Server, error) {
	static, err := fs.Sub(assets, "static")
	if err != nil {
		return nil, err
	}
	s := &Server{
		cfg:    cfg,
		store:  st,
		github: gh,
		gcp:    cloud,
		box:    box,
		now:    time.Now,
		pages:  map[string]*template.Template{},
	}
	s.cfg.Limits = s.cfg.Limits.WithDefaults()
	s.hub = newStreamHub()
	s.conns = newConnLimiter(s.cfg.Limits.MaxStreams, s.cfg.Limits.MaxStreamsPerIP)
	clock := func() time.Time { return s.now() }
	s.authFailures = newFixedWindow(s.cfg.Limits.AuthFailuresPerMinute, time.Minute, clock)
	s.globalFailures = newFixedWindow(s.cfg.Limits.GlobalAuthFailuresPerMinute, time.Minute, clock)
	s.reports = newFixedWindow(1, s.cfg.Limits.TelemetryMinInterval, clock)
	s.closed = make(chan struct{})
	for _, name := range []string{"login", "dashboard", "runner", "machine", "error"} {
		page, err := template.ParseFS(assets, "templates/layout.html", "templates/"+name+".html")
		if err != nil {
			return nil, fmt.Errorf("parse %s template: %w", name, err)
		}
		s.pages[name] = page
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.handleRoot)
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /login", s.handleLoginPage)
	mux.HandleFunc("GET /auth/start", s.handleAuthStart)
	mux.HandleFunc("GET /auth/callback", s.handleCallback)
	mux.HandleFunc("POST /logout", s.handleLogout)
	mux.HandleFunc("GET /dashboard", s.handleDashboard)
	mux.HandleFunc("GET /install", s.handleInstall)
	mux.HandleFunc("GET /setup", s.handleSetup)
	mux.HandleFunc("GET /api/repos", s.handleReposAPI)
	mux.HandleFunc("GET /api/repos/{id}", s.handleRepoAPI)
	mux.HandleFunc("POST /runners", s.handleCreateRunner)
	mux.HandleFunc("POST /machines", s.handleCreateMachine)
	mux.HandleFunc("POST /machines/{id}/revoke", s.handleRevokeMachine)
	mux.HandleFunc("POST /machines/{id}/group", s.handleAssignMachineGroup)
	mux.HandleFunc("POST /groups", s.handleCreateGroup)
	mux.HandleFunc("GET /api/v1/machines/stream", s.handleMachineStream)
	mux.HandleFunc("POST /api/v1/machines/specs", s.handleMachineSpecs)
	mux.HandleFunc("POST /api/v1/machines/telemetry", s.handleMachineTelemetry)
	mux.HandleFunc("POST /api/v1/machines/heartbeat", s.handleMachineHeartbeat)
	mux.HandleFunc("POST /api/v1/machines/jobs", s.handleMachineClaim)
	if cfg.CloudEnabled {
		mux.HandleFunc("POST /cloud/gcp", s.handleCreateCloudAccount)
		mux.HandleFunc("POST /cloud/gcp/{id}/revoke", s.handleRevokeCloudAccount)
	}
	mux.HandleFunc("POST /machines/{id}/cleanup", s.handleMachineCleanup)
	mux.HandleFunc("POST /runners/{id}/revoke", s.handleRevokeRunner)
	mux.HandleFunc("POST /api/v1/enroll", s.handleEnroll)
	mux.HandleFunc("POST /api/v1/runners/{id}/heartbeat", s.handleHeartbeat)
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))

	s.handler = securityHeaders(mux)
	return s, nil
}

func (s *Server) Handler() http.Handler { return s.handler }

// Close ends every open agent stream. The caller runs it before the HTTP
// server shuts down, because net/http no longer tracks hijacked connections.
func (s *Server) Close() {
	s.closeOnce.Do(func() {
		s.hub.closeAll()
		close(s.closed)
	})
}

// clientIP returns the address used for rate limits. Forwarded headers are
// trusted only when the operator sets LABIC_TRUST_FORWARDED_FOR behind a proxy
// that overwrites them.
func (s *Server) clientIP(r *http.Request) string {
	if s.cfg.Limits.TrustForwardedFor {
		if forwarded := r.Header.Get("X-Forwarded-For"); forwarded != "" {
			first, _, _ := strings.Cut(forwarded, ",")
			if first = strings.TrimSpace(first); first != "" {
				return first
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy",
			"default-src 'self'; img-src 'self'; style-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		next.ServeHTTP(w, r)
	})
}

type pageData struct {
	Brand          string
	Edition        string
	User           *store.User
	Installations  []store.Installation
	Repos          []store.Repository
	Events         []store.AuditEvent
	Runners        []store.Runner
	Runner         *store.Runner
	Machines       []store.Machine
	Agents         []agentRow
	Groups         []store.AgentGroup
	CloudAccounts  []store.CloudAccount
	CloudEnabled   bool
	Balance        int64
	PlatformOS     []string
	Machine        *store.Machine
	MachineToken   string
	MachineCommand string
	Token          string
	AgentCommand   string
	MaxActive      int
	CSRF           string
	Message        string
	Status         int
}

func (s *Server) render(w http.ResponseWriter, page string, data pageData) {
	data.Brand = s.cfg.Brand
	data.Edition = string(s.cfg.Edition)
	data.CloudEnabled = s.cfg.CloudEnabled
	tmpl, ok := s.pages[page]
	if !ok {
		http.Error(w, "unknown page", http.StatusInternalServerError)
		return
	}
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "layout", data); err != nil {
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

func (s *Server) fail(w http.ResponseWriter, r *http.Request, status int, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	data := pageData{Status: status, Message: message, CSRF: s.csrfToken(r)}
	if tmpl, ok := s.pages["error"]; ok {
		data.Brand = s.cfg.Brand
		if err := tmpl.ExecuteTemplate(w, "layout", data); err == nil {
			return
		}
	}
	http.Error(w, message, status)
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
	mac := hmac.New(sha256.New, s.cfg.SecretKey)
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
	expected := s.signState(parts[0], expiry)
	return hmac.Equal([]byte(expected), []byte(parts[2]))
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
	if err != nil {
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
