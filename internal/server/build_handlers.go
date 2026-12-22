package server

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/buildrunner"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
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
	CanPay     bool
	Repos      []store.WorkspaceRepository
	Plan       plans.Plan
	Plans      []plans.Plan
	Usage      store.BuildUsage
	Resets     time.Time
	Builds     []store.Build
	Targets    []buildTarget
	SelfHosted bool
	Secrets    []repoSecret
	// Prices holds the plans for sale online. It is empty without Stripe.
	Prices     map[string]string
	Subscribed bool
}

type repoSecret struct {
	store.BuildSecret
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
		Workspace: workspace, Plan: plans.ForWorkspace(workspace.Workspace), Plans: plans.All,
		CanBuild: workspace.Role.AtLeast(store.RoleDeveloper), CanManage: workspace.Role.AtLeast(store.RoleAdmin), CanPay: workspace.Role == store.RoleOwner,
		Resets: period.AddDate(0, 1, 0),
		Prices: s.cfg.Builds.StripePrices, Subscribed: workspace.StripeCustomer != "",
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
	if view.CanManage {
		for _, repo := range view.Repos {
			rows, err := s.store.BuildSecrets(ctx, workspace.ID, repo.GitHubID)
			if err != nil {
				s.buildFailure(w, r, "Could not load your signing secrets.", err)
				return
			}
			for _, row := range rows {
				row.Ciphertext = nil
				view.Secrets = append(view.Secrets, repoSecret{BuildSecret: row, Repository: repo.FullName})
			}
		}
	}
	if s.stripe != nil {
		allowStripeRedirect(w)
	}
	s.render(w, "builds", pageData{
		Status: http.StatusOK, User: &user, ActiveNav: "builds", CSRF: s.ensureCSRF(w, r), BuildsPage: view,
	})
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
		return repo, errGitHubAccess
	}
	for _, candidate := range visible {
		if candidate.ID == githubID {
			repo.FullName, repo.Private = candidate.FullName, candidate.Private
			return repo, s.store.SaveWorkspaceRepository(ctx, repo)
		}
	}
	return repo, store.ErrNotFound
}

func (s *Server) userGitHubToken(ctx context.Context, userID int64) (string, error) {
	ciphertext, err := s.store.GitHubToken(ctx, userID)
	if err != nil {
		return "", err
	}
	token, err := s.box.Open(ciphertext)
	return string(token), err
}

// failRepository answers for an error of buildRepository.
func (s *Server) failRepository(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.fail(w, r, http.StatusNotFound, "Repository not found, paused, or you no longer have access to it.")
	case errors.Is(err, errGitHubAccess):
		s.fail(w, r, http.StatusBadGateway, "GitHub did not confirm your access. Sign out, sign in and try again.")
	default:
		s.buildFailure(w, r, "Could not load the repository.", err)
	}
}

