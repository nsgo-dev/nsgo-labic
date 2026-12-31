package server

import (
	"context"
	"errors"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/signing"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

var (
	listedBuild = regexp.MustCompile(`<td class="go"><a href="/builds/(\d+)">`)
	olderLink   = regexp.MustCompile(`href="([^"]+)" rel="next">Older`)
)

// listed follows the list from an address to its end and returns the builds of each page.
func (b *buildHarness) listed(t *testing.T, address string) (pages [][]string) {
	t.Helper()
	for address != "" {
		if len(pages) > 10 {
			t.Fatal("the list has no end")
		}
		resp, page := b.get(t, address)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s = %d", address, resp.StatusCode)
		}
		ids := []string{}
		for _, match := range listedBuild.FindAllStringSubmatch(page, -1) {
			ids = append(ids, match[1])
		}
		pages, address = append(pages, ids), ""
		if next := olderLink.FindStringSubmatch(page); next != nil {
			address, _, _ = strings.Cut(html.UnescapeString(next[1]), "#")
		}
	}
	return pages
}

func TestEveryBuildIsReachable(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	ctx := context.Background()
	want := map[string][]string{}
	for i := range 51 {
		build := store.Build{WorkspaceID: h.workspaceID, UserID: 1, RepositoryGitHubID: 101, Repository: "acme/one", Ref: "main", CommitSHA: strconv.Itoa(1000 + i), AppDir: ".",
			Target: "linux_x64", HostOS: store.OSLinux, Pool: store.PoolPlatform}
		if i%2 == 1 {
			build.RepositoryGitHubID, build.Target = 102, "web"
		}
		created, err := h.store.CreateBuild(ctx, build, store.BuildLimits{Credits: -1, Builds: -1, MaxMinutes: 1}, h.clock, h.clock)
		if err != nil {
			t.Fatal(err)
		}
		key := []string{"/builds", "/builds?repository=102&target=web&status=failed"}
		if i%2 == 0 || i < 3 {
			key = key[:1]
		} else if _, _, err := h.store.FinishBuild(ctx, created.ID, store.BuildFailed, "", h.clock); err != nil {
			t.Fatal(err)
		}
		for _, address := range key {
			want[address] = append(want[address], strconv.FormatInt(created.ID, 10))
		}
	}
	for address, ids := range want {
		slices.Reverse(ids)
		pages := h.listed(t, address)
		if got := slices.Concat(pages...); !slices.Equal(got, ids) {
			t.Errorf("%s lists %v, want %v", address, got, ids)
		}
		if len(pages) != pageCount(len(ids), listPageSize) || len(pages) < 2 {
			t.Errorf("%s has %d pages", address, len(pages))
		}
	}
	if _, page := h.get(t, "/builds?target=ios"); !strings.Contains(page, "No builds match.") || !strings.Contains(page, `<option value="ios" selected>iOS</option>`) {
		t.Error("an empty result does not show its filter")
	}
	if resp, _ := h.get(t, "/builds?before=x"); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("a broken cursor = %d", resp.StatusCode)
	}
}

