package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/push"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	signInCodeTTL    = time.Minute
	pairingCodeTTL   = 5 * time.Minute
	maxDeviceName    = 60
	maxStateLength   = 512
	maxPushToken     = 4096
	maxDeviceEvents  = 20
	pairingCodeChars = 12
	// pairingAlphabet has no I, L, O and U, which people mistake for other characters.
	pairingAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
)

var (
	s256Challenge = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
	deviceID      = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	// deviceWord is a language or an event.
	deviceWord = regexp.MustCompile(`^[A-Za-z0-9._-]{0,40}$`)
	// pushAddress is a token of a push service. The database cannot keep every character that JSON can.
	pushAddress = regexp.MustCompile(`^[!-~]+$`)
)

// signInRequest is what a client asks for at cloudapi.AuthorizePath.
type signInRequest struct {
	Client    string
	Redirect  string
	State     string
	Challenge string
	Device    string
	Scopes    []cloudapi.Scope
}

// readSignIn checks a request completely. Its errors are for a page: nothing goes to an address before all of it is known to be right.
func readSignIn(q url.Values) (signInRequest, error) {
	invalid := func(field, message string) (signInRequest, error) {
		return signInRequest{}, refuseField(cloudapi.CodeInvalidField, field, message)
	}
	for name, values := range q {
		if len(values) != 1 {
			return invalid(name, "This sign-in request names "+cleanName(name)+" twice.")
		}
	}
	in := signInRequest{
		Client: q.Get("client_id"), Redirect: q.Get("redirect_uri"), State: q.Get("state"), Challenge: q.Get("code_challenge"), Device: cleanName(q.Get("device")),
	}
	switch {
	case clientName(in.Client) == "":
		return invalid("client_id", "This sign-in request is from an unknown app.")
	case !cloudapi.ValidRedirect(in.Client, in.Redirect):
		return invalid("redirect_uri", "This sign-in request leads to an address that does not belong to the app.")
	case q.Get("response_type") != "code":
		return invalid("response_type", "This sign-in request does not ask for a code.")
	case in.State == "" || len(in.State) > maxStateLength:
		return invalid("state", "This sign-in request has no usable state.")
	case q.Get("code_challenge_method") != "S256" || !s256Challenge.MatchString(in.Challenge):
		return invalid("code_challenge", "This sign-in request has no S256 code challenge.")
	}
	for scope := range strings.FieldsSeq(q.Get("scope")) {
		if !slices.Contains(cloudapi.AppScopes, cloudapi.Scope(scope)) && cloudapi.Scope(scope) != cloudapi.ScopeOperator && !(in.Client == cloudapi.ClientCLI && cloudapi.Scope(scope) == cloudapi.ScopeRelease) {
			return invalid("scope", noSuchPermission)
		}
		if !slices.Contains(in.Scopes, cloudapi.Scope(scope)) {
			in.Scopes = append(in.Scopes, cloudapi.Scope(scope))
		}
	}
	if len(in.Scopes) == 0 {
		return invalid("scope", "This sign-in request asks for no permission.")
	}
	if len(in.Scopes) > 1 && slices.Contains(in.Scopes, cloudapi.ScopeOperator) {
		return invalid("scope", "This sign-in request asks for the operator permission together with others.")
	}
	if in.Device == "" {
		in.Device = clientName(in.Client)
	}
	return in, nil
}

const noSuchPermission = "This sign-in request asks for a permission that this server does not give."

// mayGrant refuses the operator permission to everyone else, in the words for a permission that does not exist.
func (s *Server) mayGrant(user store.User, scopes []cloudapi.Scope) error {
	if slices.Contains(scopes, cloudapi.ScopeOperator) && !s.isOperator(user) {
		return refuseField(cloudapi.CodeInvalidField, "scope", noSuchPermission)
	}
	return nil
}

// query writes the request as readSignIn reads it.
func (in signInRequest) query() string {
	return url.Values{
		"response_type": {"code"}, "client_id": {in.Client}, "redirect_uri": {in.Redirect}, "scope": {strings.Join(texts(in.Scopes), " ")},
		"state": {in.State}, "code_challenge": {in.Challenge}, "code_challenge_method": {"S256"}, "device": {in.Device},
	}.Encode()
}

func texts[T ~string](values []T) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		out = append(out, string(value))
	}
	return out
}

// clientName is what pages call a client. It is empty for one that the server does not know.
func clientName(client string) string {
	switch client {
	case cloudapi.ClientApp:
		return "NSGo Cloud app"
	case cloudapi.ClientCLI:
		return "Command line tool"
	}
	return ""
}

// cleanName makes a name from outside safe to show: without characters that hide, break lines or change the direction of the text around it.
func cleanName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, name)
	runes := []rune(strings.Join(strings.Fields(name), " "))
	return strings.TrimSpace(string(runes[:min(len(runes), maxDeviceName)]))
}

