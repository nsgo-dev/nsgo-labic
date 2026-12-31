package server

import (
	"context"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/signing"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	maxSecretBytes    = 64 << 10
	maxSecretsPerRepo = 30
)

var (
	buildRefPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/+-]{0,199}$`)
	secretEnvPattern = regexp.MustCompile(`^NSGO_[A-Z0-9_]{1,80}$`)
	repoPathPattern  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._/-]{0,199}$`)
)

// validRepoPath accepts a clean relative path that stays inside a repository.
func validRepoPath(p string) bool {
	return repoPathPattern.MatchString(p) && path.Clean(p) == p && !strings.HasPrefix(p, ".git/")
}

// statusFilters are the states that the list of builds can be narrowed to.
var statusFilters = []store.BuildStatus{
	store.BuildQueued, store.BuildLaunching, store.BuildRunning, store.BuildSucceeded, store.BuildFailed, store.BuildCancelled, store.BuildError,
}

type buildsView struct {
	Workspace  cloudapi.Workspace
	Workspaces []cloudapi.WorkspaceRef
	Plan       plans.Plan
	Repos      []cloudapi.Repository
	Targets    []cloudapi.Target
	SelfHosted bool
	Builds     []buildRow
	List       buildList
	Triggers   []triggerView
	// Refused are the latest pushes that started no build.
	Refused  []store.RefusedPush
	Signing  []signingRepo
	Secrets  []repoSecret
	Profiles []signing.ProfileRole
	// AzureURL explains how to sign Windows packages in the cloud.
	AzureURL string
	Form     formState
	// First leads to the first package. It is nil once the workspace has one.
	First *firstSteps
}

// firstSteps is how far a workspace without packages has come.
type firstSteps struct {
	Connected bool
	// Latest is nil before the first build.
	Latest *cloudapi.Build
}

// Building reports whether the first package may still come from the latest build.
func (f firstSteps) Building() bool { return f.Latest != nil && !f.Latest.Status.Ended() }

// buildList is what the page of builds shows besides the rows.
type buildList struct {
	Repository, Target, Status string
	Repositories               []cloudapi.Repository
	Targets                    []buildTarget
	Statuses                   []store.BuildStatus
	NewestURL, OlderURL        string
}

// Filtered reports whether the list leaves builds out.
func (l buildList) Filtered() bool { return l.Repository != "" || l.Target != "" || l.Status != "" }

// buildRow is a build with what only pages show.
type buildRow struct{ cloudapi.Build }

// Duration is how long the machine worked on the build. It is empty until the build has ended.
func (b buildRow) Duration() string {
	if b.StartedAt == nil || b.FinishedAt == nil {
		return ""
	}
	return b.FinishedAt.Sub(*b.StartedAt).Round(time.Second).String()
}

type repoSecret struct {
	store.BuildSecret
	Repository string
}

// signingRepo is a repository with signing credentials or rules.
type signingRepo struct {
	store.WorkspaceRepository
	Rules []store.SigningRule
}

type triggerView struct {
	store.BuildTrigger
	Repository string
}

type buildView struct {
	buildRow
	Detail cloudapi.BuildDetail
	// Machine is the build as the platform runs it.
	Machine  store.Build
	Packages []packageView
	Log      cloudapi.LogPage
	// HelpURL explains why builds fail.
	HelpURL string
	Form    formState
}

type packageView struct{ cloudapi.Package }

func (p packageView) SizeText() string { return sizeText(p.Size) }

// sizeText writes a size as stores show it, in units of a thousand.
func sizeText(bytes int64) string {
	if bytes < 1000 {
		return strconv.FormatInt(bytes, 10) + " bytes"
	}
	size, unit := float64(bytes)/1000, 0
	for size >= 999.95 && unit < 3 {
		size, unit = size/1000, unit+1
	}
	return strconv.FormatFloat(size, 'f', 1, 64) + " " + []string{"kB", "MB", "GB", "TB"}[unit]
}

