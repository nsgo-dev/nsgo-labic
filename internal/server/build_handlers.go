package server

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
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

	"github.com/nsgo-dev/nsgo-labic/internal/buildrunner"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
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

type buildsView struct {
	Workspace  store.Membership
	Workspaces []store.Membership
	CanBuild   bool
	CanManage  bool
	Repos      []store.WorkspaceRepository
	Plan       plans.Plan
	Usage      store.BuildUsage
	Resets     time.Time
	Builds     []store.Build
	Targets    []buildTarget
	SelfHosted bool
	Triggers   []triggerView
	Signing    []signingRepo
	Secrets    []repoSecret
	Profiles   []signing.ProfileRole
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
	store.Build
	CanCancel bool
	Artifacts []store.BuildArtifact
	Logs      []store.BuildLogLine
	LogsAfter int64
}

// buildUser authenticates a page request and, for forms, checks the CSRF token.
func (s *Server) buildUser(w http.ResponseWriter, r *http.Request) (store.User, bool) {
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

func (s *Server) buildFailure(w http.ResponseWriter, r *http.Request, message string, err error) {
	slog.Error("build page failed", "path", r.URL.Path, "error", err)
	s.fail(w, r, http.StatusInternalServerError, message)
}

func (s *Server) handleBuildsPage(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleViewer)
	if !ok {
		return
	}
	ctx := r.Context()
	period := buildPeriodStart(s.now())
	view := &buildsView{
		Workspace: workspace, Plan: plans.ForWorkspace(workspace.Workspace), Profiles: signing.Profiles,
		CanBuild: workspace.Role.AtLeast(store.RoleDeveloper), CanManage: workspace.Role.AtLeast(store.RoleAdmin),
		Resets: period.AddDate(0, 1, 0),
	}
	var err error
	if view.Workspaces, err = s.store.WorkspacesByUser(ctx, user.ID); err != nil {
		s.buildFailure(w, r, "Could not load your workspaces.", err)
		return
	}
	if view.Usage, err = s.store.BuildUsage(ctx, workspace.ID, period); err != nil {
		s.buildFailure(w, r, "Could not load your usage.", err)
		return
	}
	if view.Builds, err = s.store.BuildsByWorkspace(ctx, workspace.ID, 50); err != nil {
		s.buildFailure(w, r, "Could not load your builds.", err)
		return
	}
	if view.Repos, err = s.buildRepositories(ctx, user.ID, workspace.ID); err != nil {
		s.buildFailure(w, r, "Could not load your repositories.", err)
		return
	}
	platform, own, err := s.offeredTargets(ctx, workspace.ID, view.Plan)
	if err != nil {
		s.buildFailure(w, r, "Could not load the build hosts.", err)
		return
	}
	view.SelfHosted = len(own) > 0
	for _, target := range allBuildTargets {
		if platform[target.OS] || own[target.OS] {
			view.Targets = append(view.Targets, target)
		}
	}
	triggers, err := s.store.BuildTriggers(ctx, workspace.ID)
	if err != nil {
		s.buildFailure(w, r, "Could not load your triggers.", err)
		return
	}
	for _, trigger := range triggers {
		name := "a paused or removed repository"
		if at := slices.IndexFunc(view.Repos, func(r store.WorkspaceRepository) bool { return r.GitHubID == trigger.RepositoryGitHubID }); at >= 0 {
			name = view.Repos[at].FullName
		}
		view.Triggers = append(view.Triggers, triggerView{BuildTrigger: trigger, Repository: name})
	}
	if view.CanManage {
		rules, err := s.store.SigningRules(ctx, workspace.ID)
		if err != nil {
			s.buildFailure(w, r, "Could not load your signing rules.", err)
			return
		}
		for _, repo := range view.Repos {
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
		Status: http.StatusOK, User: &user, ActiveNav: "builds", CSRF: s.ensureCSRF(w, r), BuildsPage: view, BuildPause: s.buildPause(r.Context()),
	})
}

// buildPause returns the reason that the pages show while all builds wait.
func (s *Server) buildPause(ctx context.Context) string {
	pause, err := s.store.BuildPause(ctx)
	if err != nil {
		slog.Error("load build pause failed", "error", err)
	}
	return pause.Reason
}

