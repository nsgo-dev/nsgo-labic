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
	Plan    plans.Plan
	Plans   []plans.Plan
	Usage   store.BuildUsage
	Resets  time.Time
	Builds  []store.Build
	Targets []string
	Secrets []repoSecret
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
	user, ok := s.buildUser(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	plan, err := s.accountPlan(ctx, user.ID)
	if err != nil {
		s.buildFailure(w, r, "Could not load your plan.", err)
		return
	}
	period := buildPeriodStart(s.now())
	usage, err := s.store.BuildUsage(ctx, user.ID, period)
	if err != nil {
		s.buildFailure(w, r, "Could not load your usage.", err)
		return
	}
	builds, err := s.store.BuildsByUser(ctx, user.ID, 50)
	if err != nil {
		s.buildFailure(w, r, "Could not load your builds.", err)
		return
	}
	repos, err := s.store.RepositoriesByUser(ctx, user.ID)
	if err != nil {
		s.buildFailure(w, r, "Could not load your repositories.", err)
		return
	}
	slices.SortFunc(repos, func(a, b store.Repository) int { return strings.Compare(a.FullName, b.FullName) })
	secrets := []repoSecret{}
	for _, repo := range repos {
		rows, err := s.store.BuildSecrets(ctx, user.ID, repo.GitHubID)
		if err != nil {
			s.buildFailure(w, r, "Could not load your signing secrets.", err)
			return
		}
		for _, row := range rows {
			row.Ciphertext = nil
			secrets = append(secrets, repoSecret{BuildSecret: row, Repository: repo.FullName})
		}
	}
	subscribed := false
	if s.stripe != nil {
		allowStripeRedirect(w)
		if _, err := s.store.StripeCustomer(ctx, user.ID); err == nil {
			subscribed = true
		} else if !errors.Is(err, store.ErrNotFound) {
			s.buildFailure(w, r, "Could not load your subscription.", err)
			return
		}
	}
	s.render(w, "builds", pageData{
		Status: http.StatusOK, User: &user, ActiveNav: "builds", Repos: repos, CSRF: s.ensureCSRF(w, r),
		BuildsPage: &buildsView{
			Plan: plan, Plans: plans.All, Usage: usage, Resets: period.AddDate(0, 1, 0),
			Builds: builds, Targets: buildTargets, Secrets: secrets,
			Prices: s.cfg.Builds.StripePrices, Subscribed: subscribed,
		},
	})
}

// buildRepository returns a repository the user can still read. It asks GitHub
// with the user's own authorization, because the local mirror may be stale and
// the App could read a repository the user has lost.
func (s *Server) buildRepository(ctx context.Context, userID, githubID int64) (store.Repository, int64, error) {
	repo, err := s.store.RepositoryByGitHubID(ctx, userID, githubID)
	if err != nil {
		return repo, 0, err
	}
	installations, err := s.store.InstallationsByUser(ctx, userID)
	if err != nil {
		return repo, 0, err
	}
	ciphertext, err := s.store.GitHubToken(ctx, userID)
	if err != nil {
		return repo, 0, err
	}
	token, err := s.box.Open(ciphertext)
	if err != nil {
		return repo, 0, err
	}
	for _, installation := range installations {
		if installation.ID != repo.InstallationID {
			continue
		}
		visible, err := s.github.InstallationRepositories(ctx, string(token), installation.GitHubID)
		if err != nil {
			return repo, 0, errGitHubAccess
		}
		for _, candidate := range visible {
			if candidate.ID == githubID {
				repo.FullName, repo.Private = candidate.FullName, candidate.Private
				return repo, installation.GitHubID, nil
			}
		}
	}
	return repo, 0, store.ErrNotFound
}

var errGitHubAccess = errors.New("server: github did not confirm access")

func (s *Server) handleCreateBuild(w http.ResponseWriter, r *http.Request) {
	user, ok := s.buildUser(w, r)
	if !ok {
		return
	}
	repositoryID, err := strconv.ParseInt(r.PostFormValue("repository"), 10, 64)
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, "Choose a repository.")
		return
	}
	target := r.PostFormValue("target")
	if !slices.Contains(buildTargets, target) {
		s.fail(w, r, http.StatusBadRequest, "That target is not available.")
		return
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
	repo, installationID, err := s.buildRepository(ctx, user.ID, repositoryID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.fail(w, r, http.StatusNotFound, "Repository not found, or you no longer have access to it.")
		return
	case errors.Is(err, errGitHubAccess):
		s.fail(w, r, http.StatusBadGateway, "GitHub did not confirm your access. Sign out, sign in and try again.")
		return
	case err != nil:
		s.buildFailure(w, r, "Could not load the repository.", err)
		return
	}
	if !repo.Active {
		s.fail(w, r, http.StatusConflict, "This repository is paused. Activate it first.")
		return
	}
	plan, err := s.accountPlan(ctx, user.ID)
	if err != nil {
		s.buildFailure(w, r, "Could not load your plan.", err)
		return
	}
	if repo.Private && !plan.Private {
		s.auditBuild(ctx, user.ID, "build_refused", repo.FullName)
		s.fail(w, r, http.StatusPaymentRequired, "Private repositories need a paid plan. The "+plan.Name+" plan builds public repositories.")
		return
	}
	sha, err := s.github.ResolveCommit(ctx, installationID, repo.GitHubID, repo.FullName, ref)
	if errors.Is(err, githubclient.ErrRefNotFound) {
		s.fail(w, r, http.StatusBadRequest, "That branch, tag or commit does not exist.")
		return
	}
	if err != nil {
		slog.Warn("resolve build ref failed", "error", err)
		s.fail(w, r, http.StatusBadGateway, "Could not read the repository on GitHub.")
		return
	}
	// Every current target builds on a Linux host.
	rate, ok := s.cfg.RateForOS("linux")
	if !ok || rate <= 0 {
		rate = 1
	}
	now := s.now()
	build, err := s.store.CreateBuild(ctx, store.Build{
		UserID: user.ID, RepositoryGitHubID: repo.GitHubID, Repository: repo.FullName, InstallationGitHubID: installationID,
		Private: repo.Private, Ref: ref, CommitSHA: sha, AppDir: appDir, Target: target,
		CreditsPerMinute: rate, RetentionDays: plan.RetentionDays,
	}, plan.Limits(), buildPeriodStart(now), now)
	var quota *store.QuotaError
	if errors.As(err, &quota) {
		s.auditBuild(ctx, user.ID, "build_refused", repo.FullName)
		s.fail(w, r, http.StatusPaymentRequired, quota.Reason)
		return
	}
	if err != nil {
		s.buildFailure(w, r, "Could not create the build.", err)
		return
	}
	s.auditBuild(ctx, user.ID, "build_created", buildSubject(build.ID))
	background := context.WithoutCancel(r.Context())
	s.background(func() { s.dispatchBuilds(background, user.ID) })
	http.Redirect(w, r, "/builds/"+strconv.FormatInt(build.ID, 10), http.StatusSeeOther)
}

