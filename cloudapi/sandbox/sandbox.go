// Package sandbox is an NSGo Cloud server in memory that speaks the contract of package cloudapi. The phone app's demo mode and the tests of clients run against it: it signs in without GitHub, keeps nothing and builds nothing.
//
// It serves sign-in, workspaces, builds with their approval, logs and packages. Routes for invitations, members, hosts, audit, signing and operators answer not_found.
package sandbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

const (
	pairingLife  = 5 * time.Minute
	codeLife     = time.Minute
	tokenLife    = 90 * 24 * time.Hour
	maxTailLines = 1000
)

// Server is an NSGo Cloud in memory. Make one with New, fill it with the Add methods, then serve it or use Transport.
type Server struct {
	// User is who signs in.
	User cloudapi.User
	// Meta is what GET /meta answers. Its MinimumClients are enforced.
	Meta cloudapi.Meta
	// Now is the server's clock, time.Now when nil.
	Now func() time.Time
	// OnStart, when set, hears each build that a client starts or approves, after the answer is ready.
	OnStart func(cloudapi.Build)
	// PushPlatforms are those whose phones can ask for messages. None are sent.
	PushPlatforms []string

	mu         sync.Mutex
	changed    chan struct{}
	workspaces []*workspace
	builds     []*build
	invited    []cloudapi.Invitation
	codes      map[string]code
	tokens     map[string]*token
	answers    map[string]answer
	files      map[string][]byte
	devices    map[string]cloudapi.Device
	serial     int64
	mux        *http.ServeMux
}

type workspace struct {
	cloudapi.Workspace
	repositories []cloudapi.Repository
	targets      []cloudapi.Target
}

type build struct {
	cloudapi.BuildDetail
	workspace *workspace
	mine      bool
	lines     []cloudapi.LogLine
}

type code struct {
	pairing   bool
	expires   time.Time
	client    string
	device    string
	redirect  string
	challenge string
	scopes    []cloudapi.Scope
}

type token struct {
	cloudapi.TokenInfo
	expires time.Time
}

// answer is what an idempotency key was answered with.
type answer struct {
	request string
	builds  []string
}

// New returns a server where login signs in.
func New(login string) *Server {
	s := &Server{
		User: cloudapi.User{ID: "1", Login: login},
		Meta: cloudapi.Meta{
			ServerVersion: "sandbox", MinimumClients: map[string]string{}, Features: []string{cloudapi.FeatureBatch},
			CreditRates: map[string]int64{"linux": 1, "windows": 2, "macos": 6},
		},
		changed: make(chan struct{}), codes: map[string]code{}, tokens: map[string]*token{}, answers: map[string]answer{}, files: map[string][]byte{}, devices: map[string]cloudapi.Device{},
		mux: http.NewServeMux(),
	}
	api := func(pattern string, h func(*http.Request) (any, error)) {
		method, route, _ := strings.Cut(pattern, " ")
		s.mux.HandleFunc(method+" "+cloudapi.BasePath+route, func(w http.ResponseWriter, r *http.Request) { s.answer(w, r, h) })
	}
	api("GET /meta", func(*http.Request) (any, error) { return s.Meta, nil })
	api("POST /auth/token", s.exchange)
	api("POST /auth/pair", s.pair)
	signedIn := func(pattern string, scope cloudapi.Scope, h func(*http.Request, *token) (any, error)) {
		api(pattern, func(r *http.Request) (any, error) {
			t, err := s.authenticate(r, scope)
			if err != nil {
				return nil, err
			}
			return h(r, t)
		})
	}
	signedIn("GET /me", cloudapi.ScopeRead, s.me)
	signedIn("DELETE /me", cloudapi.ScopeAccount, s.deleteMe)
	signedIn("PUT /me/devices/{id}", cloudapi.ScopeRead, s.putDevice)
	signedIn("DELETE /me/devices/{id}", cloudapi.ScopeRead, s.deleteDevice)
	signedIn("GET /me/tokens", cloudapi.ScopeAccount, s.listTokens)
	signedIn("DELETE /me/tokens/{id}", cloudapi.ScopeAccount, s.revoke)
	signedIn("DELETE /me/tokens/"+cloudapi.CurrentToken, "", s.revoke)
	signedIn("GET /workspaces/{w}", cloudapi.ScopeRead, s.showWorkspace)
	signedIn("GET /workspaces/{w}/repositories", cloudapi.ScopeRead, s.listRepositories)
	signedIn("GET /workspaces/{w}/targets", cloudapi.ScopeRead, s.listTargets)
	signedIn("GET /workspaces/{w}/builds", cloudapi.ScopeRead, s.listBuilds)
	signedIn("POST /workspaces/{w}/builds", cloudapi.ScopeBuild, s.start)
	signedIn("POST /workspaces/{w}/builds/batch", cloudapi.ScopeBuild, s.startBatch)
	signedIn("GET /builds/{b}", cloudapi.ScopeRead, s.showBuild)
	signedIn("POST /builds/{b}/cancel", cloudapi.ScopeBuild, s.cancel)
	signedIn("POST /builds/{b}/retry", cloudapi.ScopeBuild, s.retry)
	signedIn("POST /builds/{b}/approve", cloudapi.ScopeApprove, s.approve)
	signedIn("POST /builds/{b}/reject", cloudapi.ScopeApprove, s.reject)
	signedIn("GET /builds/{b}/logs", cloudapi.ScopeRead, s.logs)
	signedIn("POST /builds/{b}/packages/{p}/link", cloudapi.ScopeRead, s.link)
	s.mux.HandleFunc("GET /files/{hash}", s.file)
	s.mux.HandleFunc(cloudapi.BasePath+"/", func(w http.ResponseWriter, r *http.Request) {
		s.answer(w, r, func(*http.Request) (any, error) { return nil, refuse(http.StatusNotFound, cloudapi.CodeNotFound) })
	})
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.mux.ServeHTTP(w, r) }

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// nextID returns a new id. The caller holds the lock.
func (s *Server) nextID() string {
	s.serial++
	return strconv.FormatInt(s.serial, 10)
}

