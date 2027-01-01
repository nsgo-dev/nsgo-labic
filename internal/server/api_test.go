package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

var allScopes = []cloudapi.Scope{cloudapi.ScopeRead, cloudapi.ScopeBuild, cloudapi.ScopeApprove, cloudapi.ScopeManage, cloudapi.ScopeAccount, cloudapi.ScopeOperator, cloudapi.ScopeRelease}

// apiHarness is a server with a team workspace that alice owns.
type apiHarness struct {
	*buildHarness
	alice store.User
	team  store.Workspace
}

func newAPIHarness(t *testing.T, edit func(*config.Builds)) *apiHarness {
	t.Helper()
	h := &apiHarness{buildHarness: buildHarnessWith(t, "", "", edit)}
	h.app.now = func() time.Time { return h.clock }
	h.app.apiReadLimiter, h.app.formLimiter = newRateLimiter(1<<20, 1<<20, 16384), newRateLimiter(1<<20, 1<<20, 16384)
	var err error
	h.alice, err = h.store.UserByLogin(t.Context(), "alice")
	h.must(t, err)
	h.team = h.newTeam(t, "Acme")
	return h
}

func (h *apiHarness) must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// newTeam returns a workspace of alice without limits, where acme/one can be built.
func (h *apiHarness) newTeam(t *testing.T, name string) store.Workspace {
	t.Helper()
	team, err := h.store.CreateWorkspace(t.Context(), h.alice.ID, name, h.clock)
	h.must(t, err)
	h.must(t, h.store.SetWorkspacePlan(t.Context(), team.ID, "enterprise"))
	h.must(t, h.store.SaveWorkspaceRepository(t.Context(), store.WorkspaceRepository{
		WorkspaceID: team.ID, GitHubID: 101, InstallationGitHubID: 10, FullName: "acme/one", Private: true, DefaultBranch: "main",
	}))
	return team
}

// person signs somebody in who can read acme/one on GitHub.
func (h *apiHarness) person(t *testing.T, login string, githubID int64) store.User {
	t.Helper()
	h.asUser(t, login, githubID)
	h.github.repos[login+"-token"] = map[int64][]githubclient.Repo{10: {{ID: 101, FullName: "acme/one", Private: true, DefaultBranch: "main"}}}
	user, err := h.store.UserByLogin(t.Context(), login)
	h.must(t, err)
	return user
}

// join gives somebody a role in a workspace.
func (h *apiHarness) join(t *testing.T, workspace store.Workspace, user store.User, role store.Role) {
	t.Helper()
	invitation, err := h.store.Invite(t.Context(), store.Invitation{WorkspaceID: workspace.ID, GitHubID: user.GitHubID, Role: role, ExpiresAt: h.clock.Add(time.Hour)})
	h.must(t, err)
	_, err = h.store.AcceptInvitation(t.Context(), invitation.ID, user, -1, h.clock)
	h.must(t, err)
}

func (h *apiHarness) token(t *testing.T, user store.User, scopes ...cloudapi.Scope) (string, store.APIToken) {
	t.Helper()
	value := apiTokenPrefix + cloudapi.NewIdempotencyKey()
	words := []string{}
	for _, scope := range scopes {
		words = append(words, string(scope))
	}
	token, err := h.store.CreateAPIToken(t.Context(), hashToken(value), store.APIToken{
		UserID: user.ID, Name: "Phone", Client: cloudapi.ClientApp, Scopes: words, CreatedAt: h.clock, LastUsedAt: h.clock, ExpiresAt: h.clock.Add(apiTokenTTL),
	})
	h.must(t, err)
	return value, token
}

func (h *apiHarness) client(t *testing.T, user store.User, scopes ...cloudapi.Scope) *cloudapi.Client {
	t.Helper()
	value, _ := h.token(t, user, scopes...)
	return h.api(value)
}

