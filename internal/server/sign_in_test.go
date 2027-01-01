package server

import (
	"bytes"
	"context"
	"errors"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/cloudapi/webpush"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

var (
	consentRequest = regexp.MustCompile(`name="request" value="([^"]*)"`)
	consentUser    = regexp.MustCompile(`name="user" value="([^"]*)"`)
	pairingCode    = regexp.MustCompile(`class="pair-code">([^<]+)<`)
)

func newSignInHarness(t *testing.T) *buildHarness {
	t.Helper()
	h := newBuildHarness(t, "", "")
	h.app.now = func() time.Time { return h.clock }
	return h
}

func (h *harness) api(token string) *cloudapi.Client {
	return cloudapi.New(h.server.URL, cloudapi.Options{Token: token})
}

// signInPath returns the page of a sign-in on this server.
func signInPath(auth *cloudapi.Authorization, redirect string) string { return auth.URL("", redirect) }

// answer submits the consent page and returns where that leads.
func (h *harness) answer(t *testing.T, path, answer string) *http.Response {
	t.Helper()
	resp, body := h.get(t, path)
	request, user := consentRequest.FindStringSubmatch(body), consentUser.FindStringSubmatch(body)
	if resp.StatusCode != http.StatusOK || request == nil || user == nil {
		t.Fatalf("consent page = %d %s", resp.StatusCode, body)
	}
	return h.postForm(t, cloudapi.AuthorizePath, url.Values{
		"csrf": {h.cookie(t, csrfCookie)}, "user": {user[1]}, "request": {html.UnescapeString(request[1])}, "answer": {answer},
	})
}

// allow lets a client in and returns what it exchanges for a token.
func (h *harness) allow(t *testing.T, auth *cloudapi.Authorization, redirect string) cloudapi.TokenRequest {
	t.Helper()
	resp := h.answer(t, signInPath(auth, redirect), "allow")
	location := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(location, redirect+"?") {
		t.Fatalf("allow = %d %q", resp.StatusCode, location)
	}
	request, err := auth.Exchange(location)
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func (h *harness) signInApp(t *testing.T, device string, scopes ...cloudapi.Scope) cloudapi.Token {
	t.Helper()
	if len(scopes) == 0 {
		scopes = cloudapi.AppScopes
	}
	token, err := h.api("").ExchangeCode(t.Context(), h.allow(t, cloudapi.NewAuthorization(cloudapi.ClientApp, device, scopes), cloudapi.AppRedirect))
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func wantCode(t *testing.T, what string, err error, code cloudapi.Code) {
	t.Helper()
	if got := cloudapi.CodeOf(err); got != code {
		t.Errorf("%s: got %q (%v), want %q", what, got, err, code)
	}
}

func TestSignInThroughTheBrowser(t *testing.T) {
	h := newSignInHarness(t)
	auth := cloudapi.NewAuthorization(cloudapi.ClientApp, "Alice's phone", cloudapi.AppScopes)
	request := h.allow(t, auth, cloudapi.AppRedirect)
	token, err := h.api("").ExchangeCode(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if token.User.Login != "alice" || !slices.Equal(token.Scopes, cloudapi.AppScopes) || !token.ExpiresAt.Equal(h.clock.Add(90*24*time.Hour)) {
		t.Fatalf("token of %+v with %v until %s", token.User, token.Scopes, token.ExpiresAt)
	}
	_, err = h.api("").ExchangeCode(t.Context(), request)
	wantCode(t, "a code used twice", err, cloudapi.CodeUnauthenticated)

	me, err := h.api(token.Token).Me(t.Context())
	if err != nil || me.User != token.User || len(me.Workspaces) != 1 || me.Workspaces[0].ID != apiID(h.workspaceID) || me.Invitations == nil || me.Operator {
		t.Fatalf("me = %+v, %v", me, err)
	}
	tokens, err := h.api(token.Token).Tokens(t.Context())
	if err != nil || len(tokens.Items) != 1 || tokens.Items[0].Name != "Alice's phone" || tokens.Items[0].Client != cloudapi.ClientApp || !tokens.Items[0].Current {
		t.Fatalf("tokens = %+v, %v", tokens, err)
	}
	if _, body := h.get(t, "/devices"); !strings.Contains(body, "Alice&#39;s phone") {
		t.Fatal("the devices page does not show the sign-in")
	}

	resp := h.answer(t, signInPath(auth, cloudapi.AppRedirect), "deny")
	if _, err := auth.Exchange(resp.Header.Get("Location")); !errors.Is(err, cloudapi.ErrAccessDenied) {
		t.Fatalf("deny leads to %q: %v", resp.Header.Get("Location"), err)
	}
}

func TestSignInCodeBelongsToOneRequest(t *testing.T) {
	h := newSignInHarness(t)
	auth := cloudapi.NewAuthorization(cloudapi.ClientCLI, "", []cloudapi.Scope{cloudapi.ScopeRead})
	const redirect = "http://127.0.0.1:4711"
	for name, change := range map[string]func(*cloudapi.TokenRequest){
		"wrong verifier": func(in *cloudapi.TokenRequest) { in.Verifier = "another" },
		"no verifier":    func(in *cloudapi.TokenRequest) { in.Verifier = "" },
		"other client":   func(in *cloudapi.TokenRequest) { in.Client = cloudapi.ClientApp },
		"other redirect": func(in *cloudapi.TokenRequest) { in.RedirectURI = "http://127.0.0.1:4712" },
	} {
		request := h.allow(t, auth, redirect)
		stolen := request
		change(&stolen)
		_, err := h.app.exchangeCode(t.Context(), stolen)
		wantCode(t, name, err, cloudapi.CodeUnauthenticated)
		_, err = h.app.exchangeCode(t.Context(), request)
		wantCode(t, name+", then the right one", err, cloudapi.CodeUnauthenticated)
	}
	request := h.allow(t, auth, redirect)
	_, err := h.app.pair(t.Context(), cloudapi.PairRequest{Code: request.Code, Client: cloudapi.ClientApp})
	wantCode(t, "a sign-in code used for pairing", err, cloudapi.CodeUnauthenticated)
	h.clock = h.clock.Add(time.Minute + time.Second)
	_, err = h.app.exchangeCode(t.Context(), request)
	wantCode(t, "an old code", err, cloudapi.CodeUnauthenticated)
	if token, err := h.app.exchangeCode(t.Context(), h.allow(t, auth, redirect)); err != nil || len(token.Scopes) != 1 {
		t.Fatalf("the right request: %v", err)
	}
}

// TestSignInRequestIsChecked also proves that a wrong request never leads anywhere, because its address could belong to someone else.
func TestSignInRequestIsChecked(t *testing.T) {
	h := newSignInHarness(t)
	right, err := url.ParseQuery(strings.TrimPrefix(signInPath(cloudapi.NewAuthorization(cloudapi.ClientApp, "Phone", cloudapi.AppScopes), cloudapi.AppRedirect), cloudapi.AuthorizePath+"?"))
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]url.Values{
		"unknown client":          {"client_id": {"other"}},
		"foreign redirect":        {"redirect_uri": {"https://evil.example/auth"}},
		"redirect with a slash":   {"redirect_uri": {cloudapi.AppRedirect + "/"}},
		"redirect with a query":   {"redirect_uri": {cloudapi.AppRedirect + "?x=1"}},
		"loopback for the app":    {"redirect_uri": {"http://127.0.0.1:4711"}},
		"tool on another host":    {"client_id": {"cli"}, "redirect_uri": {"http://127.0.0.1.evil.example:4711"}},
		"tool with a password":    {"client_id": {"cli"}, "redirect_uri": {"http://127.0.0.1:80@evil.example"}},
		"tool with the app's":     {"client_id": {"cli"}},
		"no redirect":             {"redirect_uri": nil},
		"two redirects":           {"redirect_uri": {cloudapi.AppRedirect, "https://evil.example"}},
		"token asked directly":    {"response_type": {"token"}},
		"no state":                {"state": nil},
		"long state":              {"state": {strings.Repeat("a", maxStateLength+1)}},
		"no challenge":            {"code_challenge": nil},
		"plain challenge":         {"code_challenge_method": {"plain"}},
		"challenge that is short": {"code_challenge": {"abc"}},
		"no scope":                {"scope": nil},
		"unknown scope":           {"scope": {"read root"}},
		"operator":                {"scope": {"read operator"}},
	} {
		query := url.Values{}
		for key, value := range right {
			query[key] = value
		}
		for key, value := range change {
			query[key] = value
		}
		if resp, _ := h.get(t, cloudapi.AuthorizePath+"?"+query.Encode()); resp.StatusCode != http.StatusBadRequest || resp.Header.Get("Location") != "" {
			t.Errorf("%s: page = %d %q", name, resp.StatusCode, resp.Header.Get("Location"))
		}
		user, _ := h.store.UserByLogin(t.Context(), "alice")
		resp := h.postForm(t, cloudapi.AuthorizePath, url.Values{"csrf": {h.cookie(t, csrfCookie)}, "user": {apiID(user.ID)}, "request": {query.Encode()}, "answer": {"allow"}})
		if resp.StatusCode != http.StatusBadRequest || resp.Header.Get("Location") != "" {
			t.Errorf("%s: form = %d %q", name, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
}

func TestConsentPageIsProtected(t *testing.T) {
	h := newSignInHarness(t)
	bob := h.asUser(t, "bob", 2)
	auth := cloudapi.NewAuthorization(cloudapi.ClientCLI, "Laptop \u202e<b>\nroot", []cloudapi.Scope{cloudapi.ScopeRead, cloudapi.ScopeBuild})
	path := signInPath(auth, "http://127.0.0.1:4711")
	resp, body := h.get(t, path)
	csp := resp.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "form-action 'self' http://127.0.0.1:4711;") || !strings.Contains(csp, "frame-ancestors 'none'") || resp.Header.Get("X-Frame-Options") != "DENY" || resp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("headers = %v", resp.Header)
	}
	for _, text := range []string{"<strong>alice</strong>", "Command line tool", "Laptop &lt;b&gt; root", scopeWords[cloudapi.ScopeRead], scopeWords[cloudapi.ScopeBuild]} {
		if !strings.Contains(body, text) {
			t.Errorf("the page does not say %q", text)
		}
	}
	if strings.Contains(body, scopeWords[cloudapi.ScopeManage]) {
		t.Error("the page names a permission that was not asked for")
	}
	if app, _ := h.get(t, signInPath(auth, "http://127.0.0.1:4711")+"&device=x"); app.StatusCode != http.StatusBadRequest {
		t.Errorf("two devices = %d", app.StatusCode)
	}
	resp, _ = h.get(t, "/devices")
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self';") {
		t.Errorf("another page has %q", csp)
	}

	form := url.Values{"user": {consentUser.FindStringSubmatch(body)[1]}, "request": {strings.TrimPrefix(path, cloudapi.AuthorizePath+"?")}, "answer": {"allow"}}
	if resp := h.postForm(t, cloudapi.AuthorizePath, form); resp.StatusCode != http.StatusForbidden || resp.Header.Get("Location") != "" {
		t.Errorf("without a form token = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	// Another account signed in to the browser after the page was shown.
	form.Set("csrf", bob.cookie(t, csrfCookie))
	if resp := bob.postForm(t, cloudapi.AuthorizePath, form); resp.StatusCode != http.StatusConflict || resp.Header.Get("Location") != "" {
		t.Errorf("as another account = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestSignInReturnsFromGitHub(t *testing.T) {
	h := newSignInHarness(t)
	auth := cloudapi.NewAuthorization(cloudapi.ClientApp, "Phone", cloudapi.AppScopes)
	path := signInPath(auth, cloudapi.AppRedirect)
	callback := func(resp *http.Response) string {
		t.Helper()
		if resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), h.github.AuthorizeURL("")[:8]) {
			t.Fatalf("no sign-in at GitHub: %d %q", resp.StatusCode, resp.Header.Get("Location"))
		}
		back, _ := h.get(t, "/auth/callback?code=alice-code&state="+url.QueryEscape(stateFromLocation(t, resp)))
		return back.Header.Get("Location")
	}
	h.logout(t)
	resp, _ := h.get(t, path)
	location := callback(resp)
	if !strings.HasPrefix(location, cloudapi.AuthorizePath+"?") {
		t.Fatalf("came back to %q", location)
	}
	if request, err := auth.Exchange(h.answer(t, location, "allow").Header.Get("Location")); err != nil {
		t.Fatal(err)
	} else if _, err := h.api("").ExchangeCode(t.Context(), request); err != nil {
		t.Fatal(err)
	}

	h.logout(t)
	h.get(t, path)
	resp, _ = h.get(t, "/auth/start")
	if location := callback(resp); location != "/dashboard" {
		t.Errorf("a sign-in that the person began later came back to %q", location)
	}
}

func TestPairing(t *testing.T) {
	h := newSignInHarness(t)
	create := func() string {
		t.Helper()
		resp, body := h.postFormBody(t, "/devices/pair", url.Values{"csrf": {h.cookie(t, csrfCookie)}})
		found := pairingCode.FindStringSubmatch(body)
		if resp.StatusCode != http.StatusOK || found == nil {
			t.Fatalf("create = %d %s", resp.StatusCode, body)
		}
		// The address holds the same code, for the app that reads it.
		address := regexp.MustCompile(`http://example\.test/pair#[^<]+`).FindString(body)
		if address != cloudapi.PairingURL("http://example.test", found[1]) {
			t.Fatalf("address %q", address)
		}
		if image, err := qrImage(address, "QR code with the pairing address"); err != nil || !strings.Contains(body, string(image)) {
			t.Fatalf("no QR code of the address in %s (%v)", body, err)
		}
		return found[1]
	}
	pair := func(code string) (cloudapi.Token, error) {
		return h.app.pair(t.Context(), cloudapi.PairRequest{Code: code, Client: cloudapi.ClientApp, Device: "Phone"})
	}

	code := create()
	if _, err := h.app.pair(t.Context(), cloudapi.PairRequest{Code: code, Client: "other"}); cloudapi.CodeOf(err) != cloudapi.CodeInvalidField {
		t.Fatalf("unknown client: %v", err)
	}
	token, err := h.api("").Pair(t.Context(), cloudapi.PairRequest{Code: strings.ToLower(strings.ReplaceAll(code, "-", " ")), Client: cloudapi.ClientApp, Device: "Phone"})
	if err != nil || token.User.Login != "alice" || !slices.Equal(token.Scopes, cloudapi.AppScopes) {
		t.Fatalf("pair: %+v, %v", token.User, err)
	}
	_, err = pair(code)
	wantCode(t, "a code used twice", err, cloudapi.CodeUnauthenticated)

	code = create()
	h.clock = h.clock.Add(5*time.Minute + time.Second)
	_, err = pair(code)
	wantCode(t, "a code after 5 minutes", err, cloudapi.CodeUnauthenticated)

	old, code := create(), create()
	_, err = pair(old)
	wantCode(t, "a code that was replaced", err, cloudapi.CodeUnauthenticated)
	_, err = h.app.exchangeCode(t.Context(), cloudapi.TokenRequest{Code: typedCode(code)})
	wantCode(t, "a pairing code as a sign-in code", err, cloudapi.CodeUnauthenticated)
	h.clock = h.clock.Add(4*time.Minute + 59*time.Second)
	if _, err := pair(code); err != nil {
		t.Fatalf("a code within 5 minutes: %v", err)
	}

	if resp := h.postForm(t, "/devices/pair", nil); resp.StatusCode != http.StatusForbidden {
		t.Errorf("create without a form token = %d", resp.StatusCode)
	}
	if _, body := h.get(t, "/devices"); pairingCode.MatchString(body) {
		t.Error("the page shows a code again")
	}
	h.logout(t)
	if resp, body := h.get(t, cloudapi.PairPath); resp.StatusCode != http.StatusOK || !strings.Contains(body, "Use a code") {
		t.Errorf("pairing address in a browser = %d", resp.StatusCode)
	}
	if resp, _ := h.get(t, "/devices"); resp.Header.Get("Location") != "/login" {
		t.Error("the devices page needs no sign-in")
	}
}

func TestRevocationAppliesToTheNextRequest(t *testing.T) {
	h := newSignInHarness(t)
	bob := h.asUser(t, "bob", 2)
	phone, tablet, reader := h.signInApp(t, "Phone"), h.signInApp(t, "Tablet"), h.signInApp(t, "Reader", cloudapi.ScopeRead)
	stranger := bob.signInApp(t, "Bob's phone")
	find := func(token, name string) string {
		t.Helper()
		tokens, err := h.api(token).Tokens(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, token := range tokens.Items {
			if token.Name == name {
				return token.ID
			}
		}
		t.Fatalf("no %s in %+v", name, tokens.Items)
		return ""
	}
	tabletID, phoneID := find(phone.Token, "Tablet"), find(phone.Token, "Phone")

	wantCode(t, "another person's token", h.api(stranger.Token).RevokeToken(t.Context(), tabletID), cloudapi.CodeNotFound)
	if resp := bob.postForm(t, "/devices/"+tabletID+"/revoke", url.Values{"csrf": {bob.cookie(t, csrfCookie)}}); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("page of another person = %d", resp.StatusCode)
	}
	if _, err := h.api(tablet.Token).Me(t.Context()); err != nil {
		t.Fatalf("a stranger ended the sign-in: %v", err)
	}
	_, err := h.api(reader.Token).Tokens(t.Context())
	wantCode(t, "tokens without the account scope", err, cloudapi.CodeForbiddenScope)
	wantCode(t, "revoke without the account scope", h.api(reader.Token).RevokeToken(t.Context(), tabletID), cloudapi.CodeForbiddenScope)

	if err := h.api(phone.Token).RevokeToken(t.Context(), tabletID); err != nil {
		t.Fatal(err)
	}
	_, err = h.api(tablet.Token).Me(t.Context())
	wantCode(t, "a revoked token", err, cloudapi.CodeUnauthenticated)
	wantCode(t, "revoke twice", h.api(phone.Token).RevokeToken(t.Context(), tabletID), cloudapi.CodeNotFound)

	if err := h.api(reader.Token).RevokeToken(t.Context(), cloudapi.CurrentToken); err != nil {
		t.Fatalf("sign out: %v", err)
	}
	_, err = h.api(reader.Token).Me(t.Context())
	wantCode(t, "a token that signed out", err, cloudapi.CodeUnauthenticated)

	if resp := h.postForm(t, "/devices/"+phoneID+"/revoke", nil); resp.StatusCode != http.StatusForbidden {
		t.Errorf("sign out without a form token = %d", resp.StatusCode)
	}
	if resp := h.postForm(t, "/devices/"+phoneID+"/revoke", url.Values{"csrf": {h.cookie(t, csrfCookie)}}); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("sign out on the page = %d", resp.StatusCode)
	}
	_, err = h.api(phone.Token).Me(t.Context())
	wantCode(t, "a token that the page ended", err, cloudapi.CodeUnauthenticated)
}

func TestTokenLastsWhileItIsUsed(t *testing.T) {
	h := newSignInHarness(t)
	token := h.signInApp(t, "Phone")
	for range 3 {
		h.clock = h.clock.Add(89 * 24 * time.Hour)
		if _, err := h.api(token.Token).Me(t.Context()); err != nil {
			t.Fatalf("a token in use ended: %v", err)
		}
	}
	h.clock = h.clock.Add(90*24*time.Hour + time.Second)
	_, err := h.api(token.Token).Me(t.Context())
	wantCode(t, "an unused token", err, cloudapi.CodeUnauthenticated)
}

func TestAPIIgnoresCookies(t *testing.T) {
	h := newSignInHarness(t)
	for _, path := range []string{"/me", "/me/tokens", "/me/tokens/current", "/me/devices/x"} {
		method := http.MethodGet
		if strings.HasSuffix(path, "current") || strings.HasSuffix(path, "x") {
			method = http.MethodDelete
		}
		req, _ := http.NewRequest(method, h.server.URL+cloudapi.BasePath+path, nil)
		resp, err := h.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") != "Bearer" || len(resp.Header.Values("Set-Cookie")) > 0 || resp.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s %s with a session = %d %v", method, path, resp.StatusCode, resp.Header)
		}
	}
	// A token is no session either.
	req, _ := http.NewRequest(http.MethodGet, h.server.URL+"/devices", nil)
	req.Header.Set("Authorization", "Bearer "+h.signInApp(t, "Phone").Token)
	h.client.Jar = nil
	if resp, err := h.client.Do(req); err != nil || resp.Header.Get("Location") != "/login" {
		t.Errorf("a page with a token: %v, %v", resp, err)
	}
	for _, header := range []string{"", "Bearer", "Bearer ", "Bearer " + apiTokenPrefix, "Basic YTpi", "bearer x"} {
		req, _ := http.NewRequest(http.MethodGet, h.server.URL+cloudapi.BasePath+"/me", nil)
		req.Header.Set("Authorization", header)
		if resp, err := h.client.Do(req); err != nil || resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%q: %v, %v", header, resp, err)
		}
	}
}

// TestPeopleWhoMayNotSignInAreOut removes a person from the allowlist while they are signed in.
func TestPeopleWhoMayNotSignInAreOut(t *testing.T) {
	h := newSignInHarness(t)
	bob := h.asUser(t, "bob", 2)
	token, kept := h.signInApp(t, "Phone"), bob.signInApp(t, "Phone")
	request := h.allow(t, cloudapi.NewAuthorization(cloudapi.ClientApp, "Tablet", cloudapi.AppScopes), cloudapi.AppRedirect)
	h.app.cfg.Edition, h.app.cfg.SignupAllowlist = config.Official, map[string]bool{"bob": true}

	if resp, _ := h.get(t, "/dashboard"); resp.Header.Get("Location") != "/login" {
		t.Errorf("the session still works: %d", resp.StatusCode)
	}
	_, err := h.api(token.Token).Me(t.Context())
	wantCode(t, "token", err, cloudapi.CodeUnauthenticated)
	_, err = h.app.exchangeCode(t.Context(), request)
	wantCode(t, "code", err, cloudapi.CodeUnauthenticated)
	if resp, _ := bob.get(t, "/dashboard"); resp.StatusCode != http.StatusOK {
		t.Errorf("the session of an allowed person = %d", resp.StatusCode)
	}
	if _, err := h.api(kept.Token).Me(t.Context()); err != nil {
		t.Errorf("the token of an allowed person: %v", err)
	}
}

// TestAccessRulesHoldForTokens covers what admits people beside the allowlist, and the revocation that outranks it.
func TestAccessRulesHoldForTokens(t *testing.T) {
	h := newSignInHarness(t)
	h.app.cfg.Edition, h.app.cfg.SignupAllowlist = config.Official, map[string]bool{"alice": true}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	alice, err := h.store.UserByLogin(ctx, "alice")
	must(err)
	team, err := h.store.CreateWorkspace(ctx, alice.ID, "Acme", h.clock)
	must(err)
	must(h.store.SetWorkspacePlan(ctx, team.ID, "team"))
	invitation, err := h.store.Invite(ctx, store.Invitation{WorkspaceID: team.ID, GitHubID: 2, Login: "bob", Role: store.RoleDeveloper, InvitedBy: "alice", ExpiresAt: h.clock.Add(time.Hour)})
	must(err)
	bob, _, _ := h.signIn(t, "bob", 2)
	token := bob.signInApp(t, "Phone")
	if me, err := h.api(token.Token).Me(ctx); err != nil || len(me.Invitations) != 1 {
		t.Fatalf("an invited person: %+v, %v", me, err)
	}
	member, err := h.store.UserByLogin(ctx, "bob")
	must(err)
	_, err = h.store.AcceptInvitation(ctx, invitation.ID, member, -1, h.clock)
	must(err)
	if _, err := h.api(token.Token).Me(ctx); err != nil {
		t.Fatalf("a member of the team: %v", err)
	}
	must(h.store.RemoveMember(ctx, team.ID, member.ID))
	_, err = h.api(token.Token).Me(ctx)
	wantCode(t, "the token of a former member", err, cloudapi.CodeUnauthenticated)
	if resp, _ := bob.get(t, "/builds"); resp.Header.Get("Location") != "/login" {
		t.Errorf("the session of a former member = %d", resp.StatusCode)
	}

	phone := h.signInApp(t, "Phone")
	request := h.allow(t, cloudapi.NewAuthorization(cloudapi.ClientApp, "Tablet", cloudapi.AppScopes), cloudapi.AppRedirect)
	pairing, err := h.app.createPairingCode(ctx, alice)
	must(err)
	must(h.store.RevokeAccess(ctx, 1, "alice", h.clock))
	_, err = h.api(phone.Token).Me(ctx)
	wantCode(t, "the token of a revoked account", err, cloudapi.CodeUnauthenticated)
	// A later grant asks for a new sign-in. What the person had before stays ended.
	must(h.store.GrantAccess(ctx, store.AccessGrant{GitHubID: 1, Login: "alice", CreatedAt: h.clock}))
	_, err = h.api(phone.Token).Me(ctx)
	wantCode(t, "an old token after a new grant", err, cloudapi.CodeUnauthenticated)
	_, err = h.app.exchangeCode(ctx, request)
	wantCode(t, "an old sign-in code after a new grant", err, cloudapi.CodeUnauthenticated)
	_, err = h.app.pair(ctx, cloudapi.PairRequest{Code: pairing, Client: cloudapi.ClientApp})
	wantCode(t, "an old pairing code after a new grant", err, cloudapi.CodeUnauthenticated)
}

// TestFailedAccessCheckIsNoSignOut keeps a phone signed in while the database cannot answer.
func TestFailedAccessCheckIsNoSignOut(t *testing.T) {
	h := newSignInHarness(t)
	token := h.signInApp(t, "Phone")
	h.app.store = brokenAccess{h.app.store}
	_, err := h.api(token.Token).Me(t.Context())
	wantCode(t, "a fault of the database", err, cloudapi.CodeInternal)
}

type brokenAccess struct{ store.Store }

func (brokenAccess) AccessGrant(context.Context, int64) (store.AccessGrant, error) {
	return store.AccessGrant{}, errors.New("database unavailable")
}

// TestDevicesWithoutJobs keeps the page in reach on a server that only builds packages.
func TestDevicesWithoutJobs(t *testing.T) {
	h := closedHarness(t, nil)
	alice, _, _ := h.signIn(t, "alice", 1)
	if resp, body := alice.get(t, "/devices"); resp.StatusCode != http.StatusOK || !strings.Contains(body, `href="/devices" aria-current="page"`) {
		t.Errorf("devices = %d\n%s", resp.StatusCode, body)
	}
}

func TestAPIRateLimits(t *testing.T) {
	h := newSignInHarness(t)
	h.app.cfg.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	post := func(path, from string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, h.server.URL+cloudapi.BasePath+path, strings.NewReader(`{"code":"x","client":"app"}`))
		req.Header.Set("X-Forwarded-For", from)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	// Both routes and all addresses of an IPv6 network count together.
	for i := range 10 {
		path := []string{"/auth/pair", "/auth/token"}[i%2]
		if resp := post(path, "2001:db8::"+apiID(int64(i+1))); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("attempt %d = %d", i, resp.StatusCode)
		}
	}
	if resp := post("/auth/pair", "2001:db8::ffff"); resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
		t.Errorf("attempt 11 = %d %v", resp.StatusCode, resp.Header)
	}
	if resp := post("/auth/pair", "2001:db8:0:1::1"); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("another network = %d", resp.StatusCode)
	}

	phone, tablet := h.signInApp(t, "Phone"), h.signInApp(t, "Tablet")
	caller := func(token, method string) error {
		req, _ := http.NewRequest(method, "/", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		_, err := h.app.apiCaller(req)
		return err
	}
	for i := range 120 {
		if err := caller(phone.Token, http.MethodGet); err != nil {
			t.Fatalf("read %d: %v", i, err)
		}
	}
	wantCode(t, "read 121", caller(phone.Token, http.MethodGet), cloudapi.CodeRateLimited)
	if err := caller(tablet.Token, http.MethodGet); err != nil {
		t.Errorf("reads of another device: %v", err)
	}
	// Changes count for the person, whatever device they use.
	var err error
	for range 61 {
		err = errors.Join(caller(phone.Token, http.MethodPost), caller(tablet.Token, http.MethodPut))
	}
	wantCode(t, "change 61", err, cloudapi.CodeRateLimited)
}

