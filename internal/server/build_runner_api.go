package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/buildrunner"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

var artifactNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._+@()-]{0,199}$`)

func bearerHash(r *http.Request) string {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		return ""
	}
	return hashToken(token)
}

func decodeRunnerJSON(w http.ResponseWriter, r *http.Request, limit int64, into any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit)).Decode(into); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	return true
}

// sessionBuild authenticates a runner. A build that ended answers 401, which
// tells the runner to stop.
func (s *Server) sessionBuild(w http.ResponseWriter, r *http.Request) (store.Build, bool) {
	hash := bearerHash(r)
	if hash == "" {
		writeJSONError(w, http.StatusUnauthorized, "session token required")
		return store.Build{}, false
	}
	build, err := s.store.TouchBuild(r.Context(), hash, s.now())
	if errors.Is(err, store.ErrNotFound) {
		writeJSONError(w, http.StatusUnauthorized, "the build is not running")
		return store.Build{}, false
	}
	if err != nil {
		slog.Error("load build session failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not load the build")
		return store.Build{}, false
	}
	return build, true
}

func (s *Server) handleBuildClaim(w http.ResponseWriter, r *http.Request) {
	hash := bearerHash(r)
	if hash == "" {
		writeJSONError(w, http.StatusUnauthorized, "launch token required")
		return
	}
	session, err := randomToken()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not start the session")
		return
	}
	build, err := s.store.ClaimBuild(r.Context(), hash, hashToken(session), s.now())
	if errors.Is(err, store.ErrNotFound) {
		writeJSONError(w, http.StatusUnauthorized, "launch token is not valid")
		return
	}
	if err != nil {
		slog.Error("claim build failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not claim the build")
		return
	}
	s.auditWorkspace(r.Context(), build.WorkspaceID, platformActor, "build_claimed", buildSubject(build.ID))
	spec, err := s.buildSpec(r.Context(), build)
	if err != nil {
		slog.Error("prepare build failed", "build", build.ID, "error", err)
		s.endBuild(context.WithoutCancel(r.Context()), build.ID, store.BuildError, "The build could not be prepared. No credits were charged.")
		writeJSONError(w, http.StatusBadGateway, "could not prepare the build")
		return
	}
	spec.SessionToken = session
	writeJSON(w, http.StatusOK, spec)
}

func (s *Server) buildSpec(ctx context.Context, build store.Build) (buildrunner.Spec, error) {
	spec := buildrunner.Spec{
		BuildID: build.ID, GitHubAPI: s.cfg.GitHub.APIBaseURL, Repository: build.Repository, CommitSHA: build.CommitSHA,
		AppDir: build.AppDir, Target: build.Target, Channel: build.Channel, MaxMinutes: build.MaxMinutes,
	}
	// The plan is read again: a downgrade after queueing stops secret use.
	plan, err := s.workspacePlan(ctx, build.WorkspaceID)
	if err != nil {
		return spec, err
	}
	if plan.Signing {
		if err := s.addSigning(ctx, build, &spec); err != nil {
			return spec, err
		}
	}
	spec.SourceToken, err = s.github.SourceToken(ctx, build.InstallationGitHubID, build.RepositoryGitHubID)
	return spec, err
}

func (s *Server) handleBuildLogs(w http.ResponseWriter, r *http.Request) {
	build, ok := s.sessionBuild(w, r)
	if !ok {
		return
	}
	var req buildrunner.Logs
	if !decodeRunnerJSON(w, r, buildrunner.MaxLogBytes, &req) {
		return
	}
	if len(req.Lines) > buildrunner.MaxLogLines {
		writeJSONError(w, http.StatusBadRequest, "too many lines")
		return
	}
	if len(req.Lines) > 0 {
		lines := make([]string, 0, len(req.Lines))
		for _, line := range req.Lines {
			lines = append(lines, redactLogLine(strings.ReplaceAll(line, "\x00", "")))
		}
		if err := s.store.AppendBuildLogs(r.Context(), build.ID, lines, maxBuildLogLines); err != nil {
			slog.Error("store build logs failed", "build", build.ID, "error", err)
			writeJSONError(w, http.StatusInternalServerError, "could not store the logs")
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleBuildArtifact(w http.ResponseWriter, r *http.Request) {
	build, ok := s.sessionBuild(w, r)
	if !ok {
		return
	}
	name := r.URL.Query().Get("name")
	if !artifactNamePattern.MatchString(name) {
		writeJSONError(w, http.StatusBadRequest, "package name is not valid")
		return
	}
	existing, err := s.store.BuildArtifacts(r.Context(), build.ID)
	if err != nil {
		slog.Error("load packages failed", "build", build.ID, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not load the packages")
		return
	}
	if len(existing) >= buildrunner.MaxArtifacts {
		writeJSONError(w, http.StatusBadRequest, "too many packages")
		return
	}
	// Packages are larger than the server's ordinary request deadlines allow.
	control := http.NewResponseController(w)
	deadline := time.Now().Add(15 * time.Minute)
	_ = control.SetReadDeadline(deadline)
	_ = control.SetWriteDeadline(deadline)

	path, size, digest, err := s.receiveArtifact(http.MaxBytesReader(w, r.Body, buildrunner.MaxArtifactBytes))
	if err != nil {
		slog.Error("receive package failed", "build", build.ID, "error", err)
		writeJSONError(w, http.StatusBadRequest, "could not store the package")
		return
	}
	defer os.Remove(path)
	if digest != strings.ToLower(r.Header.Get(buildrunner.SHA256Header)) {
		writeJSONError(w, http.StatusBadRequest, "package checksum does not match")
		return
	}
	random, err := randomToken()
	key := fmt.Sprintf("%d/%d/%s", build.WorkspaceID, build.ID, random)
	// Only a fault of the platform may count as one: a runner that hangs up must
	// not be able to cause it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 15*time.Minute)
	defer cancel()
	if err == nil {
		err = s.packages.Put(ctx, key, path, size, digest)
	}
	if err != nil {
		s.storeFaults.Store(build.ID, true)
		slog.Error("store package failed", "build", build.ID, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not store the package")
		return
	}
	_, err = s.store.AddBuildArtifact(ctx, store.BuildArtifact{
		BuildID: build.ID, Name: name, Size: size, SHA256: digest, StorageKey: key,
		ExpiresAt: s.now().AddDate(0, 0, build.RetentionDays),
	})
	if err != nil {
		if err := s.packages.Delete(ctx, key); err != nil {
			slog.Error("delete unrecorded package failed", "key", key, "error", err)
		}
		if errors.Is(err, store.ErrConflict) {
			writeJSONError(w, http.StatusConflict, "a package with this name exists")
			return
		}
		s.storeFaults.Store(build.ID, true)
		slog.Error("record package failed", "build", build.ID, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not record the package")
		return
	}
	s.storeFaults.Delete(build.ID)
	w.WriteHeader(http.StatusNoContent)
}

// receiveArtifact writes a body to a temporary file, so its checksum is known
// before it is stored.
func (s *Server) receiveArtifact(body io.Reader) (path string, size int64, digest string, err error) {
	if err := os.MkdirAll(s.cfg.Builds.ArtifactDir, 0o700); err != nil {
		return "", 0, "", err
	}
	file, err := os.CreateTemp(s.cfg.Builds.ArtifactDir, "upload-*")
	if err != nil {
		return "", 0, "", err
	}
	hash := sha256.New()
	size, err = io.Copy(io.MultiWriter(file, hash), body)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(file.Name())
		return "", 0, "", err
	}
	return file.Name(), size, hex.EncodeToString(hash.Sum(nil)), nil
}

func (s *Server) handleBuildFinish(w http.ResponseWriter, r *http.Request) {
	build, ok := s.sessionBuild(w, r)
	if !ok {
		return
	}
	var req buildrunner.Finish
	if !decodeRunnerJSON(w, r, 16<<10, &req) {
		return
	}
	status, reason := store.BuildSucceeded, ""
	if !req.Succeeded {
		status = store.BuildFailed
		reason = sanitizeLogLine(strings.ReplaceAll(req.Reason, "\x00", ""))
		if _, fault := s.storeFaults.Load(build.ID); fault {
			status, reason = store.BuildError, "A package could not be stored. No credits were charged."
		}
	}
	ctx := context.WithoutCancel(r.Context())
	ended, changed, err := s.store.FinishBuild(ctx, build.ID, status, reason, s.now())
	if err != nil {
		slog.Error("finish build failed", "build", build.ID, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not save the result")
		return
	}
	w.WriteHeader(http.StatusNoContent)
	if !changed {
		return
	}
	// The answer goes out before the caller's machine is destroyed.
	_ = http.NewResponseController(w).Flush()
	s.background(func() {
		s.afterBuild(ctx, ended)
		s.dispatchBuilds(ctx, build.WorkspaceID)
	})
}