// wake ends the waiting log requests. The caller holds the lock.
func (s *Server) wake() {
	close(s.changed)
	s.changed = make(chan struct{})
}

// AddWorkspace adds a workspace with what it can build. Its rights follow from the role.
func (s *Server) AddWorkspace(w cloudapi.Workspace, repositories []cloudapi.Repository, targets []cloudapi.Target) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.workspaces = append(s.workspaces, &workspace{Workspace: w, repositories: repositories, targets: targets})
}

// UpdateWorkspace changes a workspace in place.
func (s *Server) UpdateWorkspace(id string, change func(*cloudapi.Workspace)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, w := range s.workspaces {
		if w.ID == id {
			change(&w.Workspace)
		}
	}
}

// AddBuild adds a build with its log and returns its id. b.Workspace is the id of a workspace added before. Empty ids and numbers are filled in, and the newest build is the last one added.
func (s *Server) AddBuild(b cloudapi.BuildDetail, log ...string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addBuild(b, b.CreatedBy == s.User.Login, log).ID
}

func (s *Server) addBuild(b cloudapi.BuildDetail, mine bool, log []string) *build {
	if b.ID == "" {
		b.ID = s.nextID()
	}
	if b.Number == 0 {
		for _, before := range s.builds {
			b.Number = max(b.Number, before.Number)
		}
		b.Number++
	}
	added := &build{BuildDetail: b, mine: mine}
	for _, w := range s.workspaces {
		if w.ID == b.Workspace {
			added.workspace = w
		}
	}
	if added.workspace == nil {
		panic("sandbox: AddBuild needs a workspace that exists")
	}
	s.builds = append(s.builds, added)
	added.append(log)
	return added
}

func (b *build) append(lines []string) {
	for _, line := range lines {
		b.lines = append(b.lines, cloudapi.LogLine{ID: strconv.Itoa(len(b.lines) + 1), Text: line})
	}
}

// UpdateBuild changes a build and adds lines to its log. It does nothing once a client cancelled the build, and reports whether it did something.
func (s *Server) UpdateBuild(id string, change func(*cloudapi.BuildDetail), log ...string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.build(id)
	if b == nil || b.Status == cloudapi.BuildCancelled {
		return false
	}
	b.append(log)
	if change != nil {
		change(&b.BuildDetail)
	}
	s.wake()
	return true
}

func (s *Server) build(id string) *build {
	for _, b := range s.builds {
		if b.ID == id {
			return b
		}
	}
	return nil
}

// Log returns the ids and lines of a build's log.
func (s *Server) Log(id string) []cloudapi.LogLine {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.build(id).lines)
}

// NewPackage returns a package that downloads as data.
func (s *Server) NewPackage(name string, data []byte, expires time.Time) cloudapi.Package {
	s.mu.Lock()
	defer s.mu.Unlock()
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	s.files[hash] = data
	return cloudapi.Package{ID: s.nextID(), Name: name, Size: int64(len(data)), SHA256: hash, ExpiresAt: expires}
}