// newBuild adds a build of the team that waits in the queue.
func (h *apiHarness) newBuild(t *testing.T) store.Build {
	t.Helper()
	build, err := h.store.CreateBuild(t.Context(), store.Build{
		WorkspaceID: h.team.ID, UserID: h.alice.ID, CreatedBy: "alice", RepositoryGitHubID: 101, Repository: "acme/one", InstallationGitHubID: 10, Private: true,
		Ref: "main", RefKind: store.RefBranch, CommitSHA: strings.Repeat("a", 40), AppDir: ".", Target: "linux_x64", HostOS: store.OSLinux, Pool: store.PoolPlatform,
		CreditsPerMinute: 1, RetentionDays: 30,
	}, store.BuildLimits{Credits: -1, Builds: -1, MaxMinutes: 30}, buildPeriodStart(h.clock), h.clock)
	h.must(t, err)
	return build
}

// hold takes the machine of a build away and makes it wait for an approval.
func (h *apiHarness) hold(t *testing.T, build store.Build) {
	t.Helper()
	build, err := h.store.BuildByID(t.Context(), h.team.ID, build.ID)
	h.must(t, err)
	_, err = h.store.HoldBuild(t.Context(), build.ID, build.RunnerID, h.clock)
	h.must(t, err)
}

func (h *apiHarness) end(t *testing.T, build store.Build, status store.BuildStatus) {
	t.Helper()
	_, changed, err := h.store.FinishBuild(t.Context(), build.ID, status, "", h.clock)
	if err != nil || !changed {
		t.Fatalf("end the build: %v, %v", changed, err)
	}
}

func (h *apiHarness) log(t *testing.T, build store.Build, lines ...string) {
	t.Helper()
	h.must(t, h.store.AppendBuildLogs(t.Context(), build.ID, lines, maxBuildLogLines))
}

// run gives a build a machine that has claimed it.
func (h *apiHarness) run(t *testing.T, build store.Build) {
	t.Helper()
	build, err := h.store.BuildByID(t.Context(), h.team.ID, build.ID)
	h.must(t, err)
	hash := ""
	switch build.Status {
	case store.BuildRunning:
		return
	case store.BuildLaunching:
		hash = hashToken(h.machines.last(t).LaunchToken)
	default:
		// The builds before it in the queue get their machines first.
		for next := (store.Build{}); next.ID != build.ID; {
			hash = cloudapi.NewIdempotencyKey()
			next, err = h.store.LaunchNextBuild(t.Context(), h.team.ID, store.Launch{WorkspaceMax: 1 << 20, PlatformMax: 1 << 20, TokenHash: hash, RunnerSuffix: "run"}, h.clock)
			h.must(t, err)
		}
	}
	_, err = h.store.ClaimBuild(t.Context(), hash, "session-"+apiID(build.ID), h.clock)
	h.must(t, err)
}

// newPackage runs a build and adds a package with its file.
func (h *apiHarness) newPackage(t *testing.T, build store.Build, name, text string) store.BuildArtifact {
	t.Helper()
	h.run(t, build)
	path := filepath.Join(t.TempDir(), name)
	h.must(t, os.WriteFile(path, []byte(text), 0o600))
	artifact, err := h.store.ReserveBuildArtifact(t.Context(), store.BuildArtifact{
		BuildID: build.ID, Name: name, Size: int64(len(text)), SHA256: strings.Repeat("ab", 32), StorageKey: apiID(build.ID) + "/" + name, ExpiresAt: h.clock.Add(24 * time.Hour),
	}, store.ArtifactLimits{Bytes: 1 << 20, Files: 10})
	h.must(t, err)
	h.must(t, h.app.packages.Put(t.Context(), artifact.StorageKey, path, artifact.Size, artifact.SHA256))
	h.must(t, h.store.CommitBuildArtifact(t.Context(), artifact.ID, h.clock.Add(24*time.Hour)))
	return artifact
}

