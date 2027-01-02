package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/cryptotest"
	"testing/synctest"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/secretbox"
	"github.com/nsgo-dev/nsgo-labic/internal/signing"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// TestCapturePages writes every page that a person can open to the directory in LABIC_PAGES_DIR, to look at them without a server: the customer's pages under their own names, and those of a server that runs jobs with the prefix "operator-". It checks only that the pages answer, so it keeps working while the templates change. The clock of a synctest bubble and a fixed random source make two runs write the same bytes.
func TestCapturePages(t *testing.T) {
	dir := os.Getenv("LABIC_PAGES_DIR")
	if dir == "" {
		t.Skip("LABIC_PAGES_DIR is not set")
	}
	if !filepath.IsAbs(dir) {
		t.Fatal("LABIC_PAGES_DIR must be an absolute path, because tests run in the directory of the package")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, capture := range map[string]func(*testing.T, string){"customer": captureCustomer, "operator": captureOperator, "preview": capturePreview} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cryptotest.SetGlobalRandom(t, 1)
				capture(t, dir)
			})
		})
	}
}

// The seeded accounts start here and the pages are read at captureNow.
var (
	captureStart = time.Date(2026, 11, 3, 8, 12, 0, 0, time.UTC)
	captureNow   = time.Date(2026, 12, 17, 10, 24, 0, 0, time.UTC)
)

const captureBase = "https://cloud.nsgo.dev"

// capturer is a browser of one person and the server behind it.
type capturer struct {
	*harness
	t      *testing.T
	dir    string
	prefix string
	macs   store.BuildHost
}

// captureLanguage is the language of the browser. LABIC_PAGES_LANG sets it, such as to ja.
var captureLanguage = os.Getenv("LABIC_PAGES_LANG")

type handlerTransport struct{ handler http.Handler }

func (h handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body == nil {
		r.Body = http.NoBody
	}
	r.RequestURI, r.RemoteAddr = r.URL.RequestURI(), "203.0.113.7:52000"
	r.Header.Set("Accept-Language", captureLanguage)
	w := httptest.NewRecorder()
	h.handler.ServeHTTP(w, r)
	return w.Result(), nil
}

// orderedStore lists repositories and installations in the order of Postgres. The store in memory has none.
type orderedStore struct{ store.Store }

func (s orderedStore) RepositoriesByUser(ctx context.Context, userID int64) ([]store.Repository, error) {
	repos, err := s.Store.RepositoriesByUser(ctx, userID)
	slices.SortFunc(repos, func(a, b store.Repository) int { return strings.Compare(a.FullName, b.FullName) })
	return repos, err
}

func (s orderedStore) InstallationsByUser(ctx context.Context, userID int64) ([]store.Installation, error) {
	installations, err := s.Store.InstallationsByUser(ctx, userID)
	slices.SortFunc(installations, func(a, b store.Installation) int { return int(a.ID - b.ID) })
	return installations, err
}

func newCapturer(t *testing.T, dir, prefix string, edit func(*config.Config)) *capturer {
	t.Helper()
	time.Sleep(time.Until(captureStart))
	h := newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
		cfg.Edition, cfg.Brand, cfg.BaseURL, cfg.SessionTTL = config.Official, "NSGo Cloud", captureBase, 365*24*time.Hour
		cfg.SignupAllowlist = map[string]bool{"maren-h": true, "noor-k": true, "devon-r": true}
		cfg.Support = config.Support{Email: "support@example.com", TermsURL: captureBase + "/legal/terms", PrivacyURL: captureBase + "/legal/privacy"}
		cfg.Builds = config.Builds{
			Enabled: true, ArtifactDir: t.TempDir(), MaxRunners: 10, RunnerURL: captureBase, Site: config.SitePublic, Apple: config.AppleOn, CommitStatus: true,
			StripeKey: "rk_live_x", StripeLive: true, StripePrices: map[string]string{"starter": "price_starter", "team": "price_team", "credits": "price_credits"},
		}
		edit(cfg)
		gh.head = "9f41c7e2b8d05a6613ce7f20ab94d1e85c3370fa"
	})
	// The listener would keep the clock of the bubble from advancing, so requests go straight to the handler.
	h.server.Close()
	h.server.URL, h.client.Transport = captureBase, handlerTransport{h.app.Handler()}
	box, err := secretbox.New([]byte(strings.Repeat("s", 32)))
	if err != nil {
		t.Fatal(err)
	}
	h.app.UseBuilds(&fakeLauncher{}, secretbox.NewVault(box, nil))
	h.app.UseMail(&fakeMailer{})
	h.app.store = orderedStore{h.app.store}
	h.app.background = func(work func()) { work() }
	h.app.apiReadLimiter, h.app.formLimiter, h.app.signInLimiter = newRateLimiter(1<<20, 1<<20, 16384), newRateLimiter(1<<20, 1<<20, 16384), newRateLimiter(1<<20, 1<<20, 16384)
	c := &capturer{harness: h, t: t, dir: dir, prefix: prefix}
	c.macs, err = h.store.CreateBuildHost(t.Context(), store.BuildHost{Name: "mac-pool-1", OS: store.OSMacOS}, hashToken("mac-pool-1"), time.Now())
	c.ok(err)
	return c
}

func (c *capturer) ok(err error) {
	c.t.Helper()
	if err != nil {
		c.t.Fatal(err)
	}
}

// until moves the clock.
func (c *capturer) until(at time.Time) {
	c.t.Helper()
	if at.Before(time.Now()) {
		c.t.Fatalf("the seed goes back from %s to %s", time.Now(), at)
	}
	time.Sleep(time.Until(at))
}

// write stores a page that has to answer with the status.
func (c *capturer) write(name string, status int, resp *http.Response, body string) {
	c.t.Helper()
	if resp.StatusCode != status || len(strings.TrimSpace(body)) == 0 {
		c.t.Errorf("%s answers %d (%s) with %d bytes, want %d", name, resp.StatusCode, resp.Header.Get("Location"), len(body), status)
		return
	}
	c.ok(os.WriteFile(filepath.Join(c.dir, c.prefix+name+".html"), []byte(body), 0o644))
}

func (c *capturer) page(name, path string) {
	c.t.Helper()
	resp, body := c.get(c.t, path)
	if resp.StatusCode == http.StatusFound && strings.HasPrefix(resp.Header.Get("Location"), "/"+strings.ToLower(captureLanguage)+path) {
		resp, body = c.get(c.t, resp.Header.Get("Location"))
	}
	c.write(name, http.StatusOK, resp, body)
}

func (c *capturer) post(path string, form url.Values) (*http.Response, string) {
	c.t.Helper()
	if form == nil {
		form = url.Values{}
	}
	if c.cookie(c.t, csrfCookie) == "" { // Any page with a form sets it, and it lasts a week.
		c.get(c.t, "/workspace")
	}
	form.Set("csrf", c.cookie(c.t, csrfCookie))
	return c.postFormBody(c.t, path, form)
}

// user adds a person to GitHub with their installations and repositories.
func (c *capturer) user(id int64, login, name string, installs map[string][]githubclient.Repo) {
	token := login + "-token"
	c.github.codes[login+"-code"] = token
	c.github.users[token] = githubclient.User{ID: id, Login: login, Name: name, CreatedAt: time.Date(2019, 4, 2, 0, 0, 0, 0, time.UTC)}
	c.github.repos[token] = map[int64][]githubclient.Repo{}
	accounts := []string{}
	for account := range installs {
		accounts = append(accounts, account)
	}
	slices.Sort(accounts)
	for i, account := range accounts {
		installation := id*10 + int64(i)
		c.github.insts[token] = append(c.github.insts[token], githubclient.Installation{ID: installation, AccountLogin: account})
		c.github.repos[token][installation] = installs[account]
	}
}