// ReplaceFile serves other bytes for a package without changing its checksum, as a broken store would.
func (s *Server) ReplaceFile(p cloudapi.Package, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files[p.SHA256] = data
}

// PairingCode returns a code that signs a device in once.
func (s *Server) PairingCode() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	value := "PAIR-" + s.nextID()
	s.codes[typedCode(value)] = code{pairing: true, expires: s.now().Add(pairingLife), scopes: cloudapi.AppScopes}
	return value
}

// Token returns a token with the scopes, as if someone had signed in.
func (s *Server) Token(scopes ...cloudapi.Scope) string {
	return s.SignIn("test", "Test", scopes...)
}

// SignIn is Token for a client on a device that has a name.
func (s *Server) SignIn(client, device string, scopes ...cloudapi.Scope) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.newToken(client, device, scopes).Token
}

// EndTokens revokes every token.
func (s *Server) EndTokens() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.tokens)
}

func (s *Server) newToken(client, device string, scopes []cloudapi.Scope) cloudapi.Token {
	id, now := s.nextID(), s.now()
	value := "sandbox-token-" + id
	s.tokens[value] = &token{expires: now.Add(tokenLife), TokenInfo: cloudapi.TokenInfo{ID: id, Name: device, Client: client, Scopes: scopes, LastUsedAt: &now}}
	return cloudapi.Token{Token: value, ExpiresAt: now.Add(tokenLife), Scopes: scopes, User: s.User}
}