func TestAPIAnswersInJSON(t *testing.T) {
	h := newSignInHarness(t)
	h.app.cfg.Version = "1.2.3"
	meta, err := h.api("").Meta(t.Context())
	if err != nil || meta.ServerVersion != "1.2.3" || meta.CreditRates["macos"] != 6 || !meta.Serves("ios/0.0.1") {
		t.Fatalf("meta = %+v, %v", meta, err)
	}
	for request, want := range map[string]struct {
		status int
		code   string
	}{
		"GET /nothing":     {http.StatusNotFound, "not_found"},
		"PUT /me":          {http.StatusNotFound, "not_found"},
		"GET /auth/token":  {http.StatusNotFound, "not_found"},
		"POST /auth/token": {http.StatusBadRequest, "invalid_field"},
	} {
		method, path, _ := strings.Cut(request, " ")
		req, _ := http.NewRequest(method, h.server.URL+cloudapi.BasePath+path, strings.NewReader(`{"code":"x","extra":1}`))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != want.status || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") || !bytes.Contains(body, []byte(`"code":"`+want.code+`"`)) || !bytes.Contains(body, []byte(`"request_id":"`)) {
			t.Errorf("%s = %d %s", request, resp.StatusCode, body)
		}
	}
}

func TestDevices(t *testing.T) {
	h := newSignInHarness(t)
	alice, _ := h.store.UserByLogin(t.Context(), "alice")
	phone, reader := h.signInApp(t, "Phone"), h.signInApp(t, "Reader", cloudapi.ScopeRead)
	stranger := h.asUser(t, "bob", 2).signInApp(t, "Phone")
	device := cloudapi.Device{Platform: "ios", Environment: "sandbox", PushToken: "00ab", Language: "zh-Hans", Events: []string{cloudapi.EventBuildEnded}}
	if err := h.api(phone.Token).PutDevice(t.Context(), "phone-1", device); err != nil {
		t.Fatal(err)
	}
	keys, err := webpush.NewKeys()
	if err != nil {
		t.Fatal(err)
	}
	subscription, err := keys.Subscription("https://push.example.com/2")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.api(reader.Token).PutDevice(t.Context(), "reader-1", cloudapi.Device{Platform: "android", PushToken: subscription}); err != nil {
		t.Fatal(err)
	}
	wantCode(t, "a device of another person", h.api(stranger.Token).DeleteDevice(t.Context(), "phone-1"), cloudapi.CodeNotFound)
	devices, err := h.store.APIDevicesByUser(t.Context(), alice.ID)
	if err != nil || len(devices) != 2 {
		t.Fatalf("devices = %+v, %v", devices, err)
	}
	if err := h.api(reader.Token).DeleteDevice(t.Context(), "reader-1"); err != nil {
		t.Fatal(err)
	}
	if err := h.api(phone.Token).RevokeToken(t.Context(), cloudapi.CurrentToken); err != nil {
		t.Fatal(err)
	}
	if devices, err := h.store.APIDevicesByUser(t.Context(), alice.ID); err != nil || len(devices) != 0 {
		t.Errorf("push still goes to %+v, %v", devices, err)
	}
	for field, change := range map[string]func(*cloudapi.Device){
		"platform":       func(d *cloudapi.Device) { d.Platform = "toaster" },
		"environment":    func(d *cloudapi.Device) { d.Environment = "test" },
		"push_token":     func(d *cloudapi.Device) { d.PushToken = "push" },
		"activity_token": func(d *cloudapi.Device) { d.ActivityToken = strings.Repeat("a", maxPushToken+1) },
		"language":       func(d *cloudapi.Device) { d.Language = "<en>" },
		"events":         func(d *cloudapi.Device) { d.Events = []string{""} },
	} {
		wrong := device
		change(&wrong)
		if refused, ok := errors.AsType[*cloudapi.Error](h.api(reader.Token).PutDevice(t.Context(), "x", wrong)); !ok || refused.Code != cloudapi.CodeInvalidField || refused.Field != field {
			t.Errorf("%s: %+v", field, refused)
		}
	}
}

// TestNoSecretInTheLog signs in both ways, right and wrong, and makes the server log a fault with a token in the request.
func TestNoSecretInTheLog(t *testing.T) {
	h := newSignInHarness(t)
	logs := &lockedBuffer{}
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(before)

	auth := cloudapi.NewAuthorization(cloudapi.ClientApp, "Phone", cloudapi.AppScopes)
	request := h.allow(t, auth, cloudapi.AppRedirect)
	token, err := h.api("").ExchangeCode(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = h.api("").ExchangeCode(t.Context(), request)
	alice, _ := h.store.UserByLogin(t.Context(), "alice")
	code, err := h.app.createPairingCode(t.Context(), alice)
	if err != nil {
		t.Fatal(err)
	}
	paired, err := h.api("").Pair(t.Context(), cloudapi.PairRequest{Code: code, Client: cloudapi.ClientApp})
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodGet, h.server.URL+cloudapi.BasePath+"/me?code="+code, nil)
	req.Header.Set("Authorization", "Bearer "+token.Token)
	req.Pattern = "GET " + cloudapi.BasePath + "/me"
	h.app.refuseAPI(discardResponse{http.Header{}}, req, errors.New("database unavailable"))

	events, err := h.store.AuditByUser(t.Context(), alice.ID, 100)
	if err != nil {
		t.Fatal(err)
	}
	seen := logs.String()
	for _, event := range events {
		seen += event.Action + " " + event.Subject + "\n"
	}
	if !strings.Contains(seen, "api request failed") || !strings.Contains(seen, "device_signed_in Phone") || !strings.Contains(seen, "pairing_code_created") {
		t.Fatalf("the test saw no log or audit: %s", seen)
	}
	for name, secret := range map[string]string{
		"token": strings.TrimPrefix(token.Token, apiTokenPrefix), "paired token": strings.TrimPrefix(paired.Token, apiTokenPrefix),
		"code": request.Code, "verifier": request.Verifier, "pairing code": code, "typed code": typedCode(code), "token hash": hashToken(token.Token),
	} {
		if strings.Contains(seen, secret) {
			t.Errorf("the %s is in the log or the audit", name)
		}
	}
}

type discardResponse struct{ header http.Header }

func (d discardResponse) Header() http.Header         { return d.header }
func (d discardResponse) Write(p []byte) (int, error) { return len(p), nil }
func (d discardResponse) WriteHeader(int)             {}

// TestSignInNeedsBuilds keeps the routes out of a server that only runs jobs of GitHub Actions.
func TestSignInNeedsBuilds(t *testing.T) {
	h := repoHarness(t, func(_ *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	for _, path := range []string{cloudapi.AuthorizePath, cloudapi.PairPath, "/devices", cloudapi.BasePath + "/meta"} {
		if resp, _ := h.get(t, path); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s = %d", path, resp.StatusCode)
		}
	}
	if _, body := h.get(t, "/dashboard"); strings.Contains(body, `href="/devices"`) {
		t.Error("the navigation shows devices")
	}
}