// signIn returns another browser on the same server, after the person signed in and connected their repositories.
func (c *capturer) signIn(login string) (*capturer, store.User) {
	c.t.Helper()
	h := *c.harness
	jar, err := cookiejar.New(nil)
	c.ok(err)
	h.client = &http.Client{Jar: jar, Transport: c.client.Transport, CheckRedirect: c.client.CheckRedirect}
	other := *c
	other.harness = &h
	resp, _ := other.get(c.t, "/auth/start")
	resp, body := other.get(c.t, "/auth/callback?code="+login+"-code&state="+url.QueryEscape(stateFromLocation(c.t, resp)))
	if resp.StatusCode != http.StatusFound {
		c.t.Fatalf("sign-in of %s = %d: %s", login, resp.StatusCode, body)
	}
	for _, installation := range c.github.insts[login+"-token"] {
		resp, _ = other.get(c.t, "/install")
		resp, _ = other.get(c.t, fmt.Sprintf("/setup?installation_id=%d&state=%s", installation.ID, url.QueryEscape(stateFromLocation(c.t, resp))))
		if resp.StatusCode >= http.StatusBadRequest {
			c.t.Fatalf("connect installation %d = %d", installation.ID, resp.StatusCode)
		}
	}
	user, err := c.store.UserByLogin(c.t.Context(), login)
	c.ok(err)
	return &other, user
}

func (c *capturer) personal(user store.User) int64 {
	c.t.Helper()
	workspace, err := c.store.PersonalWorkspace(c.t.Context(), user.ID)
	c.ok(err)
	return workspace.ID
}

func (c *capturer) open(workspace int64) {
	c.t.Helper()
	if resp, _ := c.post("/workspace/switch", url.Values{"workspace": {apiID(workspace)}}); resp.StatusCode != http.StatusSeeOther {
		c.t.Fatalf("switch to workspace %d = %d", workspace, resp.StatusCode)
	}
}

// captureApp is a repository with an app.
type captureApp struct {
	id           int64
	name         string
	installation int64
	private      bool
}

// captureBuild is one build of the seed. A build without a status stays as it is.
type captureBuild struct {
	app                 captureApp
	ref, target, by     string
	channel             string
	push                bool
	took                time.Duration
	status              store.BuildStatus
	reason, stop        string
	version, signer     string
	set                 string // Builds with the same one are of the same commit.
	size                int64
	launched, unclaimed bool
	waits               bool // for an approval
}

func (b captureBuild) kind() string {
	if strings.HasPrefix(b.ref, "v") {
		return store.RefTag
	}
	return store.RefBranch
}

// commit is a made-up commit id that depends only on the build.
func (b captureBuild) commit(n int) string {
	if b.set != "" {
		return hashToken(fmt.Sprint(b.app.name, b.ref, b.set))[:40]
	}
	return hashToken(fmt.Sprint(b.app.name, b.ref, n))[:40]
}

func (b captureBuild) signing() cloudapi.SigningState {
	switch {
	case b.signer != "":
		return cloudapi.SigningSigned
	case captureSigners[b.target] != "":
		return cloudapi.SigningMissing
	}
	return cloudapi.SigningNotNeeded
}

func (b captureBuild) packageName() string {
	name := b.app.name[strings.Index(b.app.name, "/")+1:]
	extension := map[string]string{"ios": ".ipa", "tvos": ".ipa", "macos_universal": ".dmg", "android_arm64": ".apk", "windows_x64": ".msi", "windows_arm64": ".msi", "linux_x64": ".AppImage", "linux_arm64": ".AppImage", "web": ".zip"}[b.target]
	if b.channel != "" && b.target == "android_arm64" {
		extension = ".aab"
	}
	return name + "-" + b.version + "-" + strings.ReplaceAll(b.target, "_", "-") + extension
}

// log returns the lines that the build machine sends, up to the point that the build reached.
func (b captureBuild) log(commit string) []string {
	run := "Running nsgo build -target " + b.target
	if b.channel != "" {
		run += " -channel " + b.channel
	}
	disk, end := "Build machine: 36.8 of 49.1 GiB disk free, 14.9 of 15.6 GiB memory free", "Build machine at the end: 33.2 of 49.1 GiB disk free, 14.1 of 15.6 GiB memory free"
	if targetOS(b.target) == store.OSMacOS {
		disk, end = "Build machine: 118.4 of 228.3 GiB disk free", "Build machine at the end: 114.7 of 228.3 GiB disk free"
	}
	lines := []string{disk, "Build machine image: 0.8.1", "Fetching " + b.app.name + " at " + commit, "Fetched the source in 1.8 s", "Downloaded the Go modules in 6.4 s"}
	if b.signer != "" {
		lines = append(lines, "Using signing credential: "+captureCredential(b.target))
	}
	lines = append(lines, run)
	module := b.app.name[strings.Index(b.app.name, "/")+1:]
	for _, name := range []string{"internal/model", "internal/store", "internal/sync", "internal/geo", "assets", "locales", "views/theme", "views/map", "views/library", "views/detail", "views/settings", "views/onboarding"} {
		if b.stop != "" && name == "internal/sync" {
			continue
		}
		lines = append(lines, "github.com/fernwick/"+module+"/"+name)
	}
	switch {
	case b.stop != "":
		lines = append(lines, strings.Split(b.stop, "\n")...)
		return append(lines, end, "error: "+b.reason)
	case b.status == store.BuildCancelled:
		return lines[:len(lines)-5]
	case b.status == "":
		return lines
	}
	lines = append(lines, "github.com/fernwick/"+module, fmt.Sprintf("Packages ready: nsgo took %.1f s, %.1f s after the machine started", b.took.Seconds()*0.7, b.took.Seconds()*0.9))
	upload := "Uploaded " + b.packageName()
	if b.signer != "" {
		upload += ", signed by " + b.signer
	}
	return append(lines, upload, end)
}

func targetOS(id string) string {
	target, _ := lookupTarget(id)
	return target.OS
}

func captureCredential(target string) string {
	switch {
	case target == "macos_universal":
		return signing.AppleCertificate + " " + signing.DeveloperID
	case targetOS(target) == store.OSMacOS:
		return signing.AppleCertificate + " " + signing.Distribution
	case strings.HasPrefix(target, "windows"):
		return signing.WindowsCertificate + " " + signing.OnlyName
	}
	return signing.AndroidKeystore + " " + signing.OnlyName
}