// buildUser is signedInUser for people who accepted the current terms.
func (s *Server) buildUser(w http.ResponseWriter, r *http.Request) (store.User, bool) {
	user, ok := s.signedInUser(w, r)
	return user, ok && s.termsAccepted(w, r, user)
}

// signedInUser authenticates a page request and, for forms, checks the CSRF token.
func (s *Server) signedInUser(w http.ResponseWriter, r *http.Request) (store.User, bool) {
	user, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusFound)
		return store.User{}, false
	}
	if r.Method == http.MethodPost {
		// Many of these forms start builds or make requests to GitHub.
		if ok, wait := s.formLimiter.allow(strconv.FormatInt(user.ID, 10)); !ok {
			w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())))
			s.fail(w, r, http.StatusTooManyRequests, "Too many requests. Wait a moment and try again.")
			return store.User{}, false
		}
		r.Body = http.MaxBytesReader(w, r.Body, 2*maxSecretBytes)
		if !s.validCSRF(r) {
			s.fail(w, r, http.StatusForbidden, "The form expired. Reload the page.")
			return store.User{}, false
		}
	}
	return user, true
}

func (s *Server) handleBuildsPage(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	s.renderBuilds(w, r, user, workspace, formState{})
}

// refuseOnBuilds shows a refused form of the builds page again.
func (s *Server) refuseOnBuilds(w http.ResponseWriter, r *http.Request, user store.User, workspace store.Membership, section, id, message string, err error) {
	if form, ok := s.refusedForm(r, section, id, workspace.Role, err); ok {
		s.renderBuilds(w, r, user, workspace, form)
		return
	}
	s.buildFailure(w, r, message, err)
}

func (s *Server) renderBuilds(w http.ResponseWriter, r *http.Request, user store.User, workspace store.Membership, form formState) {
	ctx, query := r.Context(), r.URL.Query()
	view := &buildsView{
		Plan: plans.ForWorkspace(workspace.Workspace), Profiles: signing.Profiles, Form: form, AzureURL: s.docsURL("signing", "sign-windows-packages-with-azure"),
		List: buildList{
			Repository: query.Get("repository"), Target: query.Get("target"), Status: query.Get("status"),
			Targets: allBuildTargets, Statuses: statusFilters,
		},
	}
	filter := cloudapi.BuildFilter{RepositoryID: view.List.Repository, Target: view.List.Target, Before: query.Get("before"), Limit: listPageSize}
	if view.List.Status != "" {
		filter.Status = []cloudapi.BuildStatus{cloudapi.BuildStatus(view.List.Status)}
	}
	var err error
	if view.Workspaces, err = s.workspaceRefs(ctx, user); err != nil {
		s.buildFailure(w, r, "Could not load your workspaces.", err)
		return
	}
	if view.Workspace, err = s.workspaceDetail(ctx, workspace); err != nil {
		s.buildFailure(w, r, "Could not load your usage.", err)
		return
	}
	page, err := s.listBuilds(ctx, user, workspace, filter)
	if err != nil {
		s.buildFailure(w, r, "Could not load your builds.", err)
		return
	}
	view.Builds = apiAll(page.Items, func(b cloudapi.Build) buildRow { return buildRow{b} })
	view.List.link(r, filter.Before, page.Next)
	joined, err := s.store.WorkspaceRepositories(ctx, workspace.ID)
	if err != nil {
		s.buildFailure(w, r, "Could not load your repositories.", err)
		return
	}
	view.List.Repositories = apiAll(joined, apiRepository)
	repos, err := s.buildRepositories(ctx, user.ID, workspace.ID)
	if err != nil {
		s.buildFailure(w, r, "Could not load your repositories.", err)
		return
	}
	view.Repos = apiAll(repos, apiRepository)
	if view.Targets, err = s.buildTargets(ctx, workspace); err != nil {
		s.buildFailure(w, r, "Could not load the build hosts.", err)
		return
	}
	if view.First, err = s.firstSteps(ctx, user, workspace, len(repos) > 0); err != nil {
		s.buildFailure(w, r, "Could not load your builds.", err)
		return
	}
	view.SelfHosted = slices.ContainsFunc(view.Targets, func(t cloudapi.Target) bool { return slices.Contains(t.Pools, cloudapi.PoolSelf) })
	triggers, err := s.store.BuildTriggers(ctx, workspace.ID)
	if err != nil {
		s.buildFailure(w, r, "Could not load your triggers.", err)
		return
	}
	for _, trigger := range triggers {
		name := "a paused or removed repository"
		if at := slices.IndexFunc(repos, func(r store.WorkspaceRepository) bool { return r.GitHubID == trigger.RepositoryGitHubID }); at >= 0 {
			name = repos[at].FullName
		}
		view.Triggers = append(view.Triggers, triggerView{BuildTrigger: trigger, Repository: name})
	}
	if view.Refused, err = s.store.RefusedPushes(ctx, workspace.ID, maxRefusedPushes); err != nil {
		s.buildFailure(w, r, "Could not load your triggers.", err)
		return
	}
	if view.Workspace.Rights.Manage {
		rules, err := s.store.SigningRules(ctx, workspace.ID)
		if err != nil {
			s.buildFailure(w, r, "Could not load your signing rules.", err)
			return
		}
		for _, repo := range repos {
			rows, err := s.store.BuildSecrets(ctx, workspace.ID, repo.GitHubID)
			if err != nil {
				s.buildFailure(w, r, "Could not load your signing secrets.", err)
				return
			}
			for _, row := range rows {
				row.Ciphertext, row.WrappedKey = nil, nil
				view.Secrets = append(view.Secrets, repoSecret{BuildSecret: row, Repository: repo.FullName})
			}
			if own := repositoryRules(rules, repo.GitHubID); len(rows) > 0 || len(own) > 0 {
				view.Signing = append(view.Signing, signingRepo{WorkspaceRepository: repo, Rules: own})
			}
		}
	}
	s.allowGitHubRedirect(w)
	s.render(w, "builds", pageData{
		Status: form.status(), User: &user, ActiveNav: "builds", CSRF: s.ensureCSRF(w, r), BuildsPage: view, BuildPause: s.buildPause(ctx),
	})
}