// buildRepositories lists the workspace's repositories and those the user
// connected but has not used here yet. Paused repositories are left out.
func (s *Server) buildRepositories(ctx context.Context, userID, workspaceID int64) ([]store.WorkspaceRepository, error) {
	repos, err := s.store.WorkspaceRepositories(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	mirror, err := s.store.RepositoriesByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	installations, err := s.store.InstallationsByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	githubIDs := map[int64]int64{}
	for _, installation := range installations {
		githubIDs[installation.ID] = installation.GitHubID
	}
	for _, repo := range mirror {
		at := slices.IndexFunc(repos, func(r store.WorkspaceRepository) bool { return r.GitHubID == repo.GitHubID })
		switch {
		case at >= 0 && !repo.Active:
			repos = slices.Delete(repos, at, at+1)
		case at >= 0:
			// Installing the App again gives a new id.
			repos[at].InstallationGitHubID = githubIDs[repo.InstallationID]
		case at < 0 && repo.Active:
			repos = append(repos, store.WorkspaceRepository{
				WorkspaceID: workspaceID, GitHubID: repo.GitHubID, InstallationGitHubID: githubIDs[repo.InstallationID],
				FullName: repo.FullName, Private: repo.Private,
			})
		}
	}
	slices.SortFunc(repos, func(a, b store.WorkspaceRepository) int { return strings.Compare(a.FullName, b.FullName) })
	return repos, nil
}

// buildRepository returns a repository the user can still read, and adds it to
// the workspace. It asks GitHub with the user's own authorization, because the
// stored list may be stale and the App could read a repository the user has
// lost.
func (s *Server) buildRepository(ctx context.Context, userID, workspaceID, githubID int64) (store.WorkspaceRepository, error) {
	repos, err := s.buildRepositories(ctx, userID, workspaceID)
	if err != nil {
		return store.WorkspaceRepository{}, err
	}
	at := slices.IndexFunc(repos, func(r store.WorkspaceRepository) bool { return r.GitHubID == githubID })
	if at < 0 {
		return store.WorkspaceRepository{}, store.ErrNotFound
	}
	repo := repos[at]
	token, err := s.userGitHubToken(ctx, userID)
	if err != nil {
		return repo, err
	}
	visible, err := s.github.InstallationRepositories(ctx, token, repo.InstallationGitHubID)
	if err != nil {
		return repo, fmt.Errorf("%w: %w", errGitHubAccess, err)
	}
	for _, candidate := range visible {
		if candidate.ID == githubID {
			repo.FullName, repo.Private, repo.DefaultBranch = candidate.FullName, candidate.Private, candidate.DefaultBranch
			return repo, s.store.SaveWorkspaceRepository(ctx, repo)
		}
	}
	return repo, store.ErrNotFound
}

// failRepository answers for an error of buildRepository.
func (s *Server) failRepository(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.fail(w, r, http.StatusNotFound, "Repository not found, paused, or you no longer have access to it.")
	case errors.Is(err, errGitHubAccess), errors.Is(err, errReauthorize):
		s.failGitHub(w, r, "GitHub did not confirm your access. Try again.", err)
	default:
		s.buildFailure(w, r, "Could not load the repository.", err)
	}
}

// buildRequest reads what to build from a form. It leaves out the ref, which a
// trigger replaces with a pattern.
func (s *Server) buildRequest(w http.ResponseWriter, r *http.Request) (store.Build, bool) {
	target, ok := lookupTarget(r.PostFormValue("target"))
	if !ok {
		s.fail(w, r, http.StatusBadRequest, "That target is not available.")
		return store.Build{}, false
	}
	build := store.Build{Target: target.ID, Channel: r.PostFormValue("channel"), Pool: store.PoolPlatform, AppDir: strings.TrimSpace(r.PostFormValue("app_dir"))}
	if build.Channel != "" && (build.Channel != channelStore || !target.Store) {
		s.fail(w, r, http.StatusBadRequest, "That target has no app store package.")
		return store.Build{}, false
	}
	if r.PostFormValue("pool") == string(store.PoolSelf) {
		build.Pool = store.PoolSelf
	}
	if build.AppDir == "" {
		build.AppDir = "."
	}
	if build.AppDir != "." && !validRepoPath(build.AppDir) {
		s.fail(w, r, http.StatusBadRequest, "The app directory is not valid.")
		return store.Build{}, false
	}
	return build, true
}

func validRef(ref string) bool {
	return buildRefPattern.MatchString(ref) && !strings.Contains(ref, "..")
}

