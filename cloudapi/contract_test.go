package cloudapi_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/cloudapi/sandbox"
)

func ptr[T any](v T) *T { return &v }

func newSandbox(t *testing.T, role cloudapi.Role) (*sandbox.Server, *httptest.Server) {
	t.Helper()
	cloud := sandbox.New("ada")
	cloud.AddWorkspace(cloudapi.Workspace{
		WorkspaceRef: cloudapi.WorkspaceRef{ID: "w1", Name: "acme", Role: role}, Plan: cloudapi.Plan{ID: "starter", Name: "Starter"},
		Usage: cloudapi.Usage{IncludedCredits: ptr(int64(600)), IncludedBuilds: ptr(int64(150))},
	}, []cloudapi.Repository{{ID: "r1", FullName: "acme/notes", Private: true}, {ID: "r2", FullName: "acme/site"}}, []cloudapi.Target{
		{ID: "android_arm64", Name: "Android", Store: true, Pools: []cloudapi.Pool{cloudapi.PoolPlatform, cloudapi.PoolSelf}},
		{ID: "web", Name: "Web", Pools: []cloudapi.Pool{cloudapi.PoolPlatform}},
	})
	server := httptest.NewServer(cloud)
	t.Cleanup(server.Close)
	return cloud, server
}

func signedIn(cloud *sandbox.Server, server *httptest.Server) *cloudapi.Client {
	return cloudapi.New(server.URL, cloudapi.Options{Token: cloud.Token(cloudapi.AppScopes...), Name: "ios/1.2.0"})
}

func wantCode(t *testing.T, err error, code cloudapi.Code) {
	t.Helper()
	if got := cloudapi.CodeOf(err); got != code {
		t.Errorf("got code %q (%v), want %q", got, err, code)
	}
}