// firstSteps returns nil for a workspace that has a package, and for members who cannot start a build.
func (s *Server) firstSteps(ctx context.Context, user store.User, workspace store.Membership, connected bool) (*firstSteps, error) {
	if !workspace.Role.AtLeast(store.RoleDeveloper) {
		return nil, nil
	}
	done, err := s.listBuilds(ctx, user, workspace, cloudapi.BuildFilter{Status: []cloudapi.BuildStatus{cloudapi.BuildSucceeded}, Limit: 1})
	if err != nil || len(done.Items) > 0 {
		return nil, err
	}
	latest, err := s.listBuilds(ctx, user, workspace, cloudapi.BuildFilter{Limit: 1})
	if err != nil {
		return nil, err
	}
	steps := &firstSteps{Connected: connected}
	if len(latest.Items) > 0 {
		steps.Latest = &latest.Items[0]
	}
	return steps, nil
}

// buildPause returns the reason that the pages show while all builds wait.
func (s *Server) buildPause(ctx context.Context) string {
	pause, err := s.store.BuildPause(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "load build pause failed", "error", err)
	}
	return pause.Reason
}

// link sets the addresses of the other parts of the list, which keep the filters.
func (l *buildList) link(r *http.Request, before, next string) {
	query := r.URL.Query()
	address := func(before string) string {
		query.Del("before")
		if before != "" {
			query.Set("before", before)
		}
		if len(query) == 0 {
			return "/builds#builds"
		}
		return "/builds?" + query.Encode() + "#builds"
	}
	if before != "" {
		l.NewestURL = address("")
	}
	if next != "" {
		l.OlderURL = address(next)
	}
}

