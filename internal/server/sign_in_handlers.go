package server

import (
	"html/template"
	"net/http"
	"net/url"
	"strings"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// consentView is the page that asks a person to let a client in.
type consentView struct {
	Login  string
	UserID string
	Client string
	Device string
	Scopes []string
	// Local is set when the code goes to a program on the computer of the browser.
	Local bool
	// Request carries what the client asked for to the answer of the page, which checks it again.
	Request string
}

// scopeWords says what a scope lets a client do.
var scopeWords = map[cloudapi.Scope]string{
	cloudapi.ScopeRead:     "See your workspaces, builds, logs and packages",
	cloudapi.ScopeBuild:    "Start, repeat and cancel builds",
	cloudapi.ScopeApprove:  "Approve builds",
	cloudapi.ScopeRelease:  "Connect signing and enable automatic publishing for your projects",
	cloudapi.ScopeManage:   "Manage members and signing",
	cloudapi.ScopeAccount:  "Manage your account and signed-in devices",
	cloudapi.ScopeOperator: "Operate this server: see its machines, stop builds and suspend workspaces, for 12 hours",
}

func scopeTexts(scopes []cloudapi.Scope) []string {
	return apiAll(scopes, func(scope cloudapi.Scope) string { return scopeWords[scope] })
}

func (s *Server) handleAuthorizePage(w http.ResponseWriter, r *http.Request) {
	in, err := readSignIn(r.URL.Query())
	if err != nil {
		s.buildFailure(w, r, "Could not read the sign-in request.", err)
		return
	}
	user, ok := s.currentUser(r)
	if !ok {
		s.startSignIn(w, r, in.query())
		return
	}
	if err := s.mayGrant(user, in.Scopes); err != nil {
		s.buildFailure(w, r, "Could not read the sign-in request.", err)
		return
	}
	pending, err := s.termsPending(r.Context(), user)
	if err != nil {
		s.buildFailure(w, r, "Could not load your account. Try again.", err)
		return
	}
	if pending {
		s.setCookie(w, signInReturnCookie, in.query(), int(stateTTL.Seconds()), true)
		http.Redirect(w, r, "/terms", http.StatusSeeOther)
		return
	}
	// The answer of the form leads to the client, and form-action covers that too.
	target := strings.TrimSuffix(in.Redirect, "/auth")
	allowFormRedirect(w, target)
	s.render(w, r, "authorize", pageData{Status: http.StatusOK, CSRF: s.ensureCSRF(w, r), Consent: &consentView{
		Login: user.Login, UserID: apiID(user.ID), Client: clientName(in.Client), Device: in.Device, Scopes: scopeTexts(in.Scopes),
		Local: in.Client == cloudapi.ClientCLI, Request: in.query(),
	}})
}

func (s *Server) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	user, ok := s.buildUser(w, r)
	if !ok {
		return
	}
	query, err := url.ParseQuery(r.PostFormValue("request"))
	if err != nil {
		query = url.Values{}
	}
	in, err := readSignIn(query)
	if err != nil {
		s.buildFailure(w, r, "Could not read the sign-in request.", err)
		return
	}
	if r.PostFormValue("user") != apiID(user.ID) {
		s.fail(w, r, http.StatusConflict, "You are signed in as "+user.Login+" now. Start again in the app or tool.")
		return
	}
	answer := url.Values{"state": {in.State}}
	if r.PostFormValue("answer") == "allow" {
		code, err := s.grantSignIn(r.Context(), user, in)
		if err != nil {
			s.buildFailure(w, r, "Could not finish the sign-in.", err)
			return
		}
		answer.Set("code", code)
	} else {
		answer.Set("error", "access_denied")
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, in.Redirect+"?"+answer.Encode(), http.StatusSeeOther)
}

// signInReturn removes the request that waits for the sign-in at GitHub or for the terms and returns its page, or "".
func (s *Server) signInReturn(w http.ResponseWriter, r *http.Request) string {
	cookie, err := r.Cookie(signInReturnCookie)
	if err != nil || cookie.Value == "" {
		return ""
	}
	s.clearCookie(w, signInReturnCookie)
	query, err := url.ParseQuery(cookie.Value)
	if err != nil {
		return ""
	}
	in, err := readSignIn(query)
	if err != nil {
		return ""
	}
	return cloudapi.AuthorizePath + "?" + in.query()
}

// devicesView is the page with the sign-ins of apps and tools.
type devicesView struct {
	Devices []deviceRow
	// Code and Link are shown once, right after they were made.
	Code string
	Link string
	// QR is Link for the camera of a phone.
	QR template.HTML
	// Minutes is how long they work.
	Minutes int
}

type deviceRow struct {
	cloudapi.TokenInfo
	Kind string
}