// call sends a request of any shape and returns the status and the error of the answer.
func (h *harness) call(t *testing.T, token, method, path, body string) (int, cloudapi.Error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, h.server.URL+cloudapi.BasePath+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set(cloudapi.IdempotencyHeader, cloudapi.NewIdempotencyKey())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var answer cloudapi.ErrorBody
	if err := json.Unmarshal(data, &answer); err != nil || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("%s %s answers %d with %s", method, path, resp.StatusCode, data)
	}
	if answer.Error == nil {
		return resp.StatusCode, cloudapi.Error{}
	}
	return resp.StatusCode, *answer.Error
}

// apiRoute is a route of the contract with who may use it.
type apiRoute struct {
	pattern string
	scope   cloudapi.Scope
	// role is the lowest role in the workspace. It is empty when the route belongs to no workspace.
	role   store.Role
	body   string
	status int
	// values fills the placeholders of the pattern before each request.
	values func(who store.User) []string
}

func (h *apiHarness) routes(t *testing.T, carol store.User, other store.Workspace) []apiRoute {
	team := func(store.User) []string { return []string{apiID(h.team.ID)} }
	build := func(store.User) []string { return []string{apiID(h.newBuild(t).ID)} }
	waiting := func(who store.User) []string {
		id := build(who)
		for held := false; !held; {
			next, err := h.store.LaunchNextBuild(t.Context(), h.team.ID, store.Launch{WorkspaceMax: 1 << 20, PlatformMax: 1 << 20, TokenHash: cloudapi.NewIdempotencyKey(), RunnerSuffix: "run"}, h.clock)
			h.must(t, err)
			if held = apiID(next.ID) == id[0]; held {
				h.hold(t, next)
			}
		}
		return id
	}
	decision := `{"commit_sha":"` + strings.Repeat("a", 40) + `","target":"linux_x64","channel":""}`
	member := func(store.User) []string {
		_ = h.store.RemoveMember(t.Context(), h.team.ID, carol.ID)
		h.join(t, h.team, carol, store.RoleViewer)
		return []string{apiID(h.team.ID), apiID(carol.ID)}
	}
	invitation := func(who store.User) []string {
		_ = h.store.RemoveMember(t.Context(), other.ID, who.ID)
		invitation, err := h.store.Invite(t.Context(), store.Invitation{WorkspaceID: other.ID, GitHubID: who.GitHubID, Role: store.RoleViewer, ExpiresAt: h.clock.Add(time.Hour)})
		h.must(t, err)
		return []string{apiID(invitation.ID)}
	}
	device := `{"platform":"ios","environment":"sandbox","push_token":"` + strings.Repeat("a", 64) + `","language":"en","events":[]}`
	return []apiRoute{
		{"GET /me", cloudapi.ScopeRead, "", "", 200, nil},
		{"GET /me/tokens", cloudapi.ScopeAccount, "", "", 200, nil},
		{"DELETE /me/tokens/{id}", cloudapi.ScopeAccount, "", "", 200, func(who store.User) []string {
			_, token := h.token(t, who, cloudapi.ScopeRead)
			return []string{apiID(token.ID)}
		}},
		{"DELETE /me/tokens/current", "", "", "", 200, nil},
		{"PUT /me/devices/{id}", cloudapi.ScopeRead, "", device, 200, func(who store.User) []string { return []string{who.Login} }},
		{"DELETE /me/devices/{id}", cloudapi.ScopeRead, "", "", 200, func(who store.User) []string {
			_, token := h.token(t, who, cloudapi.ScopeRead)
			h.must(t, h.store.SaveAPIDevice(t.Context(), store.APIDevice{ID: who.Login, UserID: who.ID, TokenID: token.ID, Platform: "ios", PushToken: who.Login}))
			return []string{who.Login}
		}},
		{"POST /invitations/{id}/accept", cloudapi.ScopeAccount, "", "", 200, invitation},
		{"POST /invitations/{id}/decline", cloudapi.ScopeAccount, "", "", 200, invitation},

		{"GET /workspaces/{w}", cloudapi.ScopeRead, store.RoleViewer, "", 200, team},
		{"POST /workspaces/{w}/projects", cloudapi.ScopeRelease, store.RoleOwner, `{"target":"android_arm64","repository_id":"101"}`, 200, func(who store.User) []string {
			h.github.repos[who.Login+"-token"][10][0].Permissions.Push = true
			h.github.contents = map[string]string{"nsgo.yaml": "id: dev.example.app\nversion: 1.2.3\n"}
			return team(who)
		}},
		{"GET /workspaces/{w}/repositories", cloudapi.ScopeRead, store.RoleViewer, "", 200, team},
		{"GET /workspaces/{w}/targets", cloudapi.ScopeRead, store.RoleViewer, "", 200, team},
		{"GET /workspaces/{w}/builds", cloudapi.ScopeRead, store.RoleViewer, "", 200, team},
		{"POST /workspaces/{w}/builds", cloudapi.ScopeBuild, store.RoleDeveloper, `{"repository_id":"101","ref":"main","target":"linux_x64"}`, 201, team},
		{"POST /workspaces/{w}/builds/batch", cloudapi.ScopeBuild, store.RoleDeveloper, `{"repository_id":"101","ref":"main","targets":["linux_x64","windows_x64"]}`, 201, team},
		{"GET /workspaces/{w}/members", cloudapi.ScopeRead, store.RoleViewer, "", 200, team},
		{"PATCH /workspaces/{w}/members/{id}", cloudapi.ScopeManage, store.RoleAdmin, `{"role":"developer"}`, 200, member},
		{"DELETE /workspaces/{w}/members/{id}", cloudapi.ScopeManage, store.RoleAdmin, "", 200, member},
		{"POST /workspaces/{w}/invitations", cloudapi.ScopeManage, store.RoleAdmin, `{"login":"dave","role":"viewer"}`, 200, team},
		{"GET /workspaces/{w}/hosts", cloudapi.ScopeRead, store.RoleViewer, "", 200, team},
		{"GET /workspaces/{w}/audit", cloudapi.ScopeRead, store.RoleAdmin, "", 200, team},
		{"PATCH /workspaces/{w}/signing", cloudapi.ScopeManage, store.RoleAdmin, `{"paused":true}`, 200, team},

		{"GET /builds/{id}", cloudapi.ScopeRead, store.RoleViewer, "", 200, build},
		{"POST /builds/{id}/cancel", cloudapi.ScopeBuild, store.RoleDeveloper, "", 200, build},
		{"POST /builds/{id}/retry", cloudapi.ScopeBuild, store.RoleDeveloper, `{"same_commit":true}`, 201, build},
		{"POST /builds/{id}/approve", cloudapi.ScopeApprove, store.RoleAdmin, decision, 200, waiting},
		{"POST /builds/{id}/reject", cloudapi.ScopeApprove, store.RoleAdmin, decision, 200, waiting},
		{"GET /builds/{id}/logs", cloudapi.ScopeRead, store.RoleViewer, "", 200, build},
		{"POST /builds/{id}/packages/{p}/link", cloudapi.ScopeRead, store.RoleViewer, `{"purpose":"install"}`, 200, func(store.User) []string {
			build := h.newBuild(t)
			return []string{apiID(build.ID), apiID(h.newPackage(t, build, "one.deb", "package").ID)}
		}},

		{"GET /operator/health", cloudapi.ScopeOperator, "", "", 200, nil},
		{"GET /operator/queue", cloudapi.ScopeOperator, "", "", 200, nil},
		{"GET /operator/hosts", cloudapi.ScopeOperator, "", "", 200, nil},
		{"GET /operator/activity", cloudapi.ScopeOperator, "", "", 200, nil},
		{"POST /operator/workspaces/{w}/suspend", cloudapi.ScopeOperator, "", `{"reason":"Unusual activity."}`, 200, func(store.User) []string { return []string{apiID(other.ID)} }},
		{"POST /operator/workspaces/{w}/resume", cloudapi.ScopeOperator, "", `{"reason":"Checked."}`, 200, func(store.User) []string { return []string{apiID(other.ID)} }},
		{"PUT /operator/launches", cloudapi.ScopeOperator, "", `{"stopped":false,"reason":""}`, 200, nil},
	}
}