func (s *Server) handleCreateBuild(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleDeveloper)
	if !ok {
		return
	}
	repositoryID, err := strconv.ParseInt(r.PostFormValue("repository"), 10, 64)
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, "Choose a repository.")
		return
	}
	request, ok := s.buildRequest(w, r)
	if !ok {
		return
	}
	request.UserID, request.CreatedBy, request.Ref = user.ID, user.Login, strings.TrimSpace(r.PostFormValue("ref"))
	if !validRef(request.Ref) {
		s.fail(w, r, http.StatusBadRequest, "Enter a branch, tag or commit.")
		return
	}

	ctx, cancel := contextWithTimeout(r, 20*time.Second)
	defer cancel()
	repo, err := s.buildRepository(ctx, user.ID, workspace.ID, repositoryID)
	if err != nil {
		s.failRepository(w, r, err)
		return
	}
	build, err := s.startBuild(ctx, workspace.Workspace, repo, request, user.Login)
	var refused *buildRefusal
	if errors.As(err, &refused) {
		s.fail(w, r, refused.Status, refused.Message)
		return
	}
	if err != nil {
		s.buildFailure(w, r, "Could not create the build.", err)
		return
	}
	http.Redirect(w, r, "/builds/"+strconv.FormatInt(build.ID, 10), http.StatusSeeOther)
}

// buildRefusal says why a build may not start.
type buildRefusal struct {
	Status  int
	Message string
}

func (e *buildRefusal) Error() string { return "server: build refused: " + e.Message }

// oldEnoughForFree makes it costly to collect free credits with new accounts.
func (s *Server) oldEnoughForFree(ctx context.Context, userID int64) (bool, error) {
	if s.cfg.Builds.FreeAccountDays <= 0 {
		return true, nil
	}
	user, err := s.store.UserByID(ctx, userID)
	if err != nil {
		return false, err
	}
	return user.GitHubCreatedAt != nil && !user.GitHubCreatedAt.After(s.now().AddDate(0, 0, -s.cfg.Builds.FreeAccountDays)), nil
}

// startBuild applies the plan, creates a build and starts it when a slot is
// free. The caller has checked the request's form and the user's access. actor
// is who the audit log names.
func (s *Server) startBuild(ctx context.Context, workspace store.Workspace, repo store.WorkspaceRepository, build store.Build, actor string) (store.Build, error) {
	refuse := func(status int, message string) (store.Build, error) {
		s.auditWorkspace(ctx, workspace.ID, actor, "build_refused", repo.FullName+" "+build.Target+": "+message)
		return store.Build{}, &buildRefusal{Status: status, Message: message}
	}
	if workspace.Suspended != "" {
		return refuse(http.StatusForbidden, "Builds of this workspace are stopped: "+workspace.Suspended)
	}
	plan := plans.ForWorkspace(workspace)
	if plan.ID == plans.None.ID {
		return refuse(http.StatusPaymentRequired, "Team workspaces need a paid plan to build.")
	}
	if !plan.Paid() {
		old, err := s.oldEnoughForFree(ctx, build.UserID)
		if err != nil {
			return store.Build{}, err
		}
		if !old {
			return refuse(http.StatusForbidden, fmt.Sprintf(
				"Free builds need a GitHub account that is at least %d days old. If yours is, sign out and in again. Paid plans have no such limit.", s.cfg.Builds.FreeAccountDays))
		}
	}
	target, ok := lookupTarget(build.Target)
	if target.OS == store.OSMacOS && build.Pool == store.PoolPlatform && !plan.Apple {
		return refuse(http.StatusPaymentRequired, "Apple targets need a paid plan.")
	}
	platform, own, err := s.offeredTargets(ctx, workspace.ID, plan)
	if err != nil {
		return store.Build{}, err
	}
	if !ok || (build.Pool == store.PoolPlatform && !platform[target.OS]) || (build.Pool == store.PoolSelf && !own[target.OS]) {
		return refuse(http.StatusBadRequest, "No build machines for that target are available.")
	}
	if repo.Private && !plan.Private {
		return refuse(http.StatusPaymentRequired, "Private repositories need a paid plan. The "+plan.Name+" plan builds public repositories.")
	}
	if build.CommitSHA == "" {
		build, err = s.resolveBuildRef(ctx, repo, build)
		if errors.Is(err, githubclient.ErrRefNotFound) {
			return refuse(http.StatusBadRequest, "That branch, tag or commit does not exist.")
		}
		if errors.Is(err, githubclient.ErrAmbiguousRef) {
			return refuse(http.StatusConflict, fmt.Sprintf("%s is the name of a branch and of a tag. Enter refs/heads/%[1]s or refs/tags/%[1]s.", build.Ref))
		}
		if err != nil {
			slog.Warn("resolve build ref failed", "error", err)
			return refuse(http.StatusBadGateway, "Could not read the repository on GitHub.")
		}
	}
	build.CreditsPerMinute = 0 // A workspace's own hosts cost no credits.
	if build.Pool == store.PoolPlatform {
		if build.CreditsPerMinute, ok = s.cfg.RateForOS(target.OS); !ok || build.CreditsPerMinute <= 0 {
			build.CreditsPerMinute = 1
		}
	}
	build.WorkspaceID, build.HostOS, build.RetentionDays = workspace.ID, target.OS, plan.RetentionDays
	build.RepositoryGitHubID, build.Repository, build.InstallationGitHubID, build.Private = repo.GitHubID, repo.FullName, repo.InstallationGitHubID, repo.Private
	now := s.now()
	created, err := s.store.CreateBuild(ctx, build, plan.Limits(), buildPeriodStart(now), now)
	var quota *store.QuotaError
	if errors.As(err, &quota) {
		return refuse(http.StatusPaymentRequired, quota.Reason)
	}
	if err != nil {
		return store.Build{}, err
	}
	s.auditWorkspace(ctx, workspace.ID, actor, "build_created", buildSubject(created.ID))
	background := context.WithoutCancel(ctx)
	s.background(func() {
		// The first status comes before the launch, so it cannot replace a result.
		s.reportStatus(background, created)
		s.dispatchBuilds(background, workspace.ID)
	})
	return created, nil
}