// Authorize does what the browser does with an address of Authorization.URL when the person agrees: it returns the callback with the code.
func (s *Server) Authorize(address string) (callback string, err error) {
	u, err := url.Parse(address)
	if err != nil {
		return "", err
	}
	q := u.Query()
	switch {
	case u.Path != cloudapi.AuthorizePath || q.Get("response_type") != "code" || q.Get("state") == "" || q.Get("code_challenge") == "" || q.Get("code_challenge_method") != "S256":
		return "", errors.New("sandbox: the authorization request is not complete")
	case !cloudapi.ValidRedirect(q.Get("client_id"), q.Get("redirect_uri")):
		return "", errors.New("sandbox: that redirect is not allowed")
	}
	var scopes []cloudapi.Scope
	for scope := range strings.FieldsSeq(q.Get("scope")) {
		scopes = append(scopes, cloudapi.Scope(scope))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	value := "CODE-" + s.nextID()
	s.codes[value] = code{
		expires: s.now().Add(codeLife), client: q.Get("client_id"), device: q.Get("device"), redirect: q.Get("redirect_uri"),
		challenge: q.Get("code_challenge"), scopes: scopes,
	}
	return q.Get("redirect_uri") + "?" + url.Values{"code": {value}, "state": {q.Get("state")}}.Encode(), nil
}

// Transport returns an http.RoundTripper that calls the server without a network, whatever host the request names.
func (s *Server) Transport() http.RoundTripper { return transport{s} }

type transport struct{ handler http.Handler }

func (t transport) RoundTrip(r *http.Request) (*http.Response, error) {
	// The handler writes into its request, which a RoundTripper must not do to the caller's.
	r = r.Clone(r.Context())
	if r.Body == nil {
		r.Body = http.NoBody
	}
	defer r.Body.Close()
	w := &response{header: http.Header{}, status: http.StatusOK}
	t.handler.ServeHTTP(w, r)
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	return &http.Response{
		Status: strconv.Itoa(w.status) + " " + http.StatusText(w.status), StatusCode: w.status, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: w.header, Body: io.NopCloser(&w.body), ContentLength: int64(w.body.Len()), Request: r,
	}, nil
}

type response struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (w *response) Header() http.Header         { return w.header }
func (w *response) WriteHeader(status int)      { w.status = status }
func (w *response) Write(b []byte) (int, error) { return w.body.Write(b) }

func refuse(status int, code cloudapi.Code) *cloudapi.Error {
	return &cloudapi.Error{Status: status, Code: code, Message: "sandbox: " + strings.ReplaceAll(string(code), "_", " ")}
}

func refuseField(status int, code cloudapi.Code, field string) *cloudapi.Error {
	err := refuse(status, code)
	err.Field = field
	return err
}

func invalid(field string) *cloudapi.Error {
	return refuseField(http.StatusBadRequest, cloudapi.CodeInvalidField, field)
}

func (s *Server) answer(w http.ResponseWriter, r *http.Request, h func(*http.Request) (any, error)) {
	out, err := any(nil), error(nil)
	if r.URL.Path != cloudapi.BasePath+"/meta" {
		err = s.checkClient(r)
	}
	if err == nil {
		out, err = h(r)
	}
	status := http.StatusOK
	if made, ok := out.(created); ok {
		status, out = http.StatusCreated, made.body
	}
	if err != nil {
		refused, ok := errors.AsType[*cloudapi.Error](err)
		if !ok {
			refused = refuse(http.StatusInternalServerError, cloudapi.CodeInternal)
		}
		answered := *refused
		s.mu.Lock()
		answered.RequestID = "req-" + s.nextID()
		s.mu.Unlock()
		status, out = refused.Status, cloudapi.ErrorBody{Error: &answered}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(out)
}

func (s *Server) checkClient(r *http.Request) error {
	if !s.Meta.Serves(r.Header.Get(cloudapi.ClientHeader)) {
		return refuse(http.StatusUpgradeRequired, cloudapi.CodeClientOutdated)
	}
	return nil
}

func (s *Server) authenticate(r *http.Request, scope cloudapi.Scope) (*token, error) {
	value, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tokens[value]
	if !ok || t == nil || !t.expires.After(s.now()) {
		return nil, refuse(http.StatusUnauthorized, cloudapi.CodeUnauthenticated)
	}
	if scope != "" && !slices.Contains(t.Scopes, scope) {
		return nil, refuse(http.StatusForbidden, cloudapi.CodeForbiddenScope)
	}
	now := s.now()
	t.LastUsedAt, t.expires = &now, now.Add(tokenLife)
	return t, nil
}

func read[T any](r *http.Request) (T, error) {
	var in T
	d := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	d.DisallowUnknownFields()
	if err := d.Decode(&in); err != nil {
		return in, invalid("")
	}
	return in, nil
}

// useCode takes a code that is still good. A code works once, even when what comes with it is wrong.
func (s *Server) useCode(value string, pairing bool) (code, bool) {
	c, ok := s.codes[value]
	delete(s.codes, value)
	return c, ok && c.pairing == pairing && c.expires.After(s.now())
}

func (s *Server) exchange(r *http.Request) (any, error) {
	in, err := read[cloudapi.TokenRequest](r)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.useCode(in.Code, false)
	if !ok || c.client != in.Client || c.redirect != in.RedirectURI || c.challenge != cloudapi.Challenge(in.Verifier) {
		return nil, refuse(http.StatusUnauthorized, cloudapi.CodeUnauthenticated)
	}
	return s.newToken(c.client, c.device, c.scopes), nil
}

// typedCode reads a pairing code as people type it.
func typedCode(text string) string {
	return strings.NewReplacer("-", "", " ", "").Replace(strings.ToUpper(text))
}

func (s *Server) pair(r *http.Request) (any, error) {
	in, err := read[cloudapi.PairRequest](r)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.useCode(typedCode(in.Code), true)
	if !ok {
		return nil, refuse(http.StatusUnauthorized, cloudapi.CodeUnauthenticated)
	}
	return s.newToken(in.Client, in.Device, c.scopes), nil
}

func (s *Server) me(*http.Request, *token) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := cloudapi.Me{User: s.User, Workspaces: []cloudapi.WorkspaceRef{}, Invitations: []cloudapi.Invitation{}, PushPlatforms: append([]string{}, s.PushPlatforms...)}
	for _, w := range s.workspaces {
		out.Workspaces = append(out.Workspaces, w.WorkspaceRef)
	}
	return out, nil
}

func (s *Server) putDevice(r *http.Request, _ *token) (any, error) {
	in, err := read[cloudapi.Device](r)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.devices[r.PathValue("id")] = in
	return struct{}{}, nil
}

func (s *Server) deleteDevice(r *http.Request, _ *token) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := r.PathValue("id")
	if _, ok := s.devices[id]; !ok {
		return nil, refuse(http.StatusNotFound, cloudapi.CodeNotFound)
	}
	delete(s.devices, id)
	return struct{}{}, nil
}

// Devices are the phones that asked for messages, by the id that each chose.
func (s *Server) Devices() map[string]cloudapi.Device {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.devices)
}