// buildForm reads what to build from a form.
func buildForm(r *http.Request) cloudapi.StartBuilds {
	return cloudapi.StartBuilds{
		RepositoryID: r.PostFormValue("repository"), Ref: strings.TrimSpace(r.PostFormValue("ref")), Targets: r.PostForm["target"],
		Channel: r.PostFormValue("channel"), AppDir: strings.TrimSpace(r.PostFormValue("app_dir")), Pool: cloudapi.Pool(r.PostFormValue("pool")),
		Signing: cloudapi.SigningPolicy(r.PostFormValue("signing")),
	}
}

func (s *Server) handleCreateBuild(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	ctx, cancel := contextWithTimeout(r, 20*time.Second)
	defer cancel()
	builds, err := s.createBuilds(ctx, user, workspace, buildForm(r))
	if err != nil {
		s.refuseOnBuilds(w, r, user, workspace, "new-build", "new-build", "Could not create the build.", err)
		return
	}
	if len(builds) > 1 {
		http.Redirect(w, r, "/builds#builds", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/builds/"+apiID(builds[0].ID), http.StatusSeeOther)
}

func (s *Server) handleRetryBuild(w http.ResponseWriter, r *http.Request) {
	user, ok := s.buildUser(w, r)
	if !ok {
		return
	}
	ctx, cancel := contextWithTimeout(r, 20*time.Second)
	defer cancel()
	id := r.PathValue("id")
	again, err := s.retryBuild(ctx, user, id, cloudapi.RetryBuild{SameCommit: true})
	if err == nil {
		http.Redirect(w, r, "/builds/"+again.ID, http.StatusSeeOther)
		return
	}
	if build, role, loadErr := s.memberBuild(r.Context(), user, id, store.RoleViewer); loadErr == nil {
		if form, ok := s.refusedForm(r, "build", "retry", role, err); ok {
			s.renderBuild(w, r, user, build, role, form)
			return
		}
	}
	s.buildFailure(w, r, "Could not create the build.", err)
}

func (s *Server) handleBuildPage(w http.ResponseWriter, r *http.Request) {
	user, ok := s.buildUser(w, r)
	if !ok {
		return
	}
	build, role, err := s.memberBuild(r.Context(), user, r.PathValue("id"), store.RoleViewer)
	if err != nil {
		s.buildFailure(w, r, "Could not load the build.", err)
		return
	}
	s.renderBuild(w, r, user, build, role, formState{})
}

func (s *Server) renderBuild(w http.ResponseWriter, r *http.Request, user store.User, build store.Build, role store.Role, form formState) {
	view := &buildView{buildRow: buildRow{apiBuild(build)}, Machine: build, Form: form}
	pause := s.buildPause(r.Context())
	var err error
	if view.Detail, err = s.buildDetail(r.Context(), build, role); err != nil {
		s.buildFailure(w, r, "Could not load the packages.", err)
		return
	}
	// The page already shows a pause of all builds.
	if build.Status == store.BuildQueued && pause == "" {
		if view.Detail.Reason, err = s.waitReason(r.Context(), build); err != nil {
			s.buildFailure(w, r, "Could not load the build.", err)
			return
		}
	}
	view.Packages = apiAll(view.Detail.Packages, func(p cloudapi.Package) packageView { return packageView{p} })
	if view.Log, err = s.buildLog(r.Context(), build, "", maxBuildLogLines); err != nil {
		s.buildFailure(w, r, "Could not load the log.", err)
		return
	}
	if build.Status == store.BuildFailed {
		view.HelpURL = s.docsURL("builds", "when-a-build-fails")
	}
	s.allowGitHubRedirect(w)
	s.render(w, "build", pageData{
		Status: form.status(), User: &user, ActiveNav: "builds", CSRF: s.ensureCSRF(w, r), Build: view, BuildPause: pause,
	})
}

func (s *Server) handleBuildLogsAPI(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(r)
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "sign in required")
		return
	}
	build, _, err := s.memberBuild(r.Context(), user, r.PathValue("id"), store.RoleViewer)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "that build is not available")
		return
	}
	page, err := s.buildLog(r.Context(), build, r.URL.Query().Get("after"), maxBuildLogPage)
	if err != nil {
		slog.ErrorContext(r.Context(), "load build logs failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not load the log")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"lines": apiAll(page.Lines, func(line cloudapi.LogLine) jobLogJSON { return jobLogJSON{ID: idOf(line.ID), Text: line.Text} }),
		"state": string(page.Status), "done": page.Done,
	})
}