var placeholder = regexp.MustCompile(`\{\w+\}`)

func fillPattern(pattern string, values []string) (method, path string) {
	method, path, _ = strings.Cut(pattern, " ")
	return method, placeholder.ReplaceAllStringFunc(path, func(string) string {
		value := values[0]
		values = values[1:]
		return value
	})
}

// TestEveryRouteChecksRoleAndScope asks for every route as every kind of member and as somebody else, with a token of each scope.
func TestEveryRouteChecksRoleAndScope(t *testing.T) {
	h := newAPIHarness(t, func(b *config.Builds) { b.Operators = []int64{2, 3} })
	bob, mallory, carol := h.person(t, "bob", 2), h.person(t, "mallory", 3), h.person(t, "carol", 4)
	h.person(t, "dave", 5)
	h.join(t, h.team, bob, store.RoleViewer)
	routes := h.routes(t, carol, h.newTeam(t, "Other"))
	roles := []store.Role{store.RoleOwner, store.RoleAdmin, store.RoleDeveloper, store.RoleViewer}
	for _, route := range routes {
		for _, role := range append(slices.Clone(roles), "") {
			who := mallory
			if role != "" {
				who = bob
				h.must(t, h.store.SetMemberRole(t.Context(), h.team.ID, bob.ID, role))
			}
			for _, scope := range allScopes {
				var values []string
				if route.values != nil {
					values = route.values(who)
				}
				method, path := fillPattern(route.pattern, values)
				value, token := h.token(t, who, scope)
				status, refused := h.call(t, value, method, path, route.body)
				_, _ = h.store.DeleteAPIToken(t.Context(), who.ID, token.ID)

				want, code := route.status, cloudapi.Code("")
				switch {
				case route.scope != "" && scope != route.scope:
					code = cloudapi.CodeForbiddenScope
				case route.role != "" && role == "":
					code = cloudapi.CodeNotFound
				case route.role != "" && !role.AtLeast(route.role):
					code = cloudapi.CodeForbiddenRole
				}
				if code != "" {
					want = refusalStatus[code]
				}
				if status != want || refused.Code != code || refused.Message != apiMessages[code] {
					t.Errorf("%s as %q with %s = %d %+v, want %d %q", route.pattern, role, scope, status, refused, want, code)
				}
			}
		}
		if status, refused := h.call(t, "", strings.Fields(route.pattern)[0], strings.NewReplacer("{", "", "}", "").Replace(strings.Fields(route.pattern)[1]), route.body); status != http.StatusUnauthorized || refused.Code != cloudapi.CodeUnauthenticated {
			t.Errorf("%s without a token = %d %+v", route.pattern, status, refused)
		}
	}

	// The table has every route that the server answers for signed-in people, and nothing else.
	answered := []string{}
	files, err := filepath.Glob("api*.go")
	h.must(t, err)
	for _, name := range files {
		source, err := os.ReadFile(name)
		h.must(t, err)
		for _, found := range regexp.MustCompile(`(?m)^\t(?:signedIn|accepted|operator)\("(\w+ [^"]+)"(\+cloudapi\.CurrentToken)?`).FindAllStringSubmatch(string(source), -1) {
			pattern := found[1]
			if found[2] != "" {
				pattern += cloudapi.CurrentToken
			}
			answered = append(answered, pattern)
		}
	}
	// Nobody can ask for this one again, so TestDeleteAccountThroughTheAPI does.
	tested := []string{"DELETE /me"}
	for _, route := range routes {
		tested = append(tested, route.pattern)
	}
	slices.Sort(answered)
	slices.Sort(tested)
	if !slices.Equal(answered, tested) {
		t.Errorf("the server answers\n%s\nand the table has\n%s", strings.Join(answered, "\n"), strings.Join(tested, "\n"))
	}
}