// deleteMe ends every sign-in and forgets the workspaces, as nobody else is in them.
func (s *Server) deleteMe(*http.Request, *token) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.tokens)
	s.workspaces, s.builds, s.invited = nil, nil, nil
	s.wake()
	return struct{}{}, nil
}

func (s *Server) listTokens(_ *http.Request, current *token) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := cloudapi.Page[cloudapi.TokenInfo]{Items: []cloudapi.TokenInfo{}}
	for _, t := range s.tokens {
		info := t.TokenInfo
		info.Current = t == current
		out.Items = append(out.Items, info)
	}
	slices.SortFunc(out.Items, func(a, b cloudapi.TokenInfo) int { return newerFirst(a.ID, b.ID) })
	return out, nil
}

func newerFirst(a, b string) int {
	x, _ := strconv.ParseInt(a, 10, 64)
	y, _ := strconv.ParseInt(b, 10, 64)
	return int(y - x)
}

func (s *Server) revoke(r *http.Request, current *token) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := r.PathValue("id")
	for value, t := range s.tokens {
		if t.ID == id || id == "" && t == current {
			delete(s.tokens, value)
			return struct{}{}, nil
		}
	}
	return nil, refuse(http.StatusNotFound, cloudapi.CodeNotFound)
}

func (s *Server) workspace(r *http.Request) (*workspace, error) {
	for _, w := range s.workspaces {
		if w.ID == r.PathValue("w") {
			return w, nil
		}
	}
	return nil, refuse(http.StatusNotFound, cloudapi.CodeNotFound)
}

func (w *workspace) mayBuild() bool { return w.Role != cloudapi.RoleViewer }

func (w *workspace) mayManage() bool {
	return w.Role == cloudapi.RoleOwner || w.Role == cloudapi.RoleAdmin
}

func (s *Server) showWorkspace(r *http.Request, t *token) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, err := s.workspace(r)
	if err != nil {
		return nil, err
	}
	out := w.Workspace
	out.Rights = cloudapi.WorkspaceRights{
		Build: w.mayBuild() && slices.Contains(t.Scopes, cloudapi.ScopeBuild), Approve: w.mayManage() && slices.Contains(t.Scopes, cloudapi.ScopeApprove),
		Manage: w.mayManage() && slices.Contains(t.Scopes, cloudapi.ScopeManage),
	}
	return out, nil
}

func (s *Server) listRepositories(r *http.Request, _ *token) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, err := s.workspace(r)
	if err != nil {
		return nil, err
	}
	return cloudapi.Page[cloudapi.Repository]{Items: append([]cloudapi.Repository{}, w.repositories...)}, nil
}

func (s *Server) listTargets(r *http.Request, _ *token) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, err := s.workspace(r)
	if err != nil {
		return nil, err
	}
	return cloudapi.Page[cloudapi.Target]{Items: append([]cloudapi.Target{}, w.targets...)}, nil
}

func (s *Server) listBuilds(r *http.Request, _ *token) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, err := s.workspace(r)
	if err != nil {
		return nil, err
	}
	q := r.URL.Query()
	limit := 30
	if v := q.Get("limit"); v != "" {
		if limit, err = strconv.Atoi(v); err != nil || limit < 1 || limit > 100 {
			return nil, invalid("limit")
		}
	}
	repository := ""
	if id := q.Get("repository"); id != "" {
		at := slices.IndexFunc(w.repositories, func(r cloudapi.Repository) bool { return r.ID == id })
		if at < 0 {
			return cloudapi.Page[cloudapi.Build]{Items: []cloudapi.Build{}}, nil
		}
		repository = w.repositories[at].FullName
	}
	end := len(s.builds)
	if before := q.Get("before"); before != "" {
		if end, err = strconv.Atoi(before); err != nil || end < 0 || end > len(s.builds) {
			return nil, invalid("before")
		}
	}
	out := cloudapi.Page[cloudapi.Build]{Items: []cloudapi.Build{}}
	for i := end - 1; i >= 0; i-- {
		b := s.builds[i]
		if b.workspace != w || q.Get("releases") == "true" && b.Publication == "" || repository != "" && b.Repository != repository || q.Get("target") != "" && b.Target != q.Get("target") || q.Get("mine") == "true" && !b.mine ||
			len(q["status"]) > 0 && !slices.Contains(q["status"], string(b.Status)) {
			continue
		}
		if len(out.Items) == limit {
			out.Next = strconv.Itoa(i + 1)
			break
		}
		out.Items = append(out.Items, b.Build)
	}
	return out, nil
}

// created is answered with status 201.
type created struct{ body any }