// grantSignIn returns the code that lets a client in, after the person agreed.
func (s *Server) grantSignIn(ctx context.Context, user store.User, in signInRequest) (string, error) {
	if err := s.mayGrant(user, in.Scopes); err != nil {
		return "", err
	}
	code, err := randomToken()
	if err != nil {
		return "", err
	}
	now := s.now()
	return code, s.store.SaveAPICode(ctx, hashToken(code), store.APICode{
		Kind: store.CodeSignIn, UserID: user.ID, Scopes: texts(in.Scopes), Client: in.Client, Name: in.Device, RedirectURI: in.Redirect,
		Challenge: in.Challenge, ExpiresAt: now.Add(signInCodeTTL),
	}, now)
}

// createPairingCode returns a code for a device that the person signs in by hand. It replaces an earlier one.
func (s *Server) createPairingCode(ctx context.Context, user store.User) (string, error) {
	random := make([]byte, pairingCodeChars)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	code := ""
	for i, b := range random {
		if i > 0 && i%4 == 0 {
			code += "-"
		}
		code += string(pairingAlphabet[int(b)%len(pairingAlphabet)])
	}
	now := s.now()
	if err := s.store.SaveAPICode(ctx, hashToken(typedCode(code)), store.APICode{
		Kind: store.CodePairing, UserID: user.ID, Scopes: texts(cloudapi.AppScopes), ExpiresAt: now.Add(pairingCodeTTL),
	}, now); err != nil {
		return "", err
	}
	s.auditUser(ctx, user, "pairing_code_created", "")
	return code, nil
}

// typedCode reads a pairing code as people type it: in lower case, without the dashes, or with a letter for the digit that looks like it.
func typedCode(text string) string {
	return strings.NewReplacer("-", "", " ", "", "O", "0", "I", "1", "L", "1").Replace(strings.ToUpper(text))
}

func wrongCode() error {
	return refuse(cloudapi.CodeUnauthenticated, "This code is wrong, expired or already used.")
}

// takeCode uses a code up, whatever comes of it.
func (s *Server) takeCode(ctx context.Context, code, kind string) (store.APICode, error) {
	taken, err := s.store.TakeAPICode(ctx, hashToken(code), kind, s.now())
	if errors.Is(err, store.ErrNotFound) {
		return taken, wrongCode()
	}
	return taken, err
}

// exchangeCode ends a sign-in through the browser. The code ends with the first attempt, also with one that has a wrong verifier.
func (s *Server) exchangeCode(ctx context.Context, in cloudapi.TokenRequest) (cloudapi.Token, error) {
	code, err := s.takeCode(ctx, in.Code, store.CodeSignIn)
	if err != nil {
		return cloudapi.Token{}, err
	}
	if in.Client != code.Client || in.RedirectURI != code.RedirectURI || subtle.ConstantTimeCompare([]byte(cloudapi.Challenge(in.Verifier)), []byte(code.Challenge)) != 1 {
		return cloudapi.Token{}, wrongCode()
	}
	return s.issueToken(ctx, code)
}

// pair signs a device in with a code that its person typed.
func (s *Server) pair(ctx context.Context, in cloudapi.PairRequest) (cloudapi.Token, error) {
	if clientName(in.Client) == "" {
		return cloudapi.Token{}, refuseField(cloudapi.CodeInvalidField, "client", "This server does not know that client.")
	}
	code, err := s.takeCode(ctx, typedCode(in.Code), store.CodePairing)
	if err != nil {
		return cloudapi.Token{}, err
	}
	code.Client, code.Name = in.Client, cleanName(in.Device)
	if code.Name == "" {
		code.Name = clientName(in.Client)
	}
	return s.issueToken(ctx, code)
}

func (s *Server) issueToken(ctx context.Context, code store.APICode) (cloudapi.Token, error) {
	user, err := s.store.UserByID(ctx, code.UserID)
	if err != nil {
		return cloudapi.Token{}, err
	}
	if err := s.stillAdmitted(ctx, user); cloudapi.CodeOf(err) == cloudapi.CodeAccessRequired {
		return cloudapi.Token{}, wrongCode()
	} else if err != nil {
		return cloudapi.Token{}, err
	}
	random, err := randomToken()
	if err != nil {
		return cloudapi.Token{}, err
	}
	value, now, life := apiTokenPrefix+random, s.now(), apiTokenTTL
	if slices.Contains(code.Scopes, string(cloudapi.ScopeOperator)) {
		life = operatorTokenTTL
	}
	token, err := s.store.CreateAPIToken(ctx, hashToken(value), store.APIToken{
		UserID: user.ID, Name: code.Name, Client: code.Client, Scopes: code.Scopes, CreatedAt: now, LastUsedAt: now, ExpiresAt: now.Add(life),
	})
	// The account was deleted after the code was taken.
	if errors.Is(err, store.ErrNotFound) {
		return cloudapi.Token{}, wrongCode()
	}
	if err != nil {
		return cloudapi.Token{}, err
	}
	s.auditUser(ctx, user, "device_signed_in", token.Name)
	return cloudapi.Token{Token: value, ExpiresAt: token.ExpiresAt.UTC(), Scopes: scopesOf(token), User: apiUser(user)}, nil
}

