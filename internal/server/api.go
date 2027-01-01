package server

import (
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/logging"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const maxAPIBody = 64 << 10

// apiCaller is the person a request of the API acts for, and the token that says so.
type apiCaller struct {
	user  store.User
	token store.APIToken
}

// may reports whether the person gave the client a scope.
func (c apiCaller) may(scope cloudapi.Scope) bool {
	return slices.Contains(c.token.Scopes, string(scope))
}

// apiCreated is an answer with status 201.
type apiCreated struct{ body any }

// signedInRoute adds a route for people who are signed in with a scope.
type signedInRoute func(pattern string, scope cloudapi.Scope, h func(*http.Request, apiCaller) (any, error))

// routeAPI adds the routes of the contract in package cloudapi that this server answers. None of them looks at cookies, so a web page cannot make a browser call them for its user.
func (s *Server) routeAPI(mux *http.ServeMux) {
	route := func(pattern string, h func(*http.Request) (any, error)) {
		method, path, _ := strings.Cut(pattern, " ")
		mux.HandleFunc(method+" "+cloudapi.BasePath+path, func(w http.ResponseWriter, r *http.Request) {
			limit := int64(maxAPIBody)
			if path == "/workspaces/{w}/projects" {
				limit = 1 << 20
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
			var answer any
			var err error
			if path != "/meta" {
				err = s.checkClient(r)
			}
			if err == nil {
				answer, err = h(r)
			}
			if err != nil {
				s.refuseAPI(w, r, err)
				return
			}
			status := http.StatusOK
			if created, ok := answer.(apiCreated); ok {
				status, answer = http.StatusCreated, created.body
			}
			writeJSON(w, status, answer)
		})
	}
	var signedIn signedInRoute = func(pattern string, scope cloudapi.Scope, h func(*http.Request, apiCaller) (any, error)) {
		route(pattern, func(r *http.Request) (any, error) {
			caller, err := s.apiCaller(r)
			if err != nil {
				return nil, err
			}
			if err := requireScope(caller.token, scope); err != nil {
				return nil, err
			}
			return h(r, caller)
		})
	}

	route("GET /meta", func(*http.Request) (any, error) { return s.apiMeta(), nil })
	route("POST /auth/token", s.apiExchangeCode)
	route("POST /auth/pair", s.apiPair)
	signedIn("GET /me", cloudapi.ScopeRead, s.apiMe)
	signedIn("DELETE /me", cloudapi.ScopeAccount, s.apiDeleteMe)
	signedIn("GET /me/tokens", cloudapi.ScopeAccount, s.apiTokens)
	signedIn("DELETE /me/tokens/{id}", cloudapi.ScopeAccount, s.apiRevokeToken)
	signedIn("DELETE /me/tokens/"+cloudapi.CurrentToken, "", s.apiSignOut)
	signedIn("PUT /me/devices/{id}", cloudapi.ScopeRead, s.apiPutDevice)
	signedIn("DELETE /me/devices/{id}", cloudapi.ScopeRead, s.apiDeleteDevice)
	// accepted adds a route that also needs the current terms. The others are for the operator, and for people who leave.
	var accepted signedInRoute = func(pattern string, scope cloudapi.Scope, h func(*http.Request, apiCaller) (any, error)) {
		signedIn(pattern, scope, func(r *http.Request, caller apiCaller) (any, error) {
			pending, err := s.termsPending(r.Context(), caller.user)
			if err != nil {
				return nil, err
			}
			if pending {
				return nil, refuse(cloudapi.CodeTermsRequired, "The terms have changed.")
			}
			return h(r, caller)
		})
	}
	s.routeWorkspaceAPI(signedIn, accepted)
	s.routeBuildAPI(accepted)
	s.routeOperatorAPI(signedIn)
	mux.HandleFunc("GET "+packageLinkPath, s.handlePackageLink)
	mux.HandleFunc(cloudapi.BasePath+"/", func(w http.ResponseWriter, r *http.Request) {
		err := s.checkClient(r)
		if err == nil {
			err = refuse(cloudapi.CodeNotFound, "This server has no such route.")
		}
		s.refuseAPI(w, r, err)
	})
}

func (s *Server) apiMeta() cloudapi.Meta {
	oldest := map[string]string{}
	maps.Copy(oldest, s.cfg.Builds.MinimumClients)
	return cloudapi.Meta{ServerVersion: s.cfg.Version, MinimumClients: oldest, Features: []string{cloudapi.FeatureBatch}, CreditRates: s.cfg.Billing.CreditsPerMinute}
}

// checkClient refuses a client that is too old for this server.
func (s *Server) checkClient(r *http.Request) error {
	if !s.apiMeta().Serves(r.Header.Get(cloudapi.ClientHeader)) {
		return refuse(cloudapi.CodeClientOutdated, "Update the client.")
	}
	return nil
}

// apiMessages are the only texts of refusals that the API sends. The operations write theirs for pages, and those can quote a branch, a repository or what an operator wrote.
var apiMessages = map[cloudapi.Code]string{
	cloudapi.CodeUnauthenticated:     "Sign in again.",
	cloudapi.CodeAccessRequired:      "This account has no access to the server.",
	cloudapi.CodeForbiddenRole:       "The role in this workspace does not allow that.",
	cloudapi.CodeForbiddenScope:      "This sign-in does not allow that.",
	cloudapi.CodeNotFound:            "That does not exist, or not for this account.",
	cloudapi.CodeInvalidField:        "A part of the request is not valid.",
	cloudapi.CodeWorkspaceSuspended:  "Builds of this workspace are stopped.",
	cloudapi.CodePlanRequired:        "The plan of the workspace does not include that.",
	cloudapi.CodeApplePlanRequired:   "The plan of the workspace does not include Apple targets.",
	cloudapi.CodePrivatePlanRequired: "The plan of the workspace does not include private repositories.",
	cloudapi.CodeCreditsExhausted:    "The build credits are used or reserved.",
	cloudapi.CodeBuildsExhausted:     "The builds of this month are used.",
	cloudapi.CodePackagesExhausted:   "The workspace cannot store more packages.",
	cloudapi.CodeFreeBuildsPaused:    "Free builds are paused.",
	cloudapi.CodeAccountTooNew:       "The GitHub account is too new for free builds.",
	cloudapi.CodeTargetUnavailable:   "That target is not available.",
	cloudapi.CodeNSGoOutdated:        "The app requires a version of NSGo that is too old for this server.",
	cloudapi.CodeRefNotFound:         "That branch, tag or commit does not exist.",
	cloudapi.CodeSigningRequired:     "The packages cannot be signed.",
	cloudapi.CodeRefAmbiguous:        "A branch and a tag have that name. Send refs/heads/<name> or refs/tags/<name>.",
	cloudapi.CodeGitHubUnconfirmed:   "GitHub did not confirm that. Try again.",
	cloudapi.CodeMailUnsent:          "The mail server did not take the message.",
	cloudapi.CodeAlreadyEnded:        "The build has already ended.",
	cloudapi.CodeApprovalMismatch:    "The approval does not match the build. Read the build again.",
	cloudapi.CodeIdempotencyConflict: "The idempotency key belongs to another request.",
	cloudapi.CodeAlreadyExists:       "That is there already.",
	cloudapi.CodeLimitReached:        "The workspace has the most of these allowed.",
	cloudapi.CodeLastOwner:           "A workspace needs an owner.",
	cloudapi.CodePersonalWorkspace:   "A personal workspace has no other members.",
	cloudapi.CodeSubscriptionActive:  "A subscription still pays for a workspace.",
	cloudapi.CodeAccountInUse:        "The account still has agents, cloud accounts or jobs.",
	cloudapi.CodeTermsRequired:       "Sign in on the server's website and accept the current terms.",
	cloudapi.CodeRateLimited:         "Too many requests. Wait a moment and try again.",
	cloudapi.CodeClientOutdated:      "Update the client.",
	cloudapi.CodeInternal:            "The server had a problem.",
}

// apiRefusal returns what the API answers for an error of an operation.
func apiRefusal(err error) cloudapi.Error {
	refused, ok := errors.AsType[*cloudapi.Error](err)
	if !ok {
		refused = refuse(cloudapi.CodeInternal, "")
	}
	answer := *refused
	answer.Message = apiMessages[answer.Code]
	return answer
}

func (s *Server) refuseAPI(w http.ResponseWriter, r *http.Request, err error) {
	refused := apiRefusal(err)
	if refused.RequestID = logging.RequestID(r.Context()); refused.RequestID == "" {
		refused.RequestID = newRequestID()
	}
	// A client that went away, such as from a log that it waited for, is no problem of the server.
	if refused.Code == cloudapi.CodeInternal && r.Context().Err() == nil {
		slog.ErrorContext(r.Context(), "api request failed", "route", r.Pattern, "request", refused.RequestID, "error", err)
	}
	if refused.RetryAfter > 0 {
		setRetryAfter(w, refused.RetryAfter)
	}
	if refused.Status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	writeJSON(w, refused.Status, cloudapi.ErrorBody{Error: &refused})
}

// readAPI reads the body of a request. Like every answer of the API, its errors never quote the body, which can hold a code.
func readAPI[T any](r *http.Request) (T, error) {
	var in T
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		return in, refuse(cloudapi.CodeInvalidField, "The request is not the JSON of this route.")
	}
	return in, nil
}

// allowed refuses when a limiter has no place left for a key.
func allowed(limiter *rateLimiter, key string) error {
	if ok, wait := limiter.allow(key); !ok {
		refused := refuse(cloudapi.CodeRateLimited, "Too many requests. Wait a moment and try again.")
		refused.RetryAfter = wait
		return refused
	}
	return nil
}

// clientNetwork is the address that sign-ins are counted by. A single computer can use all addresses of an IPv6 network, so these count as one.
func (s *Server) clientNetwork(r *http.Request) string {
	host := s.clientIP(r)
	address, err := netip.ParseAddr(host)
	if err != nil || address.Unmap().Is4() {
		return host
	}
	network, err := address.WithZone("").Prefix(64)
	if err != nil {
		return host
	}
	return network.String()
}

func unauthenticated() error {
	return refuse(cloudapi.CodeUnauthenticated, "Sign in again.")
}

// signedInCaller authenticates a request by its token alone. It reads the token and the person every time, so a revoked token ends at once.
func (s *Server) signedInCaller(r *http.Request) (apiCaller, error) {
	var caller apiCaller
	value, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !strings.HasPrefix(value, apiTokenPrefix) {
		return caller, unauthenticated()
	}
	ctx, now := r.Context(), s.now()
	var err error
	if caller.token, err = s.store.APITokenByHash(ctx, hashToken(value), now); err == nil {
		caller.user, err = s.store.UserByID(ctx, caller.token.UserID)
	}
	if err == nil {
		err = s.stillAdmitted(ctx, caller.user)
	}
	// People without access learn why when they sign in again.
	if errors.Is(err, store.ErrNotFound) || cloudapi.CodeOf(err) == cloudapi.CodeAccessRequired {
		return caller, unauthenticated()
	}
	return caller, err
}

// apiCaller authenticates and counts a request, and extends its token.
func (s *Server) apiCaller(r *http.Request) (apiCaller, error) {
	caller, err := s.signedInCaller(r)
	if err != nil {
		return caller, err
	}
	now := s.now()
	if r.Method == http.MethodGet {
		err = allowed(s.apiReadLimiter, strconv.FormatInt(caller.token.ID, 10))
	} else {
		// The forms of the pages count too.
		err = allowed(s.formLimiter, strconv.FormatInt(caller.user.ID, 10))
	}
	if err != nil {
		return caller, err
	}
	if now.Sub(caller.token.LastUsedAt) >= tokenUseInterval {
		expires := now.Add(apiTokenTTL)
		if caller.may(cloudapi.ScopeOperator) {
			expires = caller.token.ExpiresAt
		}
		err = s.store.UseAPIToken(r.Context(), caller.token.ID, now, expires)
	}
	return caller, err
}

// requireScope checks what the person let a client do. An empty scope is for what every token may do.
func requireScope(token store.APIToken, scope cloudapi.Scope) error {
	if scope != "" && !slices.Contains(token.Scopes, string(scope)) {
		return refuse(cloudapi.CodeForbiddenScope, "This sign-in does not allow that.")
	}
	return nil
}

const (
	// apiTokenPrefix lets people and secret scanners recognize a token.
	apiTokenPrefix = "nsgocloud_"
	apiTokenTTL    = 90 * 24 * time.Hour
	// operatorTokenTTL is not extended by use.
	operatorTokenTTL = 12 * time.Hour
	// tokenUseInterval is how exact the last use of a token is. It saves a write for every request.
	tokenUseInterval = time.Minute
)