// pathBuild loads the build in the URL for its owner.
func (s *Server) pathBuild(w http.ResponseWriter, r *http.Request, userID int64) (store.Build, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.fail(w, r, http.StatusNotFound, "That build does not exist.")
		return store.Build{}, false
	}
	build, err := s.store.BuildByID(r.Context(), userID, id)
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, http.StatusNotFound, "That build does not exist.")
		return store.Build{}, false
	}
	if err != nil {
		s.buildFailure(w, r, "Could not load the build.", err)
		return store.Build{}, false
	}
	return build, true
}

func (s *Server) handleBuildPage(w http.ResponseWriter, r *http.Request) {
	user, ok := s.buildUser(w, r)
	if !ok {
		return
	}
	build, ok := s.pathBuild(w, r, user.ID)
	if !ok {
		return
	}
	view := &buildView{Build: build}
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
	build, err := s.store.BuildByID(r.Context(), user.ID, id)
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
	build, ok := s.pathBuild(w, r, user.ID)
	if !ok {
		return
	}
	ctx := context.WithoutCancel(r.Context())
	if s.endBuild(ctx, build.ID, store.BuildCancelled, "Cancelled by "+user.Login+".") {
		s.background(func() { s.dispatchBuilds(ctx, user.ID) })
	}
	http.Redirect(w, r, "/builds/"+strconv.FormatInt(build.ID, 10), http.StatusSeeOther)
}

func (s *Server) handleDownloadArtifact(w http.ResponseWriter, r *http.Request) {
	user, ok := s.buildUser(w, r)
	if !ok {
		return
	}
	build, ok := s.pathBuild(w, r, user.ID)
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
		s.auditBuild(r.Context(), user.ID, "build_package_downloaded", buildSubject(build.ID)+" "+artifact.Name)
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
	user, ok := s.buildUser(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	plan, err := s.accountPlan(ctx, user.ID)
	if err != nil {
		s.buildFailure(w, r, "Could not load your plan.", err)
		return
	}
	if !plan.Signing {
		s.fail(w, r, http.StatusPaymentRequired, "Signing needs a paid plan.")
		return
	}
	repositoryID, _ := strconv.ParseInt(r.PostFormValue("repository"), 10, 64)
	repo, err := s.store.RepositoryByGitHubID(ctx, user.ID, repositoryID)
	if err != nil {
		s.fail(w, r, http.StatusNotFound, "Repository not found.")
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
	existing, err := s.store.BuildSecrets(ctx, user.ID, repo.GitHubID)
	if err != nil {
		s.buildFailure(w, r, "Could not load your signing secrets.", err)
		return
	}
	replaces := slices.ContainsFunc(existing, func(e store.BuildSecret) bool { return e.Kind == kind && e.Name == name })
	if !replaces && len(existing) >= maxSecretsPerRepo {
		s.fail(w, r, http.StatusBadRequest, "This repository has the most signing secrets allowed.")
		return
	}
	ciphertext, err := s.buildBox.SealFor(secretContext(user.ID, repo.GitHubID, kind, name), value)
	if err != nil {
		s.buildFailure(w, r, "Could not encrypt the value.", err)
		return
	}
	if err := s.store.SetBuildSecret(ctx, store.BuildSecret{
		UserID: user.ID, RepositoryGitHubID: repo.GitHubID, Kind: kind, Name: name, Ciphertext: ciphertext, UpdatedAt: s.now(),
	}); err != nil {
		s.buildFailure(w, r, "Could not save the value.", err)
		return
	}
	s.auditBuild(ctx, user.ID, "build_secret_saved", repo.FullName+" "+name)
	http.Redirect(w, r, "/builds#signing", http.StatusSeeOther)
}

func (s *Server) handleDeleteBuildSecret(w http.ResponseWriter, r *http.Request) {
	user, ok := s.buildUser(w, r)
	if !ok {
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	secret, err := s.store.DeleteBuildSecret(r.Context(), user.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, http.StatusNotFound, "That secret does not exist.")
		return
	}
	if err != nil {
		s.buildFailure(w, r, "Could not delete the secret.", err)
		return
	}
	s.auditBuild(r.Context(), user.ID, "build_secret_deleted", secret.Name)
	http.Redirect(w, r, "/builds#signing", http.StatusSeeOther)
}