func apiUser(u store.User) cloudapi.User { return cloudapi.User{ID: apiID(u.ID), Login: u.Login} }

func scopesOf(token store.APIToken) []cloudapi.Scope {
	return apiAll(token.Scopes, func(scope string) cloudapi.Scope { return cloudapi.Scope(scope) })
}

// currentAccount is the person with their workspaces and invitations.
func (s *Server) currentAccount(ctx context.Context, user store.User) (cloudapi.Me, error) {
	me := cloudapi.Me{User: apiUser(user), Operator: s.isOperator(user), PushPlatforms: s.pushPlatforms()}
	// Everyone has a personal workspace from their first visit, and a phone can be that.
	if _, err := s.store.PersonalWorkspace(ctx, user.ID); err != nil {
		return me, err
	}
	var err error
	if me.Workspaces, err = s.workspaceRefs(ctx, user); err != nil {
		return me, err
	}
	me.Invitations, err = s.receivedInvitations(ctx, user)
	return me, err
}

// signIns lists where a person is signed in with a token. current is the token of the request, or 0.
func (s *Server) signIns(ctx context.Context, user store.User, current int64) ([]cloudapi.TokenInfo, error) {
	tokens, err := s.store.APITokensByUser(ctx, user.ID, s.now())
	return apiAll(tokens, func(t store.APIToken) cloudapi.TokenInfo {
		return cloudapi.TokenInfo{ID: apiID(t.ID), Name: t.Name, Client: t.Client, Scopes: scopesOf(t), LastUsedAt: apiTime(&t.LastUsedAt), Current: t.ID == current}
	}), err
}

// endSignIn revokes a token of the person.
func (s *Server) endSignIn(ctx context.Context, user store.User, id string) error {
	ended, err := s.store.DeleteAPIToken(ctx, user.ID, idOf(id))
	if errors.Is(err, store.ErrNotFound) {
		return refuse(cloudapi.CodeNotFound, "That device is not signed in.")
	}
	if err != nil {
		return err
	}
	s.auditUser(ctx, user, "device_signed_out", ended.Name)
	return nil
}

// saveDevice keeps where the push messages of a sign-in go.
func (s *Server) saveDevice(ctx context.Context, caller apiCaller, id string, in cloudapi.Device) error {
	invalid := func(field, message string) error { return refuseField(cloudapi.CodeInvalidField, field, message) }
	switch {
	case !deviceID.MatchString(id):
		return invalid("id", "The id of a device has up to 64 letters, digits, dots, dashes and underscores.")
	case in.Platform != "ios" && in.Platform != "android":
		return invalid("platform", "The platform is ios or android.")
	case in.Platform == push.IOS && in.Environment != push.Sandbox && in.Environment != push.Production || in.Platform == push.Android && in.Environment != "":
		return invalid("environment", "The environment is sandbox or production for iOS, and empty for Android.")
	case len(in.PushToken) > maxPushToken || !pushAddress.MatchString(in.PushToken) || (push.Device{Platform: in.Platform, Environment: in.Environment, Token: in.PushToken}).Check() != nil:
		return invalid("push_token", "The device has no usable push token.")
	case len(in.ActivityToken) > maxPushToken || in.ActivityToken != "" && !pushAddress.MatchString(in.ActivityToken):
		return invalid("activity_token", "The device has no usable activity token.")
	case !deviceWord.MatchString(in.Language):
		return invalid("language", "The language is a tag such as en or zh-Hans.")
	case len(in.Events) > maxDeviceEvents || slices.ContainsFunc(in.Events, func(event string) bool { return event == "" || !deviceWord.MatchString(event) }):
		return invalid("events", "The server does not know one of the events.")
	}
	return s.store.SaveAPIDevice(ctx, store.APIDevice{
		ID: id, UserID: caller.user.ID, TokenID: caller.token.ID, Platform: in.Platform, Environment: in.Environment, PushToken: in.PushToken,
		ActivityToken: in.ActivityToken, Language: in.Language, Events: append([]string{}, in.Events...), RegisteredAt: s.now(),
	})
}

func (s *Server) removeDevice(ctx context.Context, user store.User, id string) error {
	err := s.store.DeleteAPIDevice(ctx, user.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		return refuse(cloudapi.CodeNotFound, "That device is not registered.")
	}
	return err
}

// auditUser records what happened to an account. A failure does not undo it.
func (s *Server) auditUser(ctx context.Context, user store.User, action, subject string) {
	if err := s.store.AddAudit(ctx, user.ID, action, subject); err != nil {
		slog.WarnContext(ctx, "audit account failed", "action", action, "error", err)
	}
}