// TestAPINeedsBuilds keeps every route out of a server that only runs jobs of GitHub Actions.
func TestAPINeedsBuilds(t *testing.T) {
	jobs := repoHarness(t, func(_ *config.Config, gh *fakeGitHub) { singleUser(t, gh) })
	for _, route := range (&apiHarness{}).routes(t, store.User{}, store.Workspace{}) {
		method, path := fillPattern(route.pattern, []string{"1", "1"})
		req, _ := http.NewRequest(method, jobs.server.URL+cloudapi.BasePath+path, strings.NewReader(route.body))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound || strings.Contains(string(body), "error") {
			t.Errorf("%s = %d %s", route.pattern, resp.StatusCode, body)
		}
	}
	for _, path := range []string{"/package-links/1/1", "/package-links/1/1?expires=9999999999&signature=00"} {
		if resp, _ := jobs.get(t, path); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s = %d", path, resp.StatusCode)
		}
	}
	if resp := jobs.postForm(t, "/builds/signing-pause", nil); resp.StatusCode != http.StatusNotFound {
		t.Errorf("the form for signing = %d", resp.StatusCode)
	}
}

// TestAPIAsksForTheTerms checks which routes work for a person who has not accepted the current terms: the ones for leaving, and the operator's.
func TestAPIAsksForTheTerms(t *testing.T) {
	h := newAPIHarness(t, func(b *config.Builds) { b.Operators = []int64{2} })
	bob, carol := h.person(t, "bob", 2), h.person(t, "carol", 4)
	h.person(t, "dave", 5)
	h.join(t, h.team, bob, store.RoleOwner)
	open := []string{
		"GET /me", "GET /me/tokens", "DELETE /me/tokens/{id}", "DELETE /me/tokens/current", "PUT /me/devices/{id}", "DELETE /me/devices/{id}", "POST /invitations/{id}/decline",
		"GET /workspaces/{w}", "GET /workspaces/{w}/members", "PATCH /workspaces/{w}/members/{id}", "DELETE /workspaces/{w}/members/{id}",
	}
	routes := h.routes(t, carol, h.newTeam(t, "Other"))
	h.app.cfg.Builds.TermsVersion = "2027-01" // They signed in before there were terms.
	for _, accepted := range []bool{false, true} {
		if accepted {
			h.must(t, h.store.AcceptTerms(t.Context(), store.TermsAcceptance{UserID: bob.ID, Version: "2027-01", Place: store.TermsAtSignIn, AcceptedAt: h.clock}))
		}
		for _, route := range routes {
			var values []string
			if route.values != nil {
				values = route.values(bob)
			}
			method, path := fillPattern(route.pattern, values)
			value, _ := h.token(t, bob, allScopes...)
			want, code := route.status, cloudapi.Code("")
			if !accepted && !slices.Contains(open, route.pattern) && route.scope != cloudapi.ScopeOperator {
				want, code = http.StatusForbidden, cloudapi.CodeTermsRequired
			}
			if status, refused := h.call(t, value, method, path, route.body); status != want || refused.Code != code {
				t.Errorf("%s with the terms accepted %t = %d %+v, want %d %q", route.pattern, accepted, status, refused, want, code)
			}
		}
	}
}