// resolveBuildRef fills in the commit and the kind of the build's ref. The full name of a branch or tag, such as refs/heads/main, names its kind.
func (s *Server) resolveBuildRef(ctx context.Context, repo store.WorkspaceRepository, build store.Build) (store.Build, error) {
	kind, name := refName(build.Ref)
	if kind != "" {
		if !validRef(name) {
			return build, githubclient.ErrRefNotFound
		}
		build.Ref = name
	}
	ref, err := s.github.ResolveRef(ctx, repo.InstallationGitHubID, repo.GitHubID, repo.FullName, kind, build.Ref)
	if err != nil {
		return build, err
	}
	build.CommitSHA, build.RefKind = ref.CommitSHA, ref.Kind
	return build, nil
}

// pathBuild loads the build in the URL for a member with at least the role.
func (s *Server) pathBuild(w http.ResponseWriter, r *http.Request, userID int64, min store.Role) (store.Build, store.Role, bool) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	build, role, err := s.store.BuildForMember(r.Context(), userID, id)
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, http.StatusNotFound, "That build does not exist.")
		return store.Build{}, "", false
	}
	if err != nil {
		s.buildFailure(w, r, "Could not load the build.", err)
		return store.Build{}, "", false
	}
	if !role.AtLeast(min) {
		s.fail(w, r, http.StatusForbidden, "Your role in this workspace does not allow that.")
		return store.Build{}, "", false
	}
	return build, role, true
}

func (s *Server) handleBuildPage(w http.ResponseWriter, r *http.Request) {
	user, ok := s.buildUser(w, r)
	if !ok {
		return
	}
	build, role, ok := s.pathBuild(w, r, user.ID, store.RoleViewer)
	if !ok {
		return
	}
	view := &buildView{Build: build, CanCancel: role.AtLeast(store.RoleDeveloper) && !build.Status.Terminal()}
	var err error
	if view.Artifacts, err = s.store.BuildArtifacts(r.Context(), build.ID); err != nil {
		s.buildFailure(w, r, "Could not load the packages.", err)
		return
	}
	if view.Logs, err = s.store.BuildLogsAfter(r.Context(), build.ID, 0, maxBuildLogLines); err != nil {
		s.buildFailure(w, r, "Could not load the log.", err)
		return
	}
	if n := len(view.Logs); n > 0 {
		view.LogsAfter = view.Logs[n-1].ID
	}
	s.render(w, "build", pageData{
		Status: http.StatusOK, User: &user, ActiveNav: "builds", CSRF: s.ensureCSRF(w, r), Build: view, BuildPause: s.buildPause(r.Context()),
	})
}