// Phone tells the app from the command line tool.
func (d deviceRow) Phone() bool { return d.Client == cloudapi.ClientApp }

func (s *Server) handleDevicesPage(w http.ResponseWriter, r *http.Request) {
	if user, ok := s.buildUser(w, r); ok {
		s.renderDevices(w, r, user, "")
	}
}

func (s *Server) renderDevices(w http.ResponseWriter, r *http.Request, user store.User, code string) {
	tokens, err := s.signIns(r.Context(), user, 0)
	if err != nil {
		s.buildFailure(w, r, "Could not load your devices.", err)
		return
	}
	view := &devicesView{Code: code, Minutes: int(pairingCodeTTL.Minutes())}
	if code != "" {
		view.Link = cloudapi.PairingURL(s.cfg.BaseURL, code)
		if view.QR, err = qrImage(view.Link, "QR code with the pairing address"); err != nil {
			s.buildFailure(w, r, "Could not draw the code.", err)
			return
		}
	}
	view.Devices = apiAll(tokens, func(t cloudapi.TokenInfo) deviceRow { return deviceRow{t, clientName(t.Client)} })
	s.render(w, r, "devices", pageData{Status: http.StatusOK, User: &user, ActiveNav: "devices", CSRF: s.ensureCSRF(w, r), DevicesPage: view})
}

func (s *Server) handleCreatePairingCode(w http.ResponseWriter, r *http.Request) {
	user, ok := s.buildUser(w, r)
	if !ok {
		return
	}
	code, err := s.createPairingCode(r.Context(), user)
	if err != nil {
		s.buildFailure(w, r, "Could not create a code.", err)
		return
	}
	s.renderDevices(w, r, user, code)
}

func (s *Server) handleEndSignIn(w http.ResponseWriter, r *http.Request) {
	user, ok := s.buildUser(w, r)
	if !ok {
		return
	}
	// Ending it twice, in two tabs or in the app meanwhile, is what the person wanted.
	if err := s.endSignIn(r.Context(), user, r.PathValue("id")); err != nil && cloudapi.CodeOf(err) != cloudapi.CodeNotFound {
		s.buildFailure(w, r, "Could not sign the device out.", err)
		return
	}
	http.Redirect(w, r, "/devices", http.StatusSeeOther)
}

// handlePairPage is for people who open a pairing address in a browser. The code stays there: browsers do not send what follows the "#".
func (s *Server) handlePairPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, "pair", pageData{Status: http.StatusOK})
}

func (s *Server) apiExchangeCode(r *http.Request) (any, error) {
	if err := allowed(s.signInLimiter, s.clientNetwork(r)); err != nil {
		return nil, err
	}
	in, err := readAPI[cloudapi.TokenRequest](r)
	if err != nil {
		return nil, err
	}
	return s.exchangeCode(r.Context(), in)
}

func (s *Server) apiPair(r *http.Request) (any, error) {
	if err := allowed(s.signInLimiter, s.clientNetwork(r)); err != nil {
		return nil, err
	}
	in, err := readAPI[cloudapi.PairRequest](r)
	if err != nil {
		return nil, err
	}
	return s.pair(r.Context(), in)
}

func (s *Server) apiMe(r *http.Request, caller apiCaller) (any, error) {
	return s.currentAccount(r.Context(), caller.user)
}

// apiDeleteMe needs no typed name, because the client asks its person before.
func (s *Server) apiDeleteMe(r *http.Request, caller apiCaller) (any, error) {
	ctx, cancel := contextWithTimeout(r, exitTime)
	defer cancel()
	return struct{}{}, s.deleteAccount(ctx, caller.user, caller.user.Login)
}

func (s *Server) apiTokens(r *http.Request, caller apiCaller) (any, error) {
	tokens, err := s.signIns(r.Context(), caller.user, caller.token.ID)
	return cloudapi.Page[cloudapi.TokenInfo]{Items: tokens}, err
}

func (s *Server) apiRevokeToken(r *http.Request, caller apiCaller) (any, error) {
	return struct{}{}, s.endSignIn(r.Context(), caller.user, r.PathValue("id"))
}

func (s *Server) apiSignOut(r *http.Request, caller apiCaller) (any, error) {
	return struct{}{}, s.endSignIn(r.Context(), caller.user, apiID(caller.token.ID))
}

func (s *Server) apiPutDevice(r *http.Request, caller apiCaller) (any, error) {
	in, err := readAPI[cloudapi.Device](r)
	if err != nil {
		return nil, err
	}
	return struct{}{}, s.saveDevice(r.Context(), caller, r.PathValue("id"), in)
}

func (s *Server) apiDeleteDevice(r *http.Request, caller apiCaller) (any, error) {
	return struct{}{}, s.removeDevice(r.Context(), caller.user, r.PathValue("id"))
}