func TestWrongAppFolderKeepsTheForm(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	h.github.files = map[int64][]string{101: {"apps/notes/nsgo.yaml"}}
	form := url.Values{"app_dir": {"apps/note"}, "ref": {"release/1"}, "target": {"windows_x64"}, "channel": {"store"}}
	resp, page := h.postFormBody(t, "/builds", h.form(t, form))
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("wrong folder = %d", resp.StatusCode)
	}
	for _, want := range []string{
		"acme/one has no apps/note/nsgo.yaml at release/1.", `name="app_dir" value="apps/note"`, `name="ref" value="release/1"`,
		`name="target" value="windows_x64" checked`, `name="channel" value="store" checked`, `role="alert"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page has no %s", want)
		}
	}
	if builds, _ := h.store.BuildsByWorkspace(context.Background(), h.workspaceID, store.BuildFilter{Limit: 1}); len(builds) != 0 {
		t.Fatalf("a refused build exists: %+v", builds)
	}
	form["app_dir"] = []string{"apps/notes"}
	if build := h.startTarget(t, form); build.AppDir != "apps/notes" {
		t.Fatalf("build = %+v", build)
	}
	// The check is a help and not a gate: an outage does not stop builds.
	h.github.fileErr = errors.New("outage")
	h.start(t)
	// A slow answer must not use up the time that the request needs to create the build.
	if wait := time.Until(h.github.fileDeadline); wait > projectFileWait {
		t.Errorf("the lookup may take %s", wait)
	}
}

func TestIDsOutsideTheRangeAreUnknown(t *testing.T) {
	for value, want := range map[string]int64{"7": 7, "": 0, "x": 0, "9223372036854775808": 0} {
		if got := idOf(value); got != want {
			t.Errorf("idOf(%q) = %d, want %d", value, got, want)
		}
	}
}

func TestRefusalLeadsToTheFix(t *testing.T) {
	h := newBuildHarness(t, "", "")
	if resp, page := h.postFormBody(t, "/builds", h.form(t, nil)); resp.StatusCode != http.StatusPaymentRequired || !strings.Contains(page, `<a href="/billing">Open billing</a>`) {
		t.Errorf("private repository on the free plan = %d, without a link to billing", resp.StatusCode)
	}
	if resp, page := h.postFormBody(t, "/builds", h.form(t, url.Values{"repository": {"999"}})); resp.StatusCode != http.StatusNotFound || !strings.Contains(page, `<a href="/repositories">Open repositories</a>`) {
		t.Errorf("unknown repository = %d, without a link to repositories", resp.StatusCode)
	}
	resp, page := h.get(t, "/builds/999")
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(page, `class="rail"`) || !strings.Contains(page, `href="/repositories"`) {
		t.Errorf("an unknown build = %d, without the navigation", resp.StatusCode)
	}
}

func TestRefusedFormsKeepWhatWasTyped(t *testing.T) {
	h := newBuildHarness(t, "", "enterprise")
	for name, tc := range map[string]struct {
		path string
		form url.Values
		want []string
	}{
		"trigger": {"/builds/triggers", url.Values{"ref_kind": {"branch"}, "pattern": {"rel ease"}, "target": {"web"}},
			[]string{`name="pattern" value="rel ease"`, `name="ref_kind" value="branch" checked`, `name="target" value="web" checked`}},
		"variable": {"/builds/secrets", url.Values{"kind": {"file"}, "name": {"/abs"}, "value": {"typed-value"}},
			[]string{`<details class="adder" name="credential" open><summary>`, `name="name" value="/abs"`, `<option value="file" selected>`}},
		"signing refs": {"/builds/signing-refs", url.Values{"branches": {"main"}, "tags": {"v* ["}}, []string{`id="signing-refs"`, `name="branches" value="main"`, `name="tags" value="v* ["`}},
		"workspace":    {"/workspaces", url.Values{"name": {"-Acme"}}, []string{`name="name" value="-Acme"`}},
		"host":         {"/workspace/hosts", url.Values{"name": {"-mac"}, "os": {"linux"}}, []string{`name="name" value="-mac"`, `<option value="linux" selected>`}},
	} {
		resp, page := h.postFormBody(t, tc.path, h.form(t, tc.form))
		if resp.StatusCode != http.StatusBadRequest || strings.Count(page, `role="alert"`) != 1 {
			t.Errorf("%s = %d with %d messages", name, resp.StatusCode, strings.Count(page, `role="alert"`))
		}
		for _, want := range tc.want {
			if !strings.Contains(page, want) {
				t.Errorf("%s: the page has no %s", name, want)
			}
		}
		if strings.Contains(page, "typed-value") {
			t.Errorf("%s: the page repeats a secret", name)
		}
	}
	status, page := h.upload(t, url.Values{"kind": {signing.AndroidKeystore}, "password": {"typed-password"}, "alias": {"release"}}, jksFile("another"))
	if status != http.StatusBadRequest || !strings.Contains(page, `name="alias" value="release"`) || strings.Contains(page, "typed-password") {
		t.Errorf("keystore = %d, without its alias or with its password", status)
	}
}

func TestDefaultBranchIsProposed(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	h.github.repos["alice-token"][10] = []githubclient.Repo{{ID: 101, FullName: "acme/one", Private: true}}
	if got := h.send(t, "/repositories/refresh", nil); got != http.StatusSeeOther {
		t.Fatalf("refresh = %d", got)
	}
	if _, page := h.get(t, "/builds/new"); !strings.Contains(page, `name="ref" value="main"`) || strings.Contains(page, `data-branch="main"`) {
		t.Fatal("a repository without a known branch does not propose main")
	}
	h.github.repos["alice-token"][10] = []githubclient.Repo{{ID: 101, FullName: "acme/one", Private: true, DefaultBranch: "trunk"}}
	if got := h.send(t, "/repositories/refresh", nil); got != http.StatusSeeOther {
		t.Fatalf("refresh = %d", got)
	}
	if _, page := h.get(t, "/builds/new"); !strings.Contains(page, `name="ref" value="trunk"`) || !strings.Contains(page, `data-branch="trunk"`) {
		t.Fatal("the default branch is not proposed")
	}
	h.start(t)
	repos, err := h.store.WorkspaceRepositories(context.Background(), h.workspaceID)
	if err != nil || len(repos) != 1 || repos[0].DefaultBranch != "trunk" {
		t.Fatalf("repositories = %+v, %v", repos, err)
	}
}

func TestBuildAgain(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	ctx := context.Background()
	h.github.files = map[int64][]string{101: {"apps/notes/nsgo.yaml"}}
	first := h.startTarget(t, url.Values{"app_dir": {"apps/notes"}, "target": {"windows_x64"}, "channel": {"store"}, "ref": {"release/1"}})
	path := "/builds/" + strconv.FormatInt(first.ID, 10)
	if _, page := h.get(t, path); strings.Contains(page, "Build again") || !strings.Contains(page, "Cancel build") {
		t.Fatal("an open build offers to build again")
	}
	if got := h.send(t, path+"/cancel", nil); got != http.StatusSeeOther {
		t.Fatalf("cancel = %d", got)
	}
	// A second click finds that the build has ended, which its page shows.
	if got := h.send(t, path+"/cancel", nil); got != http.StatusSeeOther {
		t.Fatalf("second cancel = %d", got)
	}
	if _, page := h.get(t, path); !strings.Contains(page, "Build again") || strings.Contains(page, "Cancel build") {
		t.Fatal("an ended build does not offer to build again")
	}
	h.github.head = strings.Repeat("b", 40) // The branch moves on.
	if got := h.send(t, path+"/retry", nil); got != http.StatusSeeOther {
		t.Fatalf("retry = %d", got)
	}
	again := h.latest(t)
	if again.ID == first.ID || again.CommitSHA != first.CommitSHA || again.Ref != first.Ref || again.AppDir != first.AppDir || again.Target != first.Target ||
		again.Channel != first.Channel || again.CreatedBy != "alice" || again.Status != store.BuildLaunching {
		t.Fatalf("again = %+v", again)
	}
	// The plan and the access can have changed since.
	if err := h.store.SetWorkspacePlan(ctx, h.workspaceID, ""); err != nil {
		t.Fatal(err)
	}
	resp, page := h.postFormBody(t, path+"/retry", h.form(t, nil))
	if resp.StatusCode != http.StatusPaymentRequired || !strings.Contains(page, "Private repositories need a paid plan") || !strings.Contains(page, "Build #"+strconv.FormatInt(first.ID, 10)) {
		t.Fatalf("retry without a plan = %d", resp.StatusCode)
	}
	h.github.repos["alice-token"][10] = nil
	if got := h.send(t, path+"/retry", nil); got != http.StatusNotFound {
		t.Fatalf("retry without access = %d", got)
	}
}

// The kind of a ref decides about signing. A build again takes it from the earlier build, and no form can set it.
func TestBuildAgainKeepsWhatMaySign(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	ctx := context.Background()
	if got := h.send(t, "/builds/secrets", h.form(t, url.Values{"kind": {"env"}, "name": {"NSGO_X"}, "value": {"x"}})); got != http.StatusSeeOther {
		t.Fatalf("save secret = %d", got)
	}
	h.allowSigning(t, "main both", "v*")
	alice, err := h.store.UserByLogin(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	commit, moved := strings.Repeat("c", 40), strings.Repeat("d", 40)
	for _, tc := range []struct {
		ref, name, kind string
		signs           bool
	}{
		{"main", "main", store.RefBranch, true},
		{"v1.0", "v1.0", store.RefTag, true},
		{"refs/heads/both", "both", store.RefBranch, true},
		{"refs/tags/both", "both", store.RefTag, false},
		{"feature/x", "feature/x", store.RefBranch, false},
		{commit, commit, "", false},
	} {
		h.github.head = commit
		form := h.form(t, url.Values{"ref": {tc.ref}, "ref_kind": {store.RefBranch}, "RefKind": {store.RefBranch}})
		if got := h.send(t, "/builds", form); got != http.StatusSeeOther {
			t.Fatalf("%s = %d", tc.ref, got)
		}
		check := func(when, sha string) store.Build {
			t.Helper()
			build := h.latest(t)
			if build.Ref != tc.name || build.RefKind != tc.kind || build.CommitSHA != sha {
				t.Errorf("%s, %s: build = %+v", tc.ref, when, build)
			}
			if spec, _, err := h.app.buildSpec(ctx, build); err != nil || (len(spec.Secrets) == 1) != tc.signs || (len(spec.Notes) == 0) != tc.signs {
				t.Errorf("%s, %s: %d credentials, notes %q, %v", tc.ref, when, len(spec.Secrets), spec.Notes, err)
			}
			h.app.endBuild(ctx, build.ID, store.BuildFailed, "")
			return build
		}
		first := check("first", commit)
		h.github.head = moved
		path := "/builds/" + strconv.FormatInt(first.ID, 10)
		if got := h.send(t, path+"/retry", form); got != http.StatusSeeOther {
			t.Fatalf("%s again = %d", tc.ref, got)
		}
		if again := check("again", commit); again.ID == first.ID {
			t.Fatalf("%s: no new build", tc.ref)
		}
		// Without the same commit, the ref is looked up again as what it was.
		if _, err := h.app.retryBuild(ctx, alice, strconv.FormatInt(first.ID, 10), cloudapi.RetryBuild{}); err != nil {
			t.Fatalf("%s at its new commit: %v", tc.ref, err)
		}
		latest := moved
		if tc.kind == "" {
			latest = commit
		}
		check("at its new commit", latest)
	}
}

func TestAmbiguousRefKeepsTheForm(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	resp, page := h.postFormBody(t, "/builds", h.form(t, url.Values{"ref": {"both"}, "target": {"windows_x64"}, "app_dir": {"apps/notes"}}))
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("both = %d", resp.StatusCode)
	}
	for _, want := range []string{"Enter refs/heads/both or refs/tags/both.", `name="ref" value="both"`, `name="target" value="windows_x64" checked`, `name="app_dir" value="apps/notes"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page has no %s", want)
		}
	}
}

