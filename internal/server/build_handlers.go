package server

import (
	"context"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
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

// buildPause returns the reason that the pages show while all builds wait.
func (s *Server) buildPause(ctx context.Context) string {
	pause, err := s.store.BuildPause(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "load build pause failed", "error", err)
	}
	return pause.Reason
}

// buildForm reads what to build from a form.
func buildForm(r *http.Request) cloudapi.StartBuilds {
	return cloudapi.StartBuilds{
		RepositoryID: r.PostFormValue("repository"), Ref: strings.TrimSpace(r.PostFormValue("ref")), Targets: r.PostForm["target"],
		Channel: r.PostFormValue("channel"), AppDir: strings.TrimSpace(r.PostFormValue("app_dir")), Pool: cloudapi.Pool(r.PostFormValue("pool")),
		Signing: cloudapi.SigningPolicy(r.PostFormValue("signing")),
	}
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
	http.Redirect(w, r, signingPage(r), http.StatusSeeOther)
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
	http.Redirect(w, r, signingPage(r), http.StatusSeeOther)
}