func (s *Server) detail(b *build, t *token) cloudapi.BuildDetail {
	out := b.BuildDetail
	may := b.workspace.mayBuild() && slices.Contains(t.Scopes, cloudapi.ScopeBuild)
	out.Rights = cloudapi.BuildRights{Cancel: may && !b.Status.Ended(), Retry: may && b.Status.Ended(),
		Approve: b.Status == cloudapi.BuildAwaitingApproval && b.workspace.mayManage() && slices.Contains(t.Scopes, cloudapi.ScopeApprove)}
	out.FailureExcerpt = append([]cloudapi.LogLine{}, out.FailureExcerpt...)
	out.Packages = append([]cloudapi.Package{}, out.Packages...)
	return out
}

// once answers a repeated change with its first builds. The caller holds the lock.
func (s *Server) once(r *http.Request, request any, create func() ([]*build, error), show func([]*build) any) (any, error) {
	key := r.Header.Get(cloudapi.IdempotencyHeader)
	if key == "" {
		return nil, invalid(cloudapi.IdempotencyHeader)
	}
	body := fmt.Sprintf("%s %+v", r.URL.Path, request)
	if before, ok := s.answers[key]; ok {
		if before.request != body {
			return nil, refuse(http.StatusConflict, cloudapi.CodeIdempotencyConflict)
		}
		started := []*build{}
		for _, id := range before.builds {
			started = append(started, s.build(id))
		}
		return created{show(started)}, nil
	}
	started, err := create()
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for _, b := range started {
		ids = append(ids, b.ID)
		if s.OnStart != nil {
			go s.OnStart(b.Build)
		}
	}
	s.answers[key] = answer{request: body, builds: ids}
	return created{show(started)}, nil
}

// one shows the build of a request for a single one.
func (s *Server) one(t *token) func([]*build) any {
	return func(started []*build) any { return s.detail(started[0], t) }
}

func (s *Server) start(r *http.Request, t *token) (any, error) {
	in, err := read[cloudapi.StartBuild](r)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	w, err := s.workspace(r)
	if err != nil {
		return nil, err
	}
	return s.once(r, in, func() ([]*build, error) {
		b, err := s.check(w, in)
		if err != nil {
			return nil, err
		}
		return []*build{s.queue(w, b)}, nil
	}, s.one(t))
}

func (s *Server) startBatch(r *http.Request, _ *token) (any, error) {
	in, err := read[cloudapi.StartBuilds](r)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	w, err := s.workspace(r)
	if err != nil {
		return nil, err
	}
	return s.once(r, in, func() ([]*build, error) {
		checked, started := []cloudapi.Build{}, []*build{}
		for i, target := range in.Targets {
			if slices.Contains(in.Targets[:i], target) {
				return nil, invalid("target")
			}
			b, err := s.check(w, cloudapi.StartBuild{RepositoryID: in.RepositoryID, Ref: in.Ref, Target: target, Channel: in.Channel, AppDir: in.AppDir, Pool: in.Pool, Signing: in.Signing})
			if err != nil {
				return nil, err
			}
			checked = append(checked, b)
		}
		if len(checked) == 0 {
			return nil, invalid("target")
		}
		for _, b := range checked {
			started = append(started, s.queue(w, b))
		}
		return started, nil
	}, func(started []*build) any {
		page := cloudapi.Page[cloudapi.Build]{Items: []cloudapi.Build{}}
		for _, b := range started {
			page.Items = append(page.Items, b.Build)
		}
		return page
	})
}