func (s *Server) handleBuildLogsAPI(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(r)
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "sign in required")
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	build, _, err := s.store.BuildForMember(r.Context(), user.ID, id)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "that build is not available")
		return
	}
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	lines, err := s.store.BuildLogsAfter(r.Context(), build.ID, after, 500)
	if err != nil {
		slog.Error("load build logs failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not load the log")
		return
	}
	out := make([]jobLogJSON, 0, len(lines))
	for _, line := range lines {
		out = append(out, jobLogJSON{ID: line.ID, Text: line.Text})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"lines": out, "state": string(build.Status), "done": build.Status.Terminal() && len(lines) == 0,
	})
}

func (s *Server) handleCancelBuild(w http.ResponseWriter, r *http.Request) {
	user, ok := s.buildUser(w, r)
	if !ok {
		return
	}
	build, _, ok := s.pathBuild(w, r, user.ID, store.RoleDeveloper)
	if !ok {
		return
	}
	ctx := context.WithoutCancel(r.Context())
	if s.endBuild(ctx, build.ID, store.BuildCancelled, "Cancelled by "+user.Login+".") {
		s.background(func() { s.dispatchBuilds(ctx, build.WorkspaceID) })
	}
	http.Redirect(w, r, "/builds/"+strconv.FormatInt(build.ID, 10), http.StatusSeeOther)
}

func (s *Server) handleDownloadArtifact(w http.ResponseWriter, r *http.Request) {
	user, ok := s.buildUser(w, r)
	if !ok {
		return
	}
	build, _, ok := s.pathBuild(w, r, user.ID, store.RoleViewer)
	if !ok {
		return
	}
	artifactID, _ := strconv.ParseInt(r.PathValue("artifact"), 10, 64)
	artifacts, err := s.store.BuildArtifacts(r.Context(), build.ID)
	if err != nil {
		s.buildFailure(w, r, "Could not load the packages.", err)
		return
	}
	for _, artifact := range artifacts {
		if artifact.ID != artifactID || !artifact.ExpiresAt.After(s.now()) {
			continue
		}
		audit := func() {
			s.auditWorkspace(r.Context(), build.WorkspaceID, user.Login, "build_package_downloaded", buildSubject(build.ID)+" "+artifact.Name)
		}
		if link := s.packages.Link(artifact.StorageKey, artifact.Name, s.now()); link != "" {
			audit()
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
		if _, err := io.Copy(w, file); err != nil {
			slog.Warn("send package failed", "artifact", artifact.ID, "error", err)
		}
		return
	}
	s.fail(w, r, http.StatusNotFound, "That package does not exist or has expired.")
}

func (s *Server) handleSetBuildSecret(w http.ResponseWriter, r *http.Request) {
	user, _, repo, ok := s.signingRepository(w, r)
	if !ok {
		return
	}
	kind, name := r.PostFormValue("kind"), strings.TrimSpace(r.PostFormValue("name"))
	value := []byte(r.PostFormValue("value"))
	switch kind {
	case buildrunner.SecretEnv:
		if !secretEnvPattern.MatchString(name) {
			s.fail(w, r, http.StatusBadRequest, "A variable name starts with NSGO_ and uses capital letters, digits and underscores.")
			return
		}
	case buildrunner.SecretFile:
		if !validRepoPath(name) {
			s.fail(w, r, http.StatusBadRequest, "Enter a file path inside the repository, such as assets/codesign.pfx.")
			return
		}
		decoded, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(string(value)), ""))
		if err != nil {
			s.fail(w, r, http.StatusBadRequest, "File contents must be base64.")
			return
		}
		value = decoded
	default:
		s.fail(w, r, http.StatusBadRequest, "Choose a variable or a file.")
		return
	}
	if len(value) == 0 || len(value) > maxSecretBytes || strings.Contains(string(value), "\x00") && kind == buildrunner.SecretEnv {
		s.fail(w, r, http.StatusBadRequest, "The value must be between 1 byte and 64 KiB.")
		return
	}
	s.saveSecret(w, r, user, repo, store.BuildSecret{Kind: kind, Name: name}, value)
}

func (s *Server) handleDeleteBuildSecret(w http.ResponseWriter, r *http.Request) {
	user, workspace, ok := s.workspaceUser(w, r, store.RoleAdmin)
	if !ok {
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	secret, err := s.store.DeleteBuildSecret(r.Context(), workspace.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, http.StatusNotFound, "That secret does not exist.")
		return
	}
	if err != nil {
		s.buildFailure(w, r, "Could not delete the secret.", err)
		return
	}
	s.auditWorkspace(r.Context(), workspace.ID, user.Login, "build_secret_deleted", secretLabel(secret))
	http.Redirect(w, r, "/builds#signing", http.StatusSeeOther)
}