// A failed launch and a pause put builds back into the queue, or keep them there.
func TestBuildAgainInTheQueue(t *testing.T) {
	h := newBuildHarness(t, "", "starter")
	ctx := context.Background()
	h.machines.launchErr = errors.New("503 Service Unavailable")
	first := h.start(t)
	path := "/builds/" + strconv.FormatInt(first.ID, 10)
	if first.Status != store.BuildQueued {
		t.Fatalf("build after a failed launch = %+v", first)
	}
	if err := h.store.SetBuildPause(ctx, "Compute Engine is down.", h.clock); err != nil {
		t.Fatal(err)
	}
	refused := h.form(t, url.Values{"ref": {"missing"}})
	if resp, page := h.postFormBody(t, "/builds", refused); resp.StatusCode != http.StatusBadRequest || !strings.Contains(page, "Builds are paused") {
		t.Errorf("a refused form = %d, without the pause", resp.StatusCode)
	}
	listed := func(status string) []string {
		t.Helper()
		return slices.Concat(h.listed(t, "/builds?status="+status)...)
	}
	if got := listed("queued"); !slices.Equal(got, []string{strconv.FormatInt(first.ID, 10)}) {
		t.Errorf("queued = %v", got)
	}
	if got := listed("launching"); len(got) != 0 {
		t.Errorf("launching = %v", got)
	}
	if _, page := h.get(t, path); !strings.Contains(page, "Builds are paused") || strings.Contains(page, "Build again") || !strings.Contains(page, "Cancel build") {
		t.Error("the page of a queued build does not show the pause, or offers to build again")
	}
	h.app.endBuild(ctx, first.ID, store.BuildError, "The build machine did not start in several tries. This build was not charged.")
	if got := h.send(t, path+"/retry", nil); got != http.StatusSeeOther {
		t.Fatalf("retry = %d", got)
	}
	again := h.latest(t)
	if again.ID == first.ID || again.Status != store.BuildQueued || again.CommitSHA != first.CommitSHA || again.LaunchAttempts != 0 {
		t.Fatalf("again = %+v", again)
	}
	if got := listed("error"); !slices.Equal(got, []string{strconv.FormatInt(first.ID, 10)}) {
		t.Errorf("error = %v", got)
	}
}