// check returns the build that a request asks for.
func (s *Server) check(w *workspace, in cloudapi.StartBuild) (cloudapi.Build, error) {
	refused := func(err error) (cloudapi.Build, error) { return cloudapi.Build{}, err }
	repository := slices.IndexFunc(w.repositories, func(r cloudapi.Repository) bool { return r.ID == in.RepositoryID })
	target := slices.IndexFunc(w.targets, func(t cloudapi.Target) bool { return t.ID == in.Target })
	if in.Pool == "" {
		in.Pool = cloudapi.PoolPlatform
	}
	switch {
	case !w.mayBuild():
		return refused(refuse(http.StatusForbidden, cloudapi.CodeForbiddenRole))
	case w.Suspended != "":
		return refused(refuse(http.StatusForbidden, cloudapi.CodeWorkspaceSuspended))
	case repository < 0:
		return refused(refuseField(http.StatusNotFound, cloudapi.CodeNotFound, "repository_id"))
	case target < 0 || !slices.Contains(w.targets[target].Pools, in.Pool):
		return refused(refuseField(http.StatusBadRequest, cloudapi.CodeTargetUnavailable, "target"))
	case in.Channel != "" && (in.Channel != cloudapi.ChannelStore || !w.targets[target].Store):
		return refused(invalid("channel"))
	case in.Ref == "" || strings.Contains(in.Ref, ".."):
		return refused(invalid("ref"))
	case strings.HasPrefix(in.AppDir, "/") || strings.Contains(in.AppDir, ".."):
		return refused(invalid("app_dir"))
	case strings.HasPrefix(in.Ref, "missing"):
		return refused(refuseField(http.StatusBadRequest, cloudapi.CodeRefNotFound, "ref"))
	case w.Usage.IncludedCredits != nil && w.Usage.Credits+w.Usage.Reserved >= *w.Usage.IncludedCredits+max(w.Usage.Balance, 0):
		return refused(refuse(http.StatusPaymentRequired, cloudapi.CodeCreditsExhausted))
	}
	sum := sha256.Sum256([]byte(w.repositories[repository].FullName + in.Ref + strconv.Itoa(len(s.builds))))
	return cloudapi.Build{
		Repository: w.repositories[repository].FullName, Private: w.repositories[repository].Private,
		Ref: in.Ref, CommitSHA: hex.EncodeToString(sum[:20]), Target: in.Target, Channel: in.Channel,
	}, nil
}

func (s *Server) queue(w *workspace, b cloudapi.Build) *build {
	b.ID, b.Number, b.Workspace = "", 0, w.ID
	b.Status, b.CreatedBy, b.CreatedAt, b.StartedAt, b.FinishedAt = cloudapi.BuildQueued, s.User.Login, s.now(), nil, nil
	b.OnPush, b.MaxMinutes, b.BilledCredits = false, 30, 0
	w.Usage.Builds++
	return s.addBuild(cloudapi.BuildDetail{Build: b}, true, nil)
}

// buildFor returns the build a request names.
func (s *Server) buildFor(r *http.Request) (*build, error) {
	if b := s.build(r.PathValue("b")); b != nil {
		return b, nil
	}
	return nil, refuse(http.StatusNotFound, cloudapi.CodeNotFound)
}

func (s *Server) showBuild(r *http.Request, t *token) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.buildFor(r)
	if err != nil {
		return nil, err
	}
	return s.detail(b, t), nil
}

func (s *Server) cancel(r *http.Request, t *token) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.buildFor(r)
	switch {
	case err != nil:
		return nil, err
	case !b.workspace.mayBuild():
		return nil, refuse(http.StatusForbidden, cloudapi.CodeForbiddenRole)
	case b.Status.Ended():
		return nil, refuse(http.StatusConflict, cloudapi.CodeAlreadyEnded)
	}
	now := s.now()
	b.Status, b.FinishedAt, b.Reason, b.CancelledBy = cloudapi.BuildCancelled, &now, "Cancelled by "+s.User.Login+".", s.User.Login
	s.wake()
	return s.detail(b, t), nil
}

// decide answers a decision about a build that waits for it. Repeating one's own decision changes nothing.
func (s *Server) decide(r *http.Request, t *token, mine func(*build) bool, change func(*build, cloudapi.Approval)) (any, error) {
	in, err := read[cloudapi.Approval](r)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.buildFor(r)
	switch {
	case err != nil:
		return nil, err
	case !b.workspace.mayManage():
		return nil, refuse(http.StatusForbidden, cloudapi.CodeForbiddenRole)
	case in.CommitSHA != b.CommitSHA || in.Target != b.Target || in.Channel != b.Channel:
		return nil, refuse(http.StatusConflict, cloudapi.CodeApprovalMismatch)
	case mine(b):
		return s.detail(b, t), nil
	case b.Status.Ended():
		return nil, refuse(http.StatusConflict, cloudapi.CodeAlreadyEnded)
	case b.Status != cloudapi.BuildAwaitingApproval:
		return nil, refuse(http.StatusConflict, cloudapi.CodeApprovalMismatch)
	}
	change(b, in)
	s.wake()
	return s.detail(b, t), nil
}

func (s *Server) approve(r *http.Request, t *token) (any, error) {
	return s.decide(r, t, func(b *build) bool { return b.ApprovedBy == s.User.Login }, func(b *build, _ cloudapi.Approval) {
		b.Status, b.ApprovedBy, b.Reason = cloudapi.BuildQueued, s.User.Login, ""
		if s.OnStart != nil {
			go s.OnStart(b.Build)
		}
	})
}