func (s *Server) handleCancelBuild(w http.ResponseWriter, r *http.Request) {
	user, ok := s.buildUser(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	// The page of a build that ended meanwhile shows how.
	if _, err := s.cancelBuild(r.Context(), user, id); err != nil && cloudapi.CodeOf(err) != cloudapi.CodeAlreadyEnded {
		s.buildFailure(w, r, "Could not cancel the build.", err)
		return
	}
	http.Redirect(w, r, "/builds/"+id, http.StatusSeeOther)
}

func (s *Server) handleDownloadArtifact(w http.ResponseWriter, r *http.Request) {
	user, ok := s.buildUser(w, r)
	if !ok {
		return
	}
	build, _, err := s.memberBuild(r.Context(), user, r.PathValue("id"), store.RoleViewer)
	if err != nil {
		s.buildFailure(w, r, "Could not load the build.", err)
		return
	}
	artifact, err := s.buildPackage(r.Context(), build, r.PathValue("artifact"))
	if err != nil {
		s.buildFailure(w, r, "Could not load the packages.", err)
		return
	}
	audit := func() {
		s.auditWorkspace(r.Context(), build.WorkspaceID, user.Login, "build_package_downloaded", buildSubject(build.ID)+" "+artifact.Name)
	}
	if link := s.packages.Link(artifact.StorageKey, artifact.Name, s.now()); link != "" {
		audit()
		s.countLink(r.Context(), build, artifact)
		w.Header().Set("Cache-Control", "private, no-store")
		http.Redirect(w, r, link, http.StatusFound)
		return
	}
	file, err := s.packages.Open(r.Context(), artifact.StorageKey)
	if err != nil {
		s.buildFailure(w, r, "Could not read the package.", err)
		return
	}
	defer file.Close()
	audit()
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Hour))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": artifact.Name}))
	w.Header().Set("Content-Length", strconv.FormatInt(artifact.Size, 10))
	w.Header().Set("Cache-Control", "private, no-store")
	sent, err := io.Copy(w, file)
	if err != nil {
		slog.WarnContext(r.Context(), "send package failed", "artifact", artifact.ID, "error", err)
	}
	if r.Method != http.MethodHead {
		s.countServed(r.Context(), build, sent)
	}
}

// refuseSigning shows a refused form of the signing card again.
func (s *Server) refuseSigning(w http.ResponseWriter, r *http.Request, user store.User, workspace store.Membership, id string, err error) {
	s.refuseOnBuilds(w, r, user, workspace, "signing", id, "Could not change the signing credentials.", err)
}

func (s *Server) handleSetBuildSecret(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	secret := store.BuildSecret{Kind: r.PostFormValue("kind"), Name: strings.TrimSpace(r.PostFormValue("name")), Scope: scopeForm(r)}
	if err := s.setBuildSecret(r.Context(), user, workspace, r.PostFormValue("repository"), secret, r.PostFormValue("value")); err != nil {
		s.refuseSigning(w, r, user, workspace, "secret", err)
		return
	}
	http.Redirect(w, r, "/builds#signing", http.StatusSeeOther)
}

func (s *Server) handleDeleteBuildSecret(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	if err := s.deleteBuildSecret(r.Context(), user, workspace, r.PathValue("id")); err != nil {
		s.refuseSigning(w, r, user, workspace, "delete", err)
		return
	}
	http.Redirect(w, r, "/builds#signing", http.StatusSeeOther)
}