func TestBuildPageDescribesTheResult(t *testing.T) {
	h := buildHarnessWith(t, "", "starter", func(b *config.Builds) { b.Site = "public" })
	h.app.now = func() time.Time { return h.clock }
	ctx := context.Background()
	build := h.start(t)
	path := "/builds/" + strconv.FormatInt(build.ID, 10)
	if _, page := h.get(t, path); !strings.Contains(page, `data-state="launching"`) || !strings.Contains(page, `id="build-state"><span class="st st-launching">`) {
		t.Fatal("the state cannot follow the log")
	}
	if _, err := h.store.ClaimBuild(ctx, hashToken(h.machines.last(t).LaunchToken), "session", h.clock); err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("9b1c04de", 8)
	artifact, err := h.store.ReserveBuildArtifact(ctx, store.BuildArtifact{BuildID: build.ID, Name: "notes.deb", Size: 18_734_112, SHA256: digest, StorageKey: "k", ExpiresAt: h.clock}, store.ArtifactLimits{Bytes: 1 << 30, Files: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.CommitBuildArtifact(ctx, artifact.ID, h.clock.AddDate(0, 0, 30)); err != nil {
		t.Fatal(err)
	}
	h.clock = h.clock.Add(2*time.Minute + 5*time.Second)
	h.app.endBuild(ctx, build.ID, store.BuildFailed, "nsgo build failed: exit status 1")
	_, page := h.get(t, path)
	for _, want := range []string{"2m 05s", "10 Dec 2026, 12:00 UTC", "18.7 MB", ">" + digest + "<", `href="/docs/builds#when-a-build-fails"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page has no %s", want)
		}
	}
	if _, page := h.get(t, "/builds"); !strings.Contains(page, "2m 05s") {
		t.Error("the list has no duration")
	}
	if _, page := h.get(t, "/docs/builds"); !strings.Contains(page, `id="when-a-build-fails"`) {
		t.Error("the link leads to no heading")
	}
}

func TestSizeText(t *testing.T) {
	for size, want := range map[int64]string{0: "0 bytes", 999: "999 bytes", 1000: "1.0 kB", 999_949: "999.9 kB", 999_950: "1.0 MB", 18_734_112: "18.7 MB", 2_500_000_000: "2.5 GB"} {
		if got := sizeText(size); got != want {
			t.Errorf("%d = %q, want %q", size, got, want)
		}
	}
}