func TestOldClientsMustUpdate(t *testing.T) {
	h := newAPIHarness(t, func(b *config.Builds) { b.MinimumClients = map[string]string{"ios": "1.10.0"} })
	value, _ := h.token(t, h.alice, cloudapi.AppScopes...)
	client := func(name string) *cloudapi.Client {
		return cloudapi.New(h.server.URL, cloudapi.Options{Token: value, Name: name})
	}
	_, err := client("ios/1.9.3").Me(t.Context())
	wantCode(t, "an old client", err, cloudapi.CodeClientOutdated)
	if refused, ok := err.(*cloudapi.Error); !ok || refused.Status != http.StatusUpgradeRequired {
		t.Errorf("status for an old client: %v", err)
	}
	_, err = client("ios/1.9.3").Pair(t.Context(), cloudapi.PairRequest{Code: "x", Client: cloudapi.ClientApp})
	wantCode(t, "pairing of an old client", err, cloudapi.CodeClientOutdated)
	_, err = client("ios/1.9.3").ApproveBuild(t.Context(), "1", cloudapi.Approval{})
	wantCode(t, "a missing route for an old client", err, cloudapi.CodeClientOutdated)
	if meta, err := client("ios/1.9.3").Meta(t.Context()); err != nil || meta.MinimumClients["ios"] != "1.10.0" {
		t.Errorf("meta for an old client = %+v, %v", meta, err)
	}
	for _, name := range []string{"ios/1.10.0", "ios/2.0.0", "android/1.0.0", "ci/1", ""} {
		if _, err := client(name).Me(t.Context()); err != nil {
			t.Errorf("client %q: %v", name, err)
		}
	}
}