// build takes a build through its states, and the clock with it.
func (c *capturer) build(workspace int64, plan plans.Plan, user store.User, n int, b captureBuild) int64 {
	c.t.Helper()
	ctx, commit, actor := c.t.Context(), b.commit(n), b.by
	if b.push {
		actor = githubActor
	}
	system, waiting := targetOS(b.target), store.BuildStatus("")
	if b.waits {
		waiting = store.BuildAwaitingApproval
	}
	rate, _ := c.cfg.RateForOS(system)
	var publication, review string
	if b.set == "release" && b.channel == signing.ChannelStore {
		publication = "submitted"
		review = map[string]string{"ios": "waiting_for_review", "android_arm64": "in_review"}[b.target]
	}
	build, err := c.store.CreateBuild(ctx, store.Build{Publication: publication, Review: review,
		WorkspaceID: workspace, UserID: user.ID, CreatedBy: b.by, RepositoryGitHubID: b.app.id, Repository: b.app.name, InstallationGitHubID: b.app.installation, Private: b.app.private,
		Ref: b.ref, RefKind: b.kind(), CommitSHA: commit, NSGoVersion: "v0.8.0", AppDir: ".", Target: b.target, Channel: b.channel, HostOS: system, Pool: store.PoolPlatform,
		CreditsPerMinute: rate, RetentionDays: plan.RetentionDays, OnPush: b.push, Status: waiting,
	}, store.BuildLimits{Credits: plan.Credits, Builds: plan.Builds, MaxMinutes: plan.MaxMinutes}, buildPeriodStart(time.Now()), time.Now())
	c.ok(err)
	c.app.auditWorkspace(ctx, workspace, actor, "build_created", buildSubject(build.ID))
	if b.status == "" && !b.launched && !b.unclaimed {
		return build.ID
	}
	time.Sleep(2 * time.Second)
	launch := store.Launch{WorkspaceMax: plan.Concurrency, PlatformMax: c.cfg.Builds.MaxRunners, TokenHash: hashToken(fmt.Sprint("launch", build.ID)), RunnerSuffix: hashToken(fmt.Sprint(build.ID))[:8]}
	if system == store.OSMacOS {
		c.macs, err = c.store.TouchBuildHost(ctx, hashToken(c.macs.Name), 2, "0.8.1", time.Now())
		c.ok(err)
		build, err = c.store.LaunchHostBuild(ctx, workspace, c.macs, launch, time.Now())
	} else {
		build, err = c.store.LaunchNextBuild(ctx, workspace, launch, time.Now())
	}
	c.ok(err)
	if b.unclaimed {
		return build.ID
	}
	time.Sleep(19 * time.Second)
	_, err = c.store.ClaimBuild(ctx, launch.TokenHash, hashToken(fmt.Sprint("session", build.ID)), time.Now())
	c.ok(err)
	c.app.auditWorkspace(ctx, workspace, platformActor, "build_claimed", buildSubject(build.ID))
	c.ok(c.store.SetBuildSigning(ctx, build.ID, b.signing(), slices.DeleteFunc([]string{b.signer}, func(signer string) bool { return signer == "" })))
	if b.signer != "" {
		c.app.auditWorkspace(ctx, workspace, platformActor, "build_secret_used", buildSubject(build.ID)+" "+captureCredential(b.target))
	}
	time.Sleep(b.took)
	c.ok(c.store.AppendBuildLogs(ctx, build.ID, b.log(commit), maxBuildLogLines))
	if b.status == "" {
		return build.ID
	}
	if b.status == store.BuildSucceeded {
		artifact := store.BuildArtifact{BuildID: build.ID, Name: b.packageName(), Size: b.size, SHA256: hashToken(b.packageName() + commit), StorageKey: fmt.Sprint("builds/", build.ID, "/", b.packageName()), ExpiresAt: time.Now().Add(time.Hour)}
		if b.signer != "" {
			artifact.SignerName, artifact.SignerSHA256 = b.signer, strings.ToUpper(hashToken(b.signer))
		}
		artifact, err = c.store.ReserveBuildArtifact(ctx, artifact, store.ArtifactLimits{Bytes: plan.PackageBytes, Files: 20, Packages: plan.Packages(), PeriodStart: buildPeriodStart(time.Now())})
		c.ok(err)
		c.ok(c.store.CommitBuildArtifact(ctx, artifact.ID, time.Now().AddDate(0, 0, plan.RetentionDays)))
	}
	if !c.app.endBuild(ctx, build.ID, b.status, b.reason) {
		c.t.Fatalf("build %d of %s did not end", build.ID, b.target)
	}
	if build.HostID == 0 {
		c.ok(c.store.BuildMachineDeleted(ctx, build.RunnerID, time.Now()))
	} else {
		c.ok(c.store.MarkBuildReleased(ctx, build.ID))
	}
	return build.ID
}

const (
	appleSigner     = "Apple Distribution: Fernwick GmbH (7Q4XK2M9TD)"
	developerSigner = "Developer ID Application: Fernwick GmbH (7Q4XK2M9TD)"
	windowsSigner   = "Fernwick GmbH"
	androidSigner   = "CN=Fernwick, O=Fernwick GmbH, C=DE"
)

var captureSigners = map[string]string{"ios": appleSigner, "macos_universal": developerSigner, "windows_x64": windowsSigner, "android_arm64": androidSigner}

const captureFailure = `# github.com/fernwick/journal/internal/sync
internal/sync/merge.go:84:17: undefined: conflictOf
internal/sync/merge.go:91:9: too many return values
	have (Entry, error)
	want (Entry)
internal/sync/queue.go:142:23: cannot use since (variable of type time.Duration) as time.Time value in argument to q.after
nsgo build: go build failed: exit status 1`