func TestSignInThroughTheBrowser(t *testing.T) {
	cloud, server := newSandbox(t, cloudapi.RoleOwner)
	client := cloudapi.New(server.URL, cloudapi.Options{})
	auth := cloudapi.NewAuthorization(cloudapi.ClientApp, "Ada's phone", cloudapi.AppScopes)
	callback, err := cloud.Authorize(auth.URL(server.URL, cloudapi.AppRedirect))
	if err != nil {
		t.Fatal(err)
	}
	request, err := auth.Exchange(callback)
	if err != nil {
		t.Fatal(err)
	}
	stolen := request
	stolen.Verifier = "another"
	_, err = client.ExchangeCode(t.Context(), stolen)
	wantCode(t, err, cloudapi.CodeUnauthenticated)
	_, err = client.ExchangeCode(t.Context(), request)
	wantCode(t, err, cloudapi.CodeUnauthenticated) // A code works once, also after a wrong verifier.

	callback, err = cloud.Authorize(auth.URL(server.URL, cloudapi.AppRedirect))
	if err != nil {
		t.Fatal(err)
	}
	if request, err = auth.Exchange(callback); err != nil {
		t.Fatal(err)
	}
	token, err := client.ExchangeCode(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if token.User.Login != "ada" || !slices.Equal(token.Scopes, cloudapi.AppScopes) || time.Until(token.ExpiresAt) < 89*24*time.Hour {
		t.Fatalf("token: %+v", token.User)
	}
	client = cloudapi.New(server.URL, cloudapi.Options{Token: token.Token})
	me, err := client.Me(t.Context())
	if err != nil || me.User.Login != "ada" || len(me.Workspaces) != 1 || me.Workspaces[0].Role != cloudapi.RoleOwner {
		t.Fatalf("me: %+v, %v", me, err)
	}
	tokens, err := client.Tokens(t.Context())
	if err != nil || len(tokens.Items) != 1 || tokens.Items[0].Name != "Ada's phone" || !tokens.Items[0].Current {
		t.Fatalf("tokens: %+v, %v", tokens, err)
	}
	if err := client.RevokeToken(t.Context(), cloudapi.CurrentToken); err != nil {
		t.Fatal(err)
	}
	_, err = client.Me(t.Context())
	wantCode(t, err, cloudapi.CodeUnauthenticated)
}

func TestPairing(t *testing.T) {
	cloud, server := newSandbox(t, cloudapi.RoleDeveloper)
	address, code, err := cloudapi.ParsePairingURL(cloudapi.PairingURL(server.URL, cloud.PairingCode()), true)
	if err != nil || address != server.URL {
		t.Fatalf("pairing address %q: %v", address, err)
	}
	client := cloudapi.New(address, cloudapi.Options{})
	request := cloudapi.PairRequest{Code: code, Client: cloudapi.ClientApp, Device: "Phone"}
	if token, err := client.Pair(t.Context(), request); err != nil || token.Token == "" {
		t.Fatalf("pair: %v", err)
	}
	_, err = client.Pair(t.Context(), request)
	wantCode(t, err, cloudapi.CodeUnauthenticated)

	request.Code = " " + strings.ToLower(strings.ReplaceAll(cloud.PairingCode(), "-", " "))
	if _, err := client.Pair(t.Context(), request); err != nil {
		t.Errorf("a code as people type it: %v", err)
	}

	request.Code = cloud.PairingCode()
	cloud.Now = func() time.Time { return time.Now().Add(6 * time.Minute) }
	_, err = client.Pair(t.Context(), request)
	wantCode(t, err, cloudapi.CodeUnauthenticated)
}

func TestBuildsPageAndFilter(t *testing.T) {
	cloud, server := newSandbox(t, cloudapi.RoleOwner)
	client := signedIn(cloud, server)
	for i := range 7 {
		b := cloudapi.Build{Workspace: "w1", Repository: "acme/notes", Target: "web", Status: cloudapi.BuildSucceeded, CreatedBy: "ada", CreatedAt: time.Now()}
		if i%2 == 1 {
			b.Repository, b.Target, b.Status, b.CreatedBy = "acme/site", "ios", cloudapi.BuildFailed, "bob"
		}
		cloud.AddBuild(cloudapi.BuildDetail{Build: b})
	}
	pages := 0
	list := func(filter cloudapi.BuildFilter) (numbers []int64) {
		pages = 0
		for b, err := range cloudapi.All(t.Context(), func(ctx context.Context, before string) (cloudapi.Page[cloudapi.Build], error) {
			pages++
			filter.Before = before
			return client.Builds(ctx, "w1", filter)
		}) {
			if err != nil {
				t.Fatal(err)
			}
			numbers = append(numbers, b.Number)
		}
		return numbers
	}
	if got := list(cloudapi.BuildFilter{Limit: 3}); !slices.Equal(got, []int64{7, 6, 5, 4, 3, 2, 1}) || pages != 3 {
		t.Errorf("all builds in %d pages: %v", pages, got)
	}
	for name, filter := range map[string]cloudapi.BuildFilter{
		"status":     {Status: []cloudapi.BuildStatus{cloudapi.BuildFailed, cloudapi.BuildError}},
		"repository": {RepositoryID: "r2"},
		"target":     {Target: "ios"},
	} {
		if got := list(filter); !slices.Equal(got, []int64{6, 4, 2}) {
			t.Errorf("by %s: %v", name, got)
		}
	}
	if got := list(cloudapi.BuildFilter{Mine: true}); !slices.Equal(got, []int64{7, 5, 3, 1}) {
		t.Errorf("mine: %v", got)
	}
	_, err := client.Builds(t.Context(), "w2", cloudapi.BuildFilter{})
	wantCode(t, err, cloudapi.CodeNotFound)
}

func TestStartBuildOnce(t *testing.T) {
	cloud, server := newSandbox(t, cloudapi.RoleDeveloper)
	client := signedIn(cloud, server)
	key := cloudapi.NewIdempotencyKey()
	request := cloudapi.StartBuild{RepositoryID: "r1", Ref: "main", Target: "android_arm64"}
	first, err := client.StartBuild(t.Context(), "w1", request, key)
	if err != nil || first.Status != cloudapi.BuildQueued || !first.Rights.Cancel || first.Rights.Retry {
		t.Fatalf("start: %+v, %v", first, err)
	}
	again, err := client.StartBuild(t.Context(), "w1", request, key)
	if err != nil || again.ID != first.ID {
		t.Fatalf("the same key started build %q beside %q: %v", again.ID, first.ID, err)
	}
	request.Ref = "release"
	_, err = client.StartBuild(t.Context(), "w1", request, key)
	wantCode(t, err, cloudapi.CodeIdempotencyConflict)

	for _, c := range []struct {
		request cloudapi.StartBuild
		code    cloudapi.Code
		field   string
	}{
		{cloudapi.StartBuild{RepositoryID: "r1", Ref: "main", Target: "web", Channel: cloudapi.ChannelStore}, cloudapi.CodeInvalidField, "channel"},
		{cloudapi.StartBuild{RepositoryID: "r1", Ref: "main", Target: "web", AppDir: "../other"}, cloudapi.CodeInvalidField, "app_dir"},
		{cloudapi.StartBuild{RepositoryID: "r1", Ref: "main", Target: "web", Pool: cloudapi.PoolSelf}, cloudapi.CodeTargetUnavailable, "target"},
		{cloudapi.StartBuild{RepositoryID: "r1", Ref: "missing", Target: "web"}, cloudapi.CodeRefNotFound, "ref"},
		{cloudapi.StartBuild{RepositoryID: "r9", Ref: "main", Target: "web"}, cloudapi.CodeNotFound, "repository_id"},
	} {
		_, err := client.StartBuild(t.Context(), "w1", c.request, cloudapi.NewIdempotencyKey())
		wantCode(t, err, c.code)
		if refused, ok := err.(*cloudapi.Error); ok && (refused.Field != c.field || refused.RequestID == "") {
			t.Errorf("%+v: field %q, request %q", c.request, refused.Field, refused.RequestID)
		}
	}
}

func TestStartBuildsOnce(t *testing.T) {
	cloud, server := newSandbox(t, cloudapi.RoleDeveloper)
	client := signedIn(cloud, server)
	key := cloudapi.NewIdempotencyKey()
	meta, err := client.Meta(t.Context())
	if err != nil || !slices.Contains(meta.Features, cloudapi.FeatureBatch) {
		t.Fatalf("meta: %+v, %v", meta, err)
	}
	count := func() int {
		t.Helper()
		page, err := client.Builds(t.Context(), "w1", cloudapi.BuildFilter{})
		if err != nil {
			t.Fatal(err)
		}
		return len(page.Items)
	}
	before := count()
	request := cloudapi.StartBuilds{RepositoryID: "r1", Ref: "main", Targets: []string{"android_arm64", "web"}}
	first, err := client.StartBuilds(t.Context(), "w1", request, key)
	if err != nil || len(first) != 2 || first[0].Target != "android_arm64" || first[1].Target != "web" || first[0].CommitSHA != first[1].CommitSHA {
		t.Fatalf("start: %+v, %v", first, err)
	}
	again, err := client.StartBuilds(t.Context(), "w1", request, key)
	if err != nil || len(again) != 2 || again[0].ID != first[0].ID || again[1].ID != first[1].ID || count() != before+2 {
		t.Fatalf("the same key started %+v: %v", again, err)
	}
	for _, targets := range [][]string{{}, {"web", "web"}, {"web", "atari"}} {
		request.Targets = targets
		if _, err := client.StartBuilds(t.Context(), "w1", request, cloudapi.NewIdempotencyKey()); err == nil {
			t.Errorf("%v was started", targets)
		}
	}
	if count() != before+2 {
		t.Error("a refused request started a build")
	}
}

func TestCancelAndRetry(t *testing.T) {
	cloud, server := newSandbox(t, cloudapi.RoleDeveloper)
	client := signedIn(cloud, server)
	id := cloud.AddBuild(cloudapi.BuildDetail{Build: cloudapi.Build{Workspace: "w1", Repository: "acme/notes", CommitSHA: "abc", Status: cloudapi.BuildRunning}})
	cancelled, err := client.CancelBuild(t.Context(), id)
	if err != nil || cancelled.Status != cloudapi.BuildCancelled || cancelled.Rights.Cancel || !cancelled.Rights.Retry {
		t.Fatalf("cancel: %+v, %v", cancelled, err)
	}
	_, err = client.CancelBuild(t.Context(), id)
	wantCode(t, err, cloudapi.CodeAlreadyEnded)
	same, err := client.RetryBuild(t.Context(), id, cloudapi.RetryBuild{SameCommit: true}, cloudapi.NewIdempotencyKey())
	if err != nil || same.CommitSHA != "abc" || same.ID == id || same.Status != cloudapi.BuildQueued {
		t.Fatalf("retry: %+v, %v", same, err)
	}
	latest, err := client.RetryBuild(t.Context(), id, cloudapi.RetryBuild{}, cloudapi.NewIdempotencyKey())
	if err != nil || latest.CommitSHA == "abc" {
		t.Fatalf("retry of the ref: %+v, %v", latest, err)
	}
}

func TestRoleScopeAndVersion(t *testing.T) {
	cloud, server := newSandbox(t, cloudapi.RoleViewer)
	start := cloudapi.StartBuild{RepositoryID: "r1", Ref: "main", Target: "web"}
	_, err := signedIn(cloud, server).StartBuild(t.Context(), "w1", start, "k1")
	wantCode(t, err, cloudapi.CodeForbiddenRole)
	reader := cloudapi.New(server.URL, cloudapi.Options{Token: cloud.Token(cloudapi.ScopeRead)})
	_, err = reader.StartBuild(t.Context(), "w1", start, "k2")
	wantCode(t, err, cloudapi.CodeForbiddenScope)
	wantCode(t, reader.RevokeToken(t.Context(), "1"), cloudapi.CodeForbiddenScope)
	if err := reader.RevokeToken(t.Context(), cloudapi.CurrentToken); err != nil {
		t.Errorf("a token could not end itself: %v", err)
	}
	_, err = reader.Me(t.Context())
	wantCode(t, err, cloudapi.CodeUnauthenticated)

	cloud.Meta.MinimumClients = map[string]string{"ios": "1.10.0"}
	_, err = signedIn(cloud, server).Me(t.Context())
	wantCode(t, err, cloudapi.CodeClientOutdated)
	if refused, ok := err.(*cloudapi.Error); !ok || refused.Status != http.StatusUpgradeRequired {
		t.Errorf("status of an outdated client: %v", err)
	}
	if meta, err := signedIn(cloud, server).Meta(t.Context()); err != nil || meta.MinimumClients["ios"] != "1.10.0" {
		t.Errorf("an outdated client must still read what the server offers: %+v, %v", meta, err)
	}
}

func TestPackageLink(t *testing.T) {
	cloud, server := newSandbox(t, cloudapi.RoleViewer)
	client := signedIn(cloud, server)
	data := []byte("a package")
	good, old := cloud.NewPackage("notes.apk", data, time.Now().Add(time.Hour)), cloud.NewPackage("old.apk", []byte("old"), time.Now().Add(-time.Hour))
	id := cloud.AddBuild(cloudapi.BuildDetail{Build: cloudapi.Build{Workspace: "w1", Status: cloudapi.BuildSucceeded}, Packages: []cloudapi.Package{good, old}})
	link, err := client.PackageLink(t.Context(), id, good.ID, cloudapi.LinkInstall)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get(link.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, _ := io.ReadAll(resp.Body)
	sum := sha256.Sum256(got)
	if hex.EncodeToString(sum[:]) != link.SHA256 || link.Size != int64(len(data)) {
		t.Errorf("downloaded %q for %+v", got, link)
	}
	_, err = client.PackageLink(t.Context(), id, old.ID, cloudapi.LinkInstall)
	wantCode(t, err, cloudapi.CodeNotFound)
}

func TestLogs(t *testing.T) {
	cloud, server := newSandbox(t, cloudapi.RoleViewer)
	client := signedIn(cloud, server)
	id := cloud.AddBuild(cloudapi.BuildDetail{Build: cloudapi.Build{Workspace: "w1", Status: cloudapi.BuildRunning}}, "one", "two", "three")
	texts := func(p cloudapi.LogPage) (out []string) {
		for _, line := range p.Lines {
			out = append(out, line.Text)
		}
		return out
	}
	tail, err := client.Logs(t.Context(), id, cloudapi.LogQuery{Tail: 2})
	if err != nil || !slices.Equal(texts(tail), []string{"two", "three"}) || tail.Done {
		t.Fatalf("tail: %+v, %v", tail, err)
	}
	earlier, err := client.Logs(t.Context(), id, cloudapi.LogQuery{Before: tail.Lines[0].ID})
	if err != nil || !slices.Equal(texts(earlier), []string{"one"}) {
		t.Fatalf("earlier: %+v, %v", earlier, err)
	}

	got, first := []string{}, make(chan struct{})
	followed := make(chan error, 1)
	go func() {
		followed <- client.FollowLogs(t.Context(), id, tail.Next, func(p cloudapi.LogPage) {
			got = append(got, texts(p)...)
			if len(got) == 1 {
				close(first)
			}
		}, func(err error) { t.Error(err) })
	}()
	cloud.UpdateBuild(id, nil, "four")
	<-first
	cloud.UpdateBuild(id, func(b *cloudapi.BuildDetail) { b.Status = cloudapi.BuildSucceeded }, "five")
	if err := <-followed; err != nil || !slices.Equal(got, []string{"four", "five"}) {
		t.Fatalf("followed %v: %v", got, err)
	}
}

func TestTransportWithoutNetwork(t *testing.T) {
	cloud, _ := newSandbox(t, cloudapi.RoleOwner)
	client := cloudapi.New("https://cloud.example", cloudapi.Options{Token: cloud.Token(cloudapi.AppScopes...), Transport: cloud.Transport()})
	if me, err := client.Me(t.Context()); err != nil || me.User.Login != "ada" {
		t.Fatalf("me: %+v, %v", me, err)
	}
	id := cloud.AddBuild(cloudapi.BuildDetail{Build: cloudapi.Build{Workspace: "w1", Status: cloudapi.BuildRunning}})
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(20*time.Millisecond, cancel)
	if _, err := client.Logs(ctx, id, cloudapi.LogQuery{Wait: cloudapi.LongestLogWait}); err == nil {
		t.Error("a cancelled wait must end with an error")
	}
}

func TestTransportLeavesTheRequestAlone(t *testing.T) {
	cloud, _ := newSandbox(t, cloudapi.RoleOwner)
	r := httptest.NewRequest(http.MethodGet, "https://cloud.example"+cloudapi.BasePath+"/workspaces/w1", nil)
	resp, err := cloud.Transport().RoundTrip(r)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("answer: %+v, %v", resp, err)
	}
	if r.Pattern != "" || r.PathValue("w") != "" {
		t.Errorf("the server wrote %q into the caller's request", r.Pattern)
	}
}

func TestRoutesTheSandboxLacks(t *testing.T) {
	cloud, server := newSandbox(t, cloudapi.RoleOwner)
	_, err := signedIn(cloud, server).Members(t.Context(), "w1")
	wantCode(t, err, cloudapi.CodeNotFound)
}

func TestAuthorizeRefusesAnotherRedirect(t *testing.T) {
	cloud, server := newSandbox(t, cloudapi.RoleOwner)
	auth := cloudapi.NewAuthorization(cloudapi.ClientApp, "Phone", cloudapi.AppScopes)
	if _, err := cloud.Authorize(auth.URL(server.URL, "https://evil.example/auth")); err == nil {
		t.Error("a redirect to another site was allowed")
	}
	u, _ := url.Parse(auth.URL(server.URL, cloudapi.AppRedirect))
	q := u.Query()
	q.Del("code_challenge")
	u.RawQuery = q.Encode()
	if _, err := cloud.Authorize(u.String()); err == nil {
		t.Error("a sign-in without PKCE was allowed")
	}
}