// TestAPIKeepsCustomerTextOut checks that a refusal repeats nothing that a customer or an operator wrote.
func TestAPIKeepsCustomerTextOut(t *testing.T) {
	h := newAPIHarness(t, nil)
	client := h.client(t, h.alice, cloudapi.AppScopes...)
	start := func(in cloudapi.StartBuild) error {
		_, err := client.StartBuild(t.Context(), apiID(h.team.ID), in, cloudapi.NewIdempotencyKey())
		return err
	}
	wrong := func(what string, err error) {
		t.Helper()
		refused, ok := err.(*cloudapi.Error)
		if !ok || refused.Message != apiMessages[refused.Code] || refused.Message == "" {
			t.Errorf("%s: %v", what, err)
		}
	}
	wrong("ref", start(cloudapi.StartBuild{RepositoryID: "101", Ref: "--customer-text", Target: "linux_x64"}))
	wrong("target", start(cloudapi.StartBuild{RepositoryID: "101", Ref: "main", Target: "customer-text"}))
	h.github.files = map[int64][]string{101: {"customer-text/nsgo.yaml"}}
	wrong("app directory", start(cloudapi.StartBuild{RepositoryID: "101", Ref: "main", Target: "linux_x64"}))
	h.must(t, h.store.SuspendWorkspace(t.Context(), h.team.ID, "customer-text"))
	wrong("suspended", start(cloudapi.StartBuild{RepositoryID: "101", Ref: "main", Target: "linux_x64"}))
	for code := range refusalStatus {
		if apiMessages[code] == "" {
			t.Errorf("the API has no text for %s", code)
		}
	}
	if len(apiMessages) != len(refusalStatus) {
		t.Errorf("the API has %d texts for %d codes", len(apiMessages), len(refusalStatus))
	}
}