func captureCustomer(t *testing.T, dir string) {
	ctx := t.Context()
	c := newCapturer(t, dir, "", func(cfg *config.Config) {
		cfg.Builds.Publishing = true
		cfg.JobsEnabled, cfg.CloudEnabled, cfg.Builds.TermsVersion = false, false, "2026-11-01"
	})
	trails := captureApp{4101, "fernwick/trails", 7000, true}
	journal := captureApp{4102, "fernwick/journal", 7000, true}
	atlas := captureApp{4103, "fernwick/atlas", 7000, false}
	pocket := captureApp{4201, "maren-h/pocket-timer", 7001, false}
	apps := []captureApp{trails, journal, atlas}
	repo := func(app captureApp) githubclient.Repo {
		return githubclient.Repo{ID: app.id, FullName: app.name, Private: app.private, DefaultBranch: "main"}
	}
	// The id of an installation is ten times that of the user, plus its place.
	c.user(700, "maren-h", "Maren Hollis", map[string][]githubclient.Repo{"fernwick": {repo(trails), repo(journal), repo(atlas)}, "maren-h": {repo(pocket)}})
	c.user(701, "noor-k", "Noor Karim", nil)
	c.user(702, "devon-r", "Devon Reyes", nil)

	// Pages for people who have not signed in.
	c.page("home", "/")
	c.page("pricing", "/pricing")
	c.page("docs", "/docs")
	for _, name := range []string{"getting-started", "builds", "signing", "workspaces", "billing", "security"} {
		c.page("docs-"+name, "/docs/"+name)
	}
	c.page("login", "/login")
	c.page("pair", cloudapi.PairPath)

	maren, user := c.signIn("maren-h")
	maren.page("terms", "/terms")
	c.ok(c.store.AcceptTerms(ctx, store.TermsAcceptance{UserID: user.ID, Version: "2026-11-01", Place: store.TermsAtSignIn, AcceptedAt: time.Now()}))
	personal := c.personal(user)

	// The person's own workspace, on the free plan.
	free, _ := plans.Lookup("free")
	c.ok(c.store.SaveWorkspaceRepository(ctx, store.WorkspaceRepository{WorkspaceID: personal, GitHubID: pocket.id, InstallationGitHubID: pocket.installation, FullName: pocket.name, DefaultBranch: "main"}))

	maren.open(personal)
	maren.page("builds-first", "/builds")

	// The team.
	c.until(captureStart.Add(26 * time.Hour))
	workspace, err := c.store.CreateWorkspace(ctx, user.ID, "Fernwick", time.Now())
	c.ok(err)
	team := workspace.ID
	c.app.auditWorkspace(ctx, team, user.Login, "workspace_created", "Fernwick")
	time.Sleep(6 * time.Minute)
	c.app.auditWorkspace(ctx, team, user.Login, "checkout_opened", "team")
	time.Sleep(3 * time.Minute)
	plan, _ := plans.Lookup("team")
	c.ok(c.store.SetStripeCustomer(ctx, team, "cus_capture", true))
	c.ok(c.store.SetSubscriptionPlan(ctx, team, plan.ID, false, nil))
	c.app.auditWorkspace(ctx, team, "stripe", "plan_changed", plan.ID)
	c.ok(c.store.AcceptTerms(ctx, store.TermsAcceptance{UserID: user.ID, Version: "2026-11-01", Place: store.TermsAtCheckout, WorkspaceID: team, AcceptedAt: time.Now()}))
	for _, app := range apps {
		c.ok(c.store.SaveWorkspaceRepository(ctx, store.WorkspaceRepository{WorkspaceID: team, GitHubID: app.id, InstallationGitHubID: app.installation, FullName: app.name, Private: app.private, DefaultBranch: "main"}))
	}
	c.ok(c.store.SetCommitStatuses(ctx, team, trails.id, true))
	members := map[string]store.User{user.Login: user}
	invite := func(id int64, login, name string, role store.Role, joins bool) {
		time.Sleep(4 * time.Minute)
		invitation, err := c.store.Invite(ctx, store.Invitation{WorkspaceID: team, Workspace: "Fernwick", GitHubID: id, Login: login, Role: role, InvitedBy: user.Login, ExpiresAt: time.Now().AddDate(0, 0, 7)})
		c.ok(err)
		c.app.auditWorkspace(ctx, team, user.Login, "member_invited", login+" "+string(role))
		if !joins {
			return
		}
		time.Sleep(25 * time.Minute)
		member, err := c.store.UpsertUser(ctx, id, login, name, "")
		c.ok(err)
		_, err = c.store.AcceptInvitation(ctx, invitation.ID, member, plan.Members, time.Now())
		c.ok(err)
		c.app.auditWorkspace(ctx, team, login, "member_joined", string(role))
		members[login] = member
	}
	invite(711, "jonas-weir", "Jonas Weir", store.RoleAdmin, true)
	invite(712, "priya-nand", "Priya Nand", store.RoleDeveloper, true)
	invite(713, "tomek-lis", "Tomek Lis", store.RoleDeveloper, true)
	invite(714, "ada-brandt", "Ada Brandt", store.RoleViewer, true)
	c.seedSigning(team, members["jonas-weir"], apps)
	for _, trigger := range []store.BuildTrigger{
		{RepositoryGitHubID: trails.id, RefKind: store.RefTag, Pattern: "v*", Target: "ios", Channel: signing.ChannelStore},
		{RepositoryGitHubID: trails.id, RefKind: store.RefTag, Pattern: "v*", Target: "android_arm64", Channel: signing.ChannelStore},
		{RepositoryGitHubID: trails.id, RefKind: store.RefTag, Pattern: "v*", Target: "windows_x64"},
		{RepositoryGitHubID: trails.id, RefKind: store.RefTag, Pattern: "v*", Target: "linux_x64"},
		{RepositoryGitHubID: journal.id, RefKind: store.RefBranch, Pattern: "main", Target: "macos_universal"},
		{RepositoryGitHubID: journal.id, RefKind: store.RefBranch, Pattern: "main", Target: "windows_x64"},
		{RepositoryGitHubID: journal.id, RefKind: store.RefBranch, Pattern: "main", Target: "linux_x64"},
		{RepositoryGitHubID: journal.id, RefKind: store.RefBranch, Pattern: "release/*", Target: "windows_x64", SigningPolicy: cloudapi.SigningRequired},
		{RepositoryGitHubID: atlas.id, RefKind: store.RefBranch, Pattern: "main", Target: "web"},
	} {
		time.Sleep(time.Minute)
		trigger.WorkspaceID, trigger.UserID, trigger.CreatedBy, trigger.AppDir, trigger.Pool, trigger.CreatedAt = team, user.ID, user.Login, ".", store.PoolPlatform, time.Now()
		_, err := c.store.CreateBuildTrigger(ctx, trigger)
		c.ok(err)
		i := slices.IndexFunc(apps, func(app captureApp) bool { return app.id == trigger.RepositoryGitHubID })
		c.app.auditWorkspace(ctx, team, user.Login, "build_trigger_added", fmt.Sprintf("%s %s %s %s", apps[i].name, trigger.RefKind, trigger.Pattern, trigger.Target))
	}

	// Six weeks of builds.
	people := []string{"maren-h", "jonas-weir", "priya-nand", "tomek-lis"}
	targets := [][]string{{"ios", "android_arm64"}, {"macos_universal", "windows_x64", "linux_x64"}, {"web", "linux_x64", "windows_x64"}}
	n := 0
	for day := captureStart.AddDate(0, 0, 3).Truncate(24 * time.Hour); day.Before(captureNow.Truncate(24 * time.Hour)); day = day.AddDate(0, 0, 1) {
		if day.Weekday() == time.Saturday || day.Weekday() == time.Sunday {
			continue
		}
		for i := range 2 + day.Day()%3 {
			n++
			app := n % len(apps)
			b := captureBuild{
				app: apps[app], ref: []string{"main", "main", "feature/offline-maps", "fix/sync-queue"}[n%4], target: targets[app][n/len(apps)%len(targets[app])], by: people[n%len(people)], push: n%4 < 2,
				took: time.Duration(130+n*37%170) * time.Second, status: store.BuildSucceeded, version: fmt.Sprintf("2.%d.%d", 2+n/40, n%10), size: 18_200_000 + int64(n)*2_741_113%61_000_000,
			}
			if app != 2 { // Nobody stored credentials for the last one.
				b.signer = captureSigners[b.target]
			}
			switch n % 9 {
			case 4:
				b.status, b.reason, b.stop, b.took = store.BuildFailed, "nsgo build failed: exit status 1", captureFailure, 74*time.Second
			case 8:
				if n%2 == 0 {
					b.status, b.reason, b.took = store.BuildCancelled, "Cancelled by "+b.by+".", 48*time.Second
				}
			}
			c.until(day.Add(time.Duration(8*60+i*151+n%7*11) * time.Minute))
			b.set = fmt.Sprint(n)
			c.build(team, plan, members[b.by], n, b)
			if n%3 != 0 || b.status == store.BuildCancelled {
				continue
			}
			for _, target := range targets[app] { // The other targets of the same commit.
				if target == b.target || targetOS(target) == store.OSMacOS && day.Day() < 20 {
					continue
				}
				other := b
				other.target, other.status, other.reason, other.stop, other.signer, other.took = target, store.BuildSucceeded, "", "", "", b.took*3/4+time.Minute
				if app != 2 {
					other.signer = captureSigners[target]
				}
				c.build(team, plan, members[b.by], n, other)
			}
		}
		if day.Day() == 2 {
			c.app.auditWorkspace(ctx, team, user.Login, "checkout_opened", "1000 credits")
			for i, entry := range []store.CreditEntry{{Credits: 1000, Description: "Purchase"}, {Credits: 250, Description: "Credits from support"}} {
				entry.WorkspaceID, entry.Key, entry.PaymentIntent, entry.CreatedAt = team, fmt.Sprint(day.Month(), i), fmt.Sprint("pi_", i), time.Now()
				_, err := c.store.SetBuildCredits(ctx, entry)
				c.ok(err)
			}
			c.app.auditWorkspace(ctx, team, "stripe", "credits_purchased", "1000")
		}
	}
	c.until(captureNow.Add(-16 * time.Hour))
	for i, target := range []string{"web", "linux_x64", "android_arm64"} {
		c.build(personal, free, user, i, captureBuild{app: pocket, ref: "main", target: target, by: user.Login, took: time.Duration(95+i*40) * time.Second, status: store.BuildSucceeded, version: "0.3.0", size: 11_400_000 + int64(i)*5_300_000})
	}
	c.ok(c.store.AddPackageDownload(ctx, team, buildPeriodStart(time.Now()), 6_870_000_000, 1_240_000_000))

	// The phone and the command line, and the address for mail.
	for i, token := range []store.APIToken{
		{Name: "Maren's iPhone", Client: cloudapi.ClientApp, Scopes: texts(cloudapi.AppScopes)},
		{Name: "studio.local", Client: cloudapi.ClientCLI, Scopes: texts(cloudapi.CLIScopes)},
	} {
		token.UserID, token.CreatedAt, token.LastUsedAt, token.ExpiresAt = user.ID, captureNow.AddDate(0, 0, -20-i*9), captureNow.Add(-time.Duration(i*31+1)*time.Hour), captureNow.AddDate(0, 0, 70-i*9)
		_, err := c.store.CreateAPIToken(ctx, hashToken(token.Name), token)
		c.ok(err)
	}
	c.ok(c.store.SetPendingEmail(ctx, user.ID, "maren@example.com", "code", time.Now().Add(time.Hour)))
	if confirmed, err := c.store.ConfirmEmail(ctx, user.ID, "code", 1, time.Now()); err != nil || !confirmed {
		t.Fatalf("confirm the address = %v %v", confirmed, err)
	}

	// The last day has a build in every state.
	today := func(before time.Duration, b captureBuild) int64 {
		n++
		if b.app != atlas {
			b.signer = captureSigners[b.target]
		}
		c.until(captureNow.Add(-before))
		return c.build(team, plan, members[b.by], n, b)
	}
	today(125*time.Minute, captureBuild{app: trails, ref: "v2.5.0", set: "release", target: "android_arm64", channel: signing.ChannelStore, by: "maren-h", push: true, took: 176 * time.Second, status: store.BuildSucceeded, version: "2.5.0", size: 38_214_656})
	succeeded := today(118*time.Minute, captureBuild{app: trails, ref: "v2.5.0", set: "release", target: "ios", channel: signing.ChannelStore, by: "maren-h", push: true, took: 392 * time.Second, status: store.BuildSucceeded, version: "2.5.0", size: 41_906_176})
	today(109*time.Minute, captureBuild{app: trails, ref: "v2.5.0", set: "release", target: "windows_x64", by: "maren-h", push: true, took: 141 * time.Second, status: store.BuildSucceeded, version: "2.5.0", size: 27_410_432})
	today(105*time.Minute, captureBuild{app: trails, ref: "v2.5.0", set: "release", target: "linux_x64", by: "maren-h", push: true, took: 124 * time.Second, status: store.BuildSucceeded, version: "2.5.0", size: 31_502_336})
	invite(715, "lena-ostrow", "", store.RoleDeveloper, false)
	cancelled := today(82*time.Minute, captureBuild{app: atlas, ref: "feature/offline-maps", set: "tiles", target: "windows_x64", by: "tomek-lis", took: 44 * time.Second, status: store.BuildCancelled, reason: "Cancelled by tomek-lis."})
	failed := today(47*time.Minute, captureBuild{app: journal, ref: "fix/sync-queue", set: "sync", target: "macos_universal", by: "priya-nand", took: 97 * time.Second, status: store.BuildFailed, reason: "nsgo build failed: exit status 1", stop: captureFailure})
	today(44*time.Minute, captureBuild{app: journal, ref: "fix/sync-queue", set: "sync", target: "windows_x64", by: "priya-nand", took: 128 * time.Second, status: store.BuildSucceeded, version: "1.9.0", size: 24_117_248})
	today(41*time.Minute, captureBuild{app: journal, ref: "fix/sync-queue", set: "sync", target: "linux_x64", by: "priya-nand", took: 111 * time.Second, status: store.BuildSucceeded, version: "1.9.0", size: 28_835_840})
	c.until(captureNow.Add(-31 * time.Minute))
	push := store.PushEvent{DeliveryID: "capture", RepositoryGitHubID: journal.id, InstallationGitHubID: journal.installation, Repository: journal.name, Private: true, DefaultBranch: "main", RefKind: store.RefBranch, Ref: "release/1.9", CommitSHA: captureBuild{app: journal}.commit(0), ReceivedAt: time.Now()}
	refusal := store.Refusal{Code: cloudapi.CodeNSGoOutdated, Reason: "The app requires NSGo v0.5.2, and NSGo Cloud builds with v0.6.0 or later. Run \"go get github.com/nsgo-dev/nsgo@latest\" and commit go.mod and go.sum."}
	_, err = c.store.RefusePush(ctx, push, store.BuildTrigger{ID: 1, WorkspaceID: team, Target: "windows_x64", AppDir: "."}, refusal, time.Now())
	c.ok(err)
	c.app.auditWorkspace(ctx, team, githubActor, "build_refused", journal.name+" windows_x64: "+refusal.Reason)
	push.DeliveryID, push.RepositoryGitHubID, push.Repository, push.RefKind, push.Ref = "capture-tag", trails.id, trails.name, store.RefTag, "v2.4.2"
	refusal = store.Refusal{Code: cloudapi.CodeSigningRequired, Reason: "The packages cannot be signed: the tag v2.4.2 may not sign. To build them without your signature, choose that signing is not required."}
	for i, target := range []string{"tvos", "watchos"} {
		_, err = c.store.RefusePush(ctx, push, store.BuildTrigger{ID: int64(2 + i), WorkspaceID: team, Target: target, AppDir: ".", Channel: signing.ChannelStore}, refusal, time.Now())
		c.ok(err)
	}
	running := today(5*time.Minute, captureBuild{app: trails, ref: "main", set: "tiles", target: "android_arm64", by: "jonas-weir", push: true, took: 90 * time.Second, launched: true})
	today(3*time.Minute, captureBuild{app: trails, ref: "main", set: "tiles", target: "ios", by: "jonas-weir", push: true, took: 30 * time.Second, launched: true})
	today(2*time.Minute, captureBuild{app: journal, ref: "main", target: "macos_universal", by: "maren-h", push: true, took: 20 * time.Second, launched: true})
	starting := today(50*time.Second, captureBuild{app: atlas, ref: "main", target: "web", by: "tomek-lis", push: true, unclaimed: true})
	queued := today(35*time.Second, captureBuild{app: journal, ref: "feature/offline-maps", target: "macos_universal", by: "priya-nand"})
	c.until(captureNow)

	// The team's pages.
	maren.open(team)
	maren.page("builds", "/builds")
	maren.page("builds-filtered", "/builds?status=failed")
	maren.page("builds-none", "/builds?status=failed&target=web")
	maren.page("builds-new", "/builds/new")
	maren.page("builds-new-targets", "/builds/new?commit_of="+apiID(succeeded))
	refused := func(name, path string, form url.Values) {
		t.Helper()
		form.Set("workspace", apiID(team))
		resp, body := maren.post(path, form)
		maren.write(name, http.StatusBadRequest, resp, body)
	}
	refused("builds-refused", "/builds", url.Values{"form": {"composer"}, "repository": {apiID(trails.id)}, "ref": {"main"}, "target": {}})
	refused("builds-new-refused", "/builds", url.Values{"repository": {apiID(trails.id)}, "ref": {"main"}, "target": {"ios", "windows_x64"}, "app_dir": {"../app"}})
	maren.page("releases", "/releases")
	maren.page("triggers", "/triggers")
	refused("triggers-refused", "/builds/triggers", url.Values{"repository": {apiID(trails.id)}, "ref_kind": {"branch"}, "pattern": {"release/["}, "target": {"web"}, "app_dir": {"."}})
	maren.page("build-queued", "/builds/"+apiID(queued))
	maren.page("build-starting", "/builds/"+apiID(starting))
	maren.page("build-running", "/builds/"+apiID(running))
	maren.page("build-failed", "/builds/"+apiID(failed))
	maren.page("build-succeeded", "/builds/"+apiID(succeeded))
	maren.page("build-cancelled", "/builds/"+apiID(cancelled))
	maren.page("signing", "/signing?repository="+apiID(trails.id))
	maren.page("signing-partly", "/signing?repository="+apiID(journal.id))
	maren.page("signing-none", "/signing?repository="+apiID(atlas.id))
	c.ok(c.store.SetSigningPause(ctx, team, true, time.Now()))
	maren.page("signing-paused", "/signing?repository="+apiID(journal.id))
	c.ok(c.store.SetSigningPause(ctx, team, false, time.Now()))
	refused("signing-refused", "/builds/credentials", url.Values{"repository": {apiID(atlas.id)}, "kind": {signing.WindowsCertificate}})
	maren.page("billing-team", "/billing")
	maren.page("workspace", "/workspace")
	maren.page("workspace-delete", "/workspace/delete")
	maren.page("repositories", "/repositories")
	maren.page("account", "/account")
	maren.page("devices", "/devices")
	resp, body := maren.post("/devices/pair", nil)
	maren.write("devices-pairing", http.StatusOK, resp, body)
	maren.page("authorize", cloudapi.NewAuthorization(cloudapi.ClientApp, "Maren's iPad", cloudapi.AppScopes).URL("", cloudapi.AppRedirect))
	resp, body = maren.get(t, "/builds/999999")
	maren.write("error", http.StatusNotFound, resp, body)
	maren.open(personal)
	maren.page("builds-free", "/builds")
	maren.page("billing-free", "/billing")
	maren.page("workspace-personal", "/workspace")
	maren.page("triggers-first", "/triggers")
	maren.page("signing-free", "/signing")

	// Noor has just signed up, and Devon leaves.
	noor, user := c.signIn("noor-k")
	c.ok(c.store.AcceptTerms(ctx, store.TermsAcceptance{UserID: user.ID, Version: "2026-11-01", Place: store.TermsAtSignIn, AcceptedAt: time.Now()}))
	noor.page("builds-empty", "/builds")
	noor.page("repositories-empty", "/repositories")
	// Noor installs the App on all repositories, as GitHub suggests, and has yet to turn one on.
	c.github.insts["noor-k-token"] = []githubclient.Installation{{ID: 77, AccountLogin: "noor-k", All: true}}
	c.github.repos["noor-k-token"][77] = []githubclient.Repo{{ID: 7701, FullName: "noor-k/field-notes"}, {ID: 7702, FullName: "noor-k/ledger", Private: true}, {ID: 7703, FullName: "noor-k/tide-table"}}
	noor.post("/repositories/refresh", nil)
	noor.page("builds-waiting", "/builds")
	noor.page("repositories-waiting", "/repositories")
	devon, _ := c.signIn("devon-r")
	resp, body = devon.post("/account/delete", url.Values{"login": {"devon-r"}})
	devon.write("farewell", http.StatusOK, resp, body)

	// A build that the service could not carry out, at the top of the list.
	broken := today(0, captureBuild{app: atlas, ref: "main", target: "linux_x64", by: "maren-h", push: true, unclaimed: true})
	if !c.app.endBuild(ctx, broken, store.BuildError, "The build machine did not start in several tries. This build was not charged.") {
		t.Fatal("the build did not end")
	}
	maren.open(team)
	maren.page("builds-error", "/builds")
	maren.page("build-error", "/builds/"+apiID(broken))

	// A repository whose builds wait for an approval before they sign.
	c.ok(c.store.SetSigningApproval(ctx, team, trails.id, true))
	waiting := today(-time.Minute, captureBuild{app: trails, ref: "v2.5.1", target: "ios", channel: signing.ChannelStore, by: "priya-nand", waits: true})
	maren.page("builds-approval", "/builds")
	maren.page("build-approval", "/builds/"+apiID(waiting))
	maren.page("signing-approval", "/signing?repository="+apiID(trails.id))
	build, err := c.store.BuildByID(ctx, team, waiting)
	c.ok(err)
	c.ok(c.app.rejectBuild(ctx, members["jonas-weir"], build, "v2.5.1 still misses the release notes."))
	maren.page("build-rejected", "/builds/"+apiID(waiting))
	c.captureAccounts(maren, noor, team, personal, trails.id)
}

