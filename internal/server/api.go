package server

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const maxAPIBody = 64 << 10

// apiCaller is the person a request of the API acts for, and the token that says so.
type apiCaller struct {
	user  store.User
	token store.APIToken
}

// routeAPI adds the routes of the contract in package cloudapi that this server answers. None of them looks at cookies, so a web page cannot make a browser call them for its user.
func (s *Server) routeAPI(mux *http.ServeMux) {
	route := func(pattern string, h func(*http.Request) (any, error)) {
		method, path, _ := strings.Cut(pattern, " ")
		mux.HandleFunc(method+" "+cloudapi.BasePath+path, func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, maxAPIBody)
			answer, err := h(r)
			if err != nil {
				s.refuseAPI(w, r, err)
				return
			}
			writeJSON(w, http.StatusOK, answer)
		})
	}
	signedIn := func(pattern string, scope cloudapi.Scope, h func(*http.Request, apiCaller) (any, error)) {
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
	signedIn("GET /me/tokens", cloudapi.ScopeAccount, s.apiTokens)
	signedIn("DELETE /me/tokens/{id}", cloudapi.ScopeAccount, s.apiRevokeToken)
	signedIn("DELETE /me/tokens/"+cloudapi.CurrentToken, "", s.apiSignOut)
	signedIn("PUT /me/devices/{id}", cloudapi.ScopeRead, s.apiPutDevice)
	signedIn("DELETE /me/devices/{id}", cloudapi.ScopeRead, s.apiDeleteDevice)
	mux.HandleFunc(cloudapi.BasePath+"/", func(w http.ResponseWriter, r *http.Request) {
		s.refuseAPI(w, r, refuse(cloudapi.CodeNotFound, "This server has no such route."))
	})
}

func (s *Server) apiMeta() cloudapi.Meta {
	return cloudapi.Meta{
		ServerVersion: s.cfg.Version, MinimumClients: map[string]string{}, Features: []string{}, CreditRates: s.cfg.Billing.CreditsPerMinute,
	}
}

// apiRefusal returns what the API answers for an error of an operation.
func apiRefusal(err error) cloudapi.Error {
	if refused, ok := errors.AsType[*cloudapi.Error](err); ok {
		return *refused
	}
	return *refuse(cloudapi.CodeInternal, "The server had a problem.")
}

func (s *Server) refuseAPI(w http.ResponseWriter, r *http.Request, err error) {
	id := make([]byte, 8)
	rand.Read(id) // It never fails.
	refused := apiRefusal(err)
	refused.RequestID = hex.EncodeToString(id)
	if refused.Code == cloudapi.CodeInternal {
		slog.Error("api request failed", "route", r.Pattern, "request", refused.RequestID, "error", err)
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

// apiCaller authenticates a request by its token alone. It reads the token and the person every time, so a revoked token ends at once.
func (s *Server) apiCaller(r *http.Request) (apiCaller, error) {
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
	if err != nil {
		return caller, err
	}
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
		err = s.store.UseAPIToken(ctx, caller.token.ID, now, now.Add(apiTokenTTL))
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
	// tokenUseInterval is how exact the last use of a token is. It saves a write for every request.
	tokenUseInterval = time.Minute
)