func TestAPILists(t *testing.T) {
	h := newAPIHarness(t, nil)
	client := h.client(t, h.alice, cloudapi.AppScopes...)
	for range 3 {
		h.newBuild(t)
	}
	team := apiID(h.team.ID)
	first, err := client.Builds(t.Context(), team, cloudapi.BuildFilter{Limit: 2})
	if err != nil || len(first.Items) != 2 || first.Next == "" {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	rest, err := client.Builds(t.Context(), team, cloudapi.BuildFilter{Limit: 2, Before: first.Next})
	if err != nil || len(rest.Items) != 1 || rest.Next != "" {
		t.Fatalf("second page = %+v, %v", rest, err)
	}
	for name, filter := range map[string]cloudapi.BuildFilter{
		"an unknown state":      {Status: []cloudapi.BuildStatus{"paused"}},
		"an unknown target":     {Target: "amiga"},
		"another repository":    {RepositoryID: "999"},
		"a state without a run": {Status: []cloudapi.BuildStatus{cloudapi.BuildAwaitingApproval}},
	} {
		if page, err := client.Builds(t.Context(), team, filter); err != nil || page.Items == nil || len(page.Items) != 0 {
			t.Errorf("builds with %s = %+v, %v", name, page, err)
		}
	}
	if page, err := client.Builds(t.Context(), team, cloudapi.BuildFilter{Status: []cloudapi.BuildStatus{"paused", cloudapi.BuildQueued}}); err != nil || len(page.Items) != 3 {
		t.Errorf("builds with a known and an unknown state = %+v, %v", page, err)
	}
	value, _ := h.token(t, h.alice, cloudapi.ScopeRead)
	for path, field := range map[string]string{
		"/builds?limit=0": "limit", "/builds?limit=101": "limit", "/builds?limit=x": "limit", "/builds?before=x": "before", "/builds?repository=x": "repository",
		"/audit?limit=101": "limit", "/audit?before=x": "before",
	} {
		if status, refused := h.call(t, value, http.MethodGet, "/workspaces/"+team+path, ""); status != http.StatusBadRequest || refused.Field != field {
			t.Errorf("%s = %d %+v", path, status, refused)
		}
	}
	for i := range 3 {
		h.app.auditWorkspace(context.Background(), h.team.ID, "alice", "tested", apiID(int64(i)))
	}
	seen := []string{}
	for event, err := range cloudapi.All(t.Context(), func(ctx context.Context, before string) (cloudapi.Page[cloudapi.Event], error) {
		return client.Audit(ctx, team, before)
	}) {
		h.must(t, err)
		seen = append(seen, event.Subject)
	}
	if !slices.Equal(seen[:3], []string{"2", "1", "0"}) {
		t.Errorf("audit = %v", seen)
	}
}

// TestRightsNeedTheScopeToo shows an owner what a token may do that has fewer scopes than its person has rights.
func TestRightsNeedTheScopeToo(t *testing.T) {
	h := newAPIHarness(t, nil)
	open, ended := apiID(h.newBuild(t).ID), h.newBuild(t)
	h.end(t, ended, store.BuildFailed)
	for name, tc := range map[string]struct {
		scopes    []cloudapi.Scope
		workspace cloudapi.WorkspaceRights
		open      cloudapi.BuildRights
		ended     cloudapi.BuildRights
	}{
		"read alone": {scopes: []cloudapi.Scope{cloudapi.ScopeRead}},
		"build":      {[]cloudapi.Scope{cloudapi.ScopeRead, cloudapi.ScopeBuild}, cloudapi.WorkspaceRights{Build: true}, cloudapi.BuildRights{Cancel: true}, cloudapi.BuildRights{Retry: true}},
		"manage":     {scopes: []cloudapi.Scope{cloudapi.ScopeRead, cloudapi.ScopeManage}, workspace: cloudapi.WorkspaceRights{Manage: true}},
	} {
		client := h.client(t, h.alice, tc.scopes...)
		workspace, err := client.Workspace(t.Context(), apiID(h.team.ID))
		if err != nil || workspace.Rights != tc.workspace {
			t.Errorf("%s: workspace %+v, %v, want %+v", name, workspace.Rights, err, tc.workspace)
		}
		if build, err := client.Build(t.Context(), open); err != nil || build.Rights != tc.open {
			t.Errorf("%s: open build %+v, %v, want %+v", name, build.Rights, err, tc.open)
		}
		if build, err := client.Build(t.Context(), apiID(ended.ID)); err != nil || build.Rights != tc.ended {
			t.Errorf("%s: ended build %+v, %v, want %+v", name, build.Rights, err, tc.ended)
		}
	}
}