// seedSigning stores credentials of which only the descriptions are real.
func (c *capturer) seedSigning(workspace int64, user store.User, apps []captureApp) {
	c.t.Helper()
	ctx := c.t.Context()
	in := func(days int) *time.Time { return new(captureNow.AddDate(0, 0, days)) }
	for _, item := range []struct {
		app    int
		secret store.BuildSecret
	}{
		{0, store.BuildSecret{Kind: signing.AppleCertificate, Name: signing.Distribution, Detail: appleSigner, ExpiresAt: in(212)}},
		{0, store.BuildSecret{Kind: signing.AppleProfile, Name: "ios", Detail: "Trails App Store", ExpiresAt: in(212)}},
		{0, store.BuildSecret{Kind: signing.AppleAPIKey, Name: signing.OnlyName, Detail: "Key 8L2QF6WN4B"}},
		{0, store.BuildSecret{Kind: signing.AndroidKeystore, Name: signing.OnlyName, Detail: androidSigner, ExpiresAt: in(8904)}},
		{0, store.BuildSecret{Kind: signing.Variable, Name: "TRAILS_MAPS_KEY", Scope: signing.Scope{Systems: []string{"ios", "android"}}}},
		{1, store.BuildSecret{Kind: signing.AppleCertificate, Name: signing.DeveloperID, Detail: developerSigner, ExpiresAt: in(1406)}},
		{1, store.BuildSecret{Kind: signing.AppleCertificate, Name: signing.Distribution, Detail: appleSigner, ExpiresAt: in(-9)}},
		{1, store.BuildSecret{Kind: signing.WindowsCertificate, Name: signing.OnlyName, Detail: windowsSigner, ExpiresAt: in(16)}},
		{1, store.BuildSecret{Kind: signing.File, Name: "config/telemetry.yaml"}},
		{2, store.BuildSecret{Kind: signing.Variable, Name: "ATLAS_TILE_SERVER", Scope: signing.Scope{Systems: []string{"linux", "web"}}}},
	} {
		time.Sleep(3 * time.Minute)
		app, secret := apps[item.app], item.secret
		secret.WorkspaceID, secret.RepositoryGitHubID, secret.Ciphertext, secret.UpdatedAt = workspace, app.id, []byte("x"), time.Now()
		c.ok(c.store.SetBuildSecret(ctx, secret))
		c.app.auditWorkspace(ctx, workspace, user.Login, "build_secret_saved", app.name+" "+secretLabel(secret))
	}
	c.ok(c.store.SetSigningRules(ctx, workspace, apps[0].id, []store.SigningRule{{RefKind: store.RefBranch, Pattern: "main"}, {RefKind: store.RefTag, Pattern: "v*"}}))
	c.app.auditWorkspace(ctx, workspace, user.Login, "build_signing_refs_changed", apps[0].name+" branch main, tag v*")
	c.ok(c.store.AllowSourceRepository(ctx, store.SourceRepository{WorkspaceID: workspace, RepositoryGitHubID: apps[0].id, GitHubID: apps[2].id, FullName: apps[2].name, UserID: user.ID, CreatedAt: time.Now()}, 20))
	c.app.auditWorkspace(ctx, workspace, user.Login, "source_repository_allowed", apps[2].name+" for "+apps[0].name)
}