func (s *Server) reject(r *http.Request, t *token) (any, error) {
	return s.decide(r, t, func(b *build) bool { return b.Rejection != nil && b.Rejection.By == s.User.Login }, func(b *build, in cloudapi.Approval) {
		now, reason := s.now(), strings.Join(strings.Fields(in.Reason), " ")
		b.Status, b.FinishedAt, b.Rejection, b.Reason = cloudapi.BuildCancelled, &now, &cloudapi.Rejection{By: s.User.Login, Reason: reason}, "Rejected by "+s.User.Login+"."
		if reason != "" {
			b.Reason = "Rejected by " + s.User.Login + ": " + reason
		}
	})
}

func (s *Server) retry(r *http.Request, t *token) (any, error) {
	in, err := read[cloudapi.RetryBuild](r)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.buildFor(r)
	if err != nil {
		return nil, err
	}
	return s.once(r, in, func() ([]*build, error) {
		if !b.workspace.mayBuild() {
			return nil, refuse(http.StatusForbidden, cloudapi.CodeForbiddenRole)
		}
		again := b.Build
		if !in.SameCommit {
			sum := sha256.Sum256([]byte(again.CommitSHA))
			again.CommitSHA = hex.EncodeToString(sum[:20])
		}
		return []*build{s.queue(b.workspace, again)}, nil
	}, s.one(t))
}

func (s *Server) logs(r *http.Request, _ *token) (any, error) {
	q := r.URL.Query()
	number := func(name string) (int, error) {
		v := q.Get(name)
		if v == "" {
			return 0, nil
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return 0, invalid(name)
		}
		return n, nil
	}
	after, err1 := number("after")
	before, err2 := number("before")
	tail, err3 := number("tail")
	wait, err4 := number("wait")
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		return nil, err
	}
	deadline, cancel := context.WithTimeout(r.Context(), min(time.Duration(wait)*time.Second, cloudapi.LongestLogWait))
	defer cancel()

	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.buildFor(r)
	if err != nil {
		return nil, err
	}
	started := b.Status
	for wait > 0 && len(b.lines) <= after && b.Status == started && !b.Status.Ended() && deadline.Err() == nil {
		changed := s.changed
		s.mu.Unlock()
		select {
		case <-changed:
		case <-deadline.Done():
		}
		s.mu.Lock()
	}
	// Line ids count from 1, so they are positions too.
	from, to := min(after, len(b.lines)), len(b.lines)
	if before > 0 {
		to = min(before-1, to)
		from = max(to-maxTailLines/2, 0)
	} else if tail > 0 {
		from = max(to-min(tail, maxTailLines), 0)
	} else {
		to = min(from+maxTailLines, to)
	}
	return cloudapi.LogPage{
		Lines: append([]cloudapi.LogLine{}, b.lines[from:to]...), Status: b.Status, Next: strconv.Itoa(to), Done: b.Status.Ended() && to == len(b.lines),
	}, nil
}

func (s *Server) link(r *http.Request, _ *token) (any, error) {
	in, err := read[struct {
		Purpose cloudapi.LinkPurpose `json:"purpose"`
	}](r)
	if err != nil {
		return nil, err
	}
	if in.Purpose != cloudapi.LinkDownload && in.Purpose != cloudapi.LinkInstall {
		return nil, invalid("purpose")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := s.buildFor(r)
	if err != nil {
		return nil, err
	}
	at := slices.IndexFunc(b.Packages, func(p cloudapi.Package) bool { return p.ID == r.PathValue("p") })
	if at < 0 || !b.Packages[at].ExpiresAt.After(s.now()) {
		return nil, refuse(http.StatusNotFound, cloudapi.CodeNotFound)
	}
	scheme := "http"
	if r.TLS != nil || r.URL.Scheme == "https" {
		scheme = "https"
	}
	return cloudapi.PackageLink{
		URL: scheme + "://" + r.Host + "/files/" + b.Packages[at].SHA256, ExpiresAt: s.now().Add(5 * time.Minute),
		SHA256: b.Packages[at].SHA256, Size: b.Packages[at].Size,
	}, nil
}

func (s *Server) file(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	data, ok := s.files[r.PathValue("hash")]
	s.mu.Unlock()
	if !ok || r.Header.Get("Authorization") != "" {
		// A signed address needs no token, and a client must not send one.
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
}