var errGitHubAccess = errors.New("server: github did not confirm access")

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
	target, ok := lookupTarget(r.PostFormValue("target"))
	if !ok {
		s.fail(w, r, http.StatusBadRequest, "That target is not available.")
		return
	}
	channel, pool := r.PostFormValue("channel"), store.PoolPlatform
	if channel != "" && (channel != channelStore || !target.Store) {
		s.fail(w, r, http.StatusBadRequest, "That target has no app store package.")
		return
	}
	if r.PostFormValue("pool") == string(store.PoolSelf) {
		pool = store.PoolSelf
	}
	ref := strings.TrimSpace(r.PostFormValue("ref"))
	if !buildRefPattern.MatchString(ref) || strings.Contains(ref, "..") {
		s.fail(w, r, http.StatusBadRequest, "Enter a branch, tag or commit.")
		return
	}
	appDir := strings.TrimSpace(r.PostFormValue("app_dir"))
	if appDir == "" {
		appDir = "."
	}
	if appDir != "." && !validRepoPath(appDir) {
		s.fail(w, r, http.StatusBadRequest, "The app directory is not valid.")
		return
	}

	ctx, cancel := contextWithTimeout(r, 20*time.Second)
	defer cancel()
	repo, err := s.buildRepository(ctx, user.ID, workspace.ID, repositoryID)
	if err != nil {
		s.failRepository(w, r, err)
		return
	}
	plan := plans.ForWorkspace(workspace.Workspace)
	if plan.ID == plans.None.ID {
		s.fail(w, r, http.StatusPaymentRequired, "Team workspaces need a paid plan to build.")
		return
	}
	platform, own, err := s.offeredTargets(ctx, workspace.ID, plan)
	if err != nil {
		s.buildFailure(w, r, "Could not load the build hosts.", err)
		return
	}
	if (pool == store.PoolPlatform && !platform[target.OS]) || (pool == store.PoolSelf && !own[target.OS]) {
		s.fail(w, r, http.StatusBadRequest, "No build machines for that target are available.")
		return
	}
	if repo.Private && !plan.Private {
		s.auditWorkspace(ctx, workspace.ID, user.Login, "build_refused", repo.FullName)
		s.fail(w, r, http.StatusPaymentRequired, "Private repositories need a paid plan. The "+plan.Name+" plan builds public repositories.")
		return
	}
	sha, err := s.github.ResolveCommit(ctx, repo.InstallationGitHubID, repo.GitHubID, repo.FullName, ref)
	if errors.Is(err, githubclient.ErrRefNotFound) {
		s.fail(w, r, http.StatusBadRequest, "That branch, tag or commit does not exist.")
		return
	}
	if err != nil {
		slog.Warn("resolve build ref failed", "error", err)
		s.fail(w, r, http.StatusBadGateway, "Could not read the repository on GitHub.")
		return
	}
	rate := int64(0) // A workspace's own hosts cost no credits.
	if pool == store.PoolPlatform {
		if rate, ok = s.cfg.RateForOS(target.OS); !ok || rate <= 0 {
			rate = 1
		}
	}
	now := s.now()
	build, err := s.store.CreateBuild(ctx, store.Build{
		WorkspaceID: workspace.ID, UserID: user.ID, CreatedBy: user.Login,
		RepositoryGitHubID: repo.GitHubID, Repository: repo.FullName, InstallationGitHubID: repo.InstallationGitHubID,
		Private: repo.Private, Ref: ref, CommitSHA: sha, AppDir: appDir, Target: target.ID, Channel: channel, HostOS: target.OS, Pool: pool,
		CreditsPerMinute: rate, RetentionDays: plan.RetentionDays,
	}, plan.Limits(), buildPeriodStart(now), now)
	var quota *store.QuotaError
	if errors.As(err, &quota) {
		s.auditWorkspace(ctx, workspace.ID, user.Login, "build_refused", repo.FullName)
		s.fail(w, r, http.StatusPaymentRequired, quota.Reason)
		return
	}
	if err != nil {
		s.buildFailure(w, r, "Could not create the build.", err)
		return
	}
	s.auditWorkspace(ctx, workspace.ID, user.Login, "build_created", buildSubject(build.ID))
	background := context.WithoutCancel(r.Context())
	s.background(func() { s.dispatchBuilds(background, workspace.ID) })
	http.Redirect(w, r, "/builds/"+strconv.FormatInt(build.ID, 10), http.StatusSeeOther)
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
		Status: http.StatusOK, User: &user, ActiveNav: "builds", CSRF: s.ensureCSRF(w, r), Build: view,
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
		file, err := os.Open(s.artifactPath(artifact.StorageKey))
		if err != nil {
			s.buildFailure(w, r, "Could not read the package.", err)
			return
		}
		defer file.Close()
		s.auditWorkspace(r.Context(), build.WorkspaceID, user.Login, "build_package_downloaded", buildSubject(build.ID)+" "+artifact.Name)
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
	user, workspace, ok := s.workspaceUser(w, r, store.RoleAdmin)
	if !ok {
		return
	}
	ctx := r.Context()
	if !plans.ForWorkspace(workspace.Workspace).Signing {
		s.fail(w, r, http.StatusPaymentRequired, "Signing needs a paid plan.")
		return
	}
	repositoryID, _ := strconv.ParseInt(r.PostFormValue("repository"), 10, 64)
	repo, err := s.buildRepository(ctx, user.ID, workspace.ID, repositoryID)
	if err != nil {
		s.failRepository(w, r, err)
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
		value, err = base64.StdEncoding.DecodeString(strings.Join(strings.Fields(string(value)), ""))
		if err != nil {
			s.fail(w, r, http.StatusBadRequest, "File contents must be base64.")
			return
		}
	default:
		s.fail(w, r, http.StatusBadRequest, "Choose a variable or a file.")
		return
	}
	if len(value) == 0 || len(value) > maxSecretBytes || strings.Contains(name, "\x00") {
		s.fail(w, r, http.StatusBadRequest, "The value must be between 1 byte and 64 KiB.")
		return
	}
	existing, err := s.store.BuildSecrets(ctx, workspace.ID, repo.GitHubID)
	if err != nil {
		s.buildFailure(w, r, "Could not load your signing secrets.", err)
		return
	}
	replaces := slices.ContainsFunc(existing, func(e store.BuildSecret) bool { return e.Kind == kind && e.Name == name })
	if !replaces && len(existing) >= maxSecretsPerRepo {
		s.fail(w, r, http.StatusBadRequest, "This repository has the most signing secrets allowed.")
		return
	}
	ciphertext, err := s.buildBox.SealFor(secretContext(workspace.ID, repo.GitHubID, kind, name), value)
	if err != nil {
		s.buildFailure(w, r, "Could not encrypt the value.", err)
		return
	}
	if err := s.store.SetBuildSecret(ctx, store.BuildSecret{
		WorkspaceID: workspace.ID, RepositoryGitHubID: repo.GitHubID, Kind: kind, Name: name, Ciphertext: ciphertext, UpdatedAt: s.now(),
	}); err != nil {
		s.buildFailure(w, r, "Could not save the value.", err)
		return
	}
	s.auditWorkspace(ctx, workspace.ID, user.Login, "build_secret_saved", repo.FullName+" "+name)
	http.Redirect(w, r, "/builds#signing", http.StatusSeeOther)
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
	s.auditWorkspace(r.Context(), workspace.ID, user.Login, "build_secret_deleted", secret.Name)
	http.Redirect(w, r, "/builds#signing", http.StatusSeeOther)
}