// captureOperator writes the pages of a server that also runs GitHub Actions jobs.
func captureOperator(t *testing.T, dir string) {
	ctx := t.Context()
	c := newCapturer(t, dir, "operator-", func(cfg *config.Config) {
		cfg.SignupAllowlist["ida-bell"] = true
		cfg.Runners = config.Runners{Accounts: []string{"fernwick"}, MaxMachines: 8, Classes: []config.RunnerClass{
			{Label: "nsgo-linux-x64", OS: "linux", Arch: "x64", Project: "fernwick-ci", Zones: []string{"europe-west4-a"}, MachineTypes: []string{"n2-standard-8"}, MaxMinutes: 60, MaxMachines: 6},
			{Label: "nsgo-windows-x64", OS: "windows", Arch: "x64", Project: "fernwick-ci", Zones: []string{"europe-west4-a"}, MachineTypes: []string{"n2-standard-8"}, MaxMinutes: 60, MaxMachines: 2},
		}}
	})
	c.user(700, "maren-h", "Maren Hollis", map[string][]githubclient.Repo{"fernwick": {
		{ID: 4101, FullName: "fernwick/trails", Private: true, DefaultBranch: "main"}, {ID: 4102, FullName: "fernwick/journal", Private: true, DefaultBranch: "main"},
		{ID: 4103, FullName: "fernwick/atlas", DefaultBranch: "main"}, {ID: 4104, FullName: "fernwick/infra", Private: true, DefaultBranch: "main"},
	}})
	c.page("login", "/login")
	c.until(captureNow.Add(-9 * 24 * time.Hour))
	maren, user := c.signIn("maren-h")

	// Machines of the operator, of the cloud account and on demand.
	group, err := c.store.CreateAgentGroup(ctx, user.ID, "Build room")
	c.ok(err)
	_, err = c.store.CreateAgentGroup(ctx, user.ID, "Release")
	c.ok(err)
	const gib = 1 << 30
	agents := []store.Agent{
		{Name: "studio-1", OS: "macos", Arch: "arm64", CPUModel: "Apple M2 Ultra", CPUCores: 24, MemoryTotalBytes: 64 * gib, MemoryType: "LPDDR5", DiskType: "nvme", DiskTotalBytes: 994 * gib, Labels: "macos-arm64,xcode-27", Tags: "studio", MaxJobs: 3, GroupID: &group.ID},
		{Name: "rack-04", OS: "linux", Arch: "amd64", CPUModel: "AMD Ryzen 9 7950X", CPUCores: 32, MemoryTotalBytes: 128 * gib, MemoryType: "DDR5", DiskType: "nvme", DiskTotalBytes: 1907 * gib, Labels: "linux-x64,docker", Tags: "rack,docker", MaxJobs: 6, GroupID: &group.ID},
		{Name: "rack-05", OS: "linux", Arch: "arm64", CPUModel: "Ampere Altra Q80-30", CPUCores: 80, MemoryTotalBytes: 256 * gib, MemoryType: "DDR4", DiskType: "nvme", DiskTotalBytes: 3815 * gib, Labels: "linux-arm64", Tags: "rack", MaxJobs: 8},
		{Name: "win-desk", OS: "windows", Arch: "amd64", CPUModel: "Intel Core i7-13700", CPUCores: 24, MemoryTotalBytes: 32 * gib, MemoryType: "DDR5", DiskType: "ssd", DiskTotalBytes: 931 * gib, Labels: "windows-x64", MaxJobs: 1},
	}
	for i, agent := range agents {
		time.Sleep(7 * time.Minute)
		agent.UserID, agent.Source = user.ID, "user"
		agents[i], err = c.store.CreateAgent(ctx, agent, hashToken(agent.Name))
		c.ok(err)
		c.ok(c.store.AddAudit(ctx, user.ID, "agent_enrolled", fmt.Sprintf("agent:%d", agents[i].ID)))
	}
	resp, body := maren.post("/cloud/gcp", url.Values{
		"name": {"europe-ci"}, "project": {"fernwick-ci"}, "zone": {"europe-west4-a"}, "machine_type": {"n2-standard-8"}, "image": {"projects/fernwick-ci/global/images/labic-runner"},
		"credentials": {`{"type":"service_account","client_email":"ci@fernwick-ci.iam.gserviceaccount.com","private_key":"-----BEGIN PRIVATE KEY-----\nMIIB\n-----END PRIVATE KEY-----\n"}`},
	})
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("connect the cloud account = %d: %s", resp.StatusCode, body)
	}
	accounts, err := c.store.CloudAccountsByUser(ctx, user.ID)
	c.ok(err)
	for i, problem := range []string{"", "Quota CPUS exceeded in region europe-west4."} {
		agent, err := c.store.CreateCloudAgentPlaceholder(ctx, user.ID, accounts[0].ID, fmt.Sprintf("labic-europe-ci-%d", i+1), "linux-x64", 4)
		c.ok(err)
		if problem != "" {
			c.ok(c.store.SetAgentProvisionError(ctx, agent.ID, problem))
		}
	}
	_, err = c.store.SetPoolGroup(ctx, user.ID, "fernwick/trails", "linux-x64", group.ID)
	c.ok(err)
	c.ok(c.store.AddCredits(ctx, user.ID, 5000, "linux", 0, 1, "purchase"))

	repos, err := c.store.RepositoriesByUser(ctx, user.ID)
	c.ok(err)
	slices.SortFunc(repos, func(a, b store.Repository) int { return int(a.GitHubID - b.GitHubID) })
	works := []struct {
		workflow, job, labels string
		agent                 int
	}{
		{"CI", "test (linux)", "linux-x64", 1}, {"CI", "test (macos)", "macos-arm64", 0}, {"CI", "lint", "linux-x64", 1}, {"Release", "package (android)", "linux-x64", 1},
		{"Release", "package (ios)", "macos-arm64,xcode-27", 0}, {"Nightly", "stress", "linux-arm64", 2}, {"CI", "test (windows)", "windows-x64", 3},
	}
	number := int64(38_214_770)
	// job takes a job of GitHub Actions through its states, up to the one given.
	job := func(repo store.Repository, work int, state store.JobState, conclusion string, took time.Duration) store.Job {
		number += 13
		w := works[work]
		runner, agent := fmt.Sprintf("labic-%s-%04d", strings.Split(w.labels, ",")[0], number%10_000), agents[w.agent]
		job, err := c.store.UpsertJob(ctx, store.Job{GitHubJobID: number, RunID: 9_120_000_000 + number/50, UserID: user.ID, RepositoryID: repo.ID, InstallationGitHubID: 7000, WorkflowName: w.workflow, JobName: w.job, Labels: w.labels}, time.Now())
		c.ok(err)
		if state == store.JobPending {
			return job
		}
		time.Sleep(4 * time.Second)
		_, _, err = c.store.AcceptJob(ctx, job.ID, agent.ID, time.Now())
		c.ok(err)
		c.ok(c.store.UpsertAgentRunner(ctx, agent.ID, runner, repo.FullName, w.labels, "started"))
		event := func(name, result string) {
			_, err := c.store.AddJobLedger(ctx, store.JobLedgerEntry{JobID: job.ID, AgentID: agent.ID, Event: name, RunnerName: runner, Result: result, EventKey: runner + name, OccurredAt: time.Now()})
			c.ok(err)
		}
		time.Sleep(11 * time.Second)
		_, err = c.store.StartJob(ctx, number, runner, time.Now())
		c.ok(err)
		event("started", "")
		lines := []string{"Current runner version: '2.331.0'", "Syncing repository: " + repo.FullName, "go: downloading github.com/nsgo-dev/nsgo v0.8.0", "ok  \t" + repo.FullName + "/internal/model\t0.412s", "ok  \t" + repo.FullName + "/internal/store\t1.936s"}
		if state == store.JobFailed {
			lines = append(lines, "--- FAIL: TestMergeKeepsNewerEntry (0.02s)", "    merge_test.go:58: got 3 entries, want 2", "FAIL\t"+repo.FullName+"/internal/sync\t3.207s", "Error: Process completed with exit code 1.")
		}
		_, err = c.store.AppendJobLogs(ctx, job.ID, agent.ID, runner, "Worker.log", 0, lines, time.Now())
		c.ok(err)
		time.Sleep(took)
		if state == store.JobRunning {
			return job
		}
		event("finished", conclusion)
		_, err = c.store.FinishJob(ctx, number, state, conclusion, time.Now())
		c.ok(err)
		c.ok(c.store.UpsertAgentRunner(ctx, agent.ID, runner, repo.FullName, w.labels, "stopped"))
		return job
	}
	for i := range 28 {
		c.until(captureNow.Add(-time.Duration(30-i) * 4 * time.Hour))
		state, conclusion := store.JobCompleted, "success"
		switch i % 8 {
		case 5:
			state, conclusion = store.JobFailed, "failure"
		case 7:
			state, conclusion = store.JobCancelled, "cancelled"
		}
		job(repos[i%len(repos)], i%len(works), state, conclusion, time.Duration(95+i*53%400)*time.Second)
	}
	c.ok(c.store.RecordAgentMetrics(ctx, agents[3].ID, store.AgentMetrics{CPUPercent: 17.5, Load1: 1.2, MemoryUsedBytes: 11 * gib, DiskUsedBytes: 402 * gib, SampledAt: time.Now()}, time.Now()))
	c.until(captureNow.Add(-40 * time.Minute))
	failed := job(repos[1], 0, store.JobFailed, "failure", 212*time.Second)
	c.ok(c.store.RecordIgnoredJob(ctx, store.IgnoredJob{GitHubJobID: 38_300_001, UserID: &user.ID, InstallationGitHubID: 7000, Repository: "fernwick/infra", JobName: "deploy", Labels: "ubuntu-latest", Reason: "installation is not connected"}, time.Now()))

	// An on-demand machine for a waiting job, and a runner that GitHub still lists.
	launched := time.Now()
	_, err = c.store.CreateMachine(ctx, store.Machine{Name: "nsgo-linux-x64-5b1f", Class: "nsgo-linux-x64", UserID: user.ID, RepositoryID: repos[2].ID, RepositoryFullName: repos[2].FullName, InstallationGitHubID: 7000, Project: "fernwick-ci", Zone: "europe-west4-a", MachineType: "n2-standard-8", State: store.MachineWaiting, CreatedAt: launched, LaunchedAt: &launched})
	c.ok(err)
	onDemand, err := c.store.UpsertJob(ctx, store.Job{GitHubJobID: 38_300_014, RunID: 9_120_764_310, UserID: user.ID, RepositoryID: repos[2].ID, InstallationGitHubID: 7000, WorkflowName: "CI", JobName: "test (chromium)", Labels: "nsgo-linux-x64", RunnerClass: "nsgo-linux-x64"}, time.Now())
	c.ok(err)
	c.ok(c.store.UpsertAgentRunner(ctx, agents[3].ID, "labic-windows-x64-0412", "fernwick/journal", "windows-x64", "failed"))
	c.ok(c.store.SetAgentRunnerRemoval(ctx, agents[3].ID, "labic-windows-x64-0412", "failed", "GitHub answered 502 Bad Gateway.", time.Now()))

	c.until(captureNow.Add(-6 * time.Minute))
	running := job(repos[0], 1, store.JobRunning, "", 2*time.Minute)
	job(repos[2], 0, store.JobRunning, "", time.Minute)
	pending := job(repos[0], 4, store.JobPending, "", 0)
	job(repos[1], 6, store.JobPending, "", 0)
	for i, agent := range agents[:3] { // The Windows machine is offline.
		metrics := store.AgentMetrics{CPUPercent: []float64{61.4, 38.2, 2.1}[i], Load1: []float64{9.8, 7.1, 0.4}[i], MemoryUsedBytes: agent.MemoryTotalBytes * []int64{58, 41, 9}[i] / 100, DiskUsedBytes: agent.DiskTotalBytes * []int64{71, 33, 12}[i] / 100, SampledAt: time.Now()}
		c.ok(c.store.RecordAgentMetrics(ctx, agent.ID, metrics, time.Now()))
		if c.app.agents.register(agent.ID, nil) == nil {
			t.Fatalf("agent %s is not online", agent.Name)
		}
	}

	// The operator's workspace has build hosts of its own.
	personal := c.personal(user)
	c.ok(c.store.SetWorkspacePlan(ctx, personal, "enterprise"))
	for i, host := range []store.BuildHost{{Name: "studio-builds", OS: store.OSMacOS}, {Name: "rack-builds", OS: store.OSLinux}} {
		host.WorkspaceID = personal
		_, err := c.store.CreateBuildHost(ctx, host, hashToken(host.Name), time.Now().Add(-48*time.Hour))
		c.ok(err)
		_, err = c.store.TouchBuildHost(ctx, hashToken(host.Name), 2+i*2, "0.8.1", captureNow.Add(-20*time.Second-time.Duration(i)*5*time.Hour))
		c.ok(err)
	}
	c.until(captureNow)

	maren.page("dashboard", "/dashboard")
	maren.page("runners", "/runners")
	maren.page("job-running", "/jobs/"+apiID(running.ID))
	maren.page("job-failed", "/jobs/"+apiID(failed.ID))
	maren.page("cloud", "/cloud")
	maren.page("cloud-new", "/cloud?new=1")
	maren.page("cloud-edit", "/cloud?edit="+apiID(accounts[0].ID))
	maren.page("repositories", "/repositories")
	maren.page("builds", "/builds")
	maren.page("workspace", "/workspace")
	maren.page("account", "/account")
	resp, body = maren.post("/agent-tokens", nil)
	maren.write("agent", http.StatusOK, resp, body)
	c.captureOperatorPages(maren, user, onDemand, pending, accounts[0].ID)
}
