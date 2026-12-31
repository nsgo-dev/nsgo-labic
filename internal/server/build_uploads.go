package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/blob"
	"github.com/nsgo-dev/nsgo-labic/internal/buildrunner"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	// uploadLife is how long an announced package keeps its place. What a build uploaded and never finished is deleted after it. It is longer than any build.
	uploadLife = 24 * time.Hour
	// uploadPause ends an upload to the control plane that does not move.
	uploadPause = time.Minute
	// uploadWork limits what the control plane does with a package after it has arrived.
	uploadWork = 15 * time.Minute
	// commitWait is how long a request waits for the check of its package. It is shorter than the server's write timeout.
	commitWait = 20 * time.Second
	// maxSignerName bounds the name of a certificate in bytes.
	maxSignerName = 1024
)

var (
	artifactNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._+@()-]{0,199}$`)
	digestPattern       = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

var errStillChecking = &cloudapi.Error{Code: cloudapi.CodeInternal, Message: "the package before is still being stored", Status: http.StatusServiceUnavailable}

// takeUpload lets a build do one thing with its packages at a time, so that a repeated request cannot meet the first one.
func (s *Server) takeUpload(buildID int64) (release func(), ok bool) {
	if _, busy := s.uploads.LoadOrStore(buildID, true); busy {
		return nil, false
	}
	s.working.Add(1)
	return func() {
		s.uploads.Delete(buildID)
		s.working.Add(-1)
	}, true
}

// handleBuildUpload reserves the place of a package and says where its content goes.
func (s *Server) handleBuildUpload(w http.ResponseWriter, r *http.Request) {
	build, ok := s.sessionBuild(w, r)
	if !ok {
		return
	}
	var req buildrunner.Upload
	if !decodeRunnerJSON(w, r, 4<<10, &req) {
		return
	}
	switch {
	case !artifactNamePattern.MatchString(req.Name):
		refuseRunner(w, refuseField(cloudapi.CodeInvalidField, "name", "the package name is not valid"))
		return
	case req.Size < 0 || req.Size > buildrunner.MaxArtifactBytes:
		refuseRunner(w, refuseField(cloudapi.CodeInvalidField, "size", "the package is over the size limit"))
		return
	case !digestPattern.MatchString(req.SHA256):
		refuseRunner(w, refuseField(cloudapi.CodeInvalidField, "sha256", "the package needs its SHA-256 in lowercase hex"))
		return
	}
	artifact := store.BuildArtifact{BuildID: build.ID, Name: req.Name, Size: req.Size, SHA256: req.SHA256, ExpiresAt: s.now().Add(uploadLife)}
	if req.Signer != nil {
		if !digestPattern.MatchString(req.Signer.SHA256) || len(req.Signer.Name) > maxSignerName {
			refuseRunner(w, refuseField(cloudapi.CodeInvalidField, "signer", "the signer is not valid"))
			return
		}
		artifact.SignerName, artifact.SignerSHA256 = sanitizeLogLine(strings.ReplaceAll(req.Signer.Name, "\x00", "")), req.Signer.SHA256
	}
	release, ok := s.takeUpload(build.ID)
	if !ok {
		refuseRunner(w, errStillChecking)
		return
	}
	defer release()
	plan, err := s.workspacePlan(r.Context(), build.WorkspaceID)
	if err != nil {
		s.runnerFailure(w, r, build.ID, "load the plan of a build", err)
		return
	}
	random, err := randomToken()
	if err != nil {
		s.runnerFailure(w, r, build.ID, "name a package", err)
		return
	}
	artifact.StorageKey = fmt.Sprintf("%d/%d/%s", build.WorkspaceID, build.ID, random)
	artifact, err = s.store.ReserveBuildArtifact(r.Context(), artifact, store.ArtifactLimits{Bytes: plan.PackageBytes, Files: buildrunner.MaxArtifacts, Packages: plan.Packages(), PeriodStart: buildPeriodStart(s.now())})
	var quota *store.QuotaError
	switch {
	case errors.Is(err, store.ErrNotFound):
		refuseRunner(w, errBuildNotRunning)
		return
	case errors.Is(err, store.ErrConflict):
		refuseRunner(w, refuse(cloudapi.CodeAlreadyExists, "the build has another package with this name"))
		return
	case errors.As(err, &quota):
		refuseRunner(w, refuse(quota.Code, quota.Reason))
		return
	case err != nil:
		s.runnerFailure(w, r, build.ID, "reserve a package", err)
		return
	}
	grant := buildrunner.Grant{Stored: !artifact.Pending}
	if bucket, direct := s.packages.(blob.Direct); direct && artifact.Pending {
		grant.URL, grant.Headers = bucket.Grant(artifact.StorageKey, artifact.Size, artifact.SHA256, s.now())
	}
	writeJSON(w, http.StatusOK, grant)
}

// announced returns the package of a request, or answers it.
func (s *Server) announced(w http.ResponseWriter, r *http.Request, buildID int64, name string) (store.BuildArtifact, bool) {
	artifact, err := s.store.BuildArtifact(r.Context(), buildID, name)
	if errors.Is(err, store.ErrNotFound) {
		refuseRunner(w, refuseField(cloudapi.CodeNotFound, "name", "the package was not announced"))
		return store.BuildArtifact{}, false
	}
	if err != nil {
		s.runnerFailure(w, r, buildID, "load a package", err)
		return store.BuildArtifact{}, false
	}
	return artifact, true
}

// handleBuildCommit checks a package that the runner sent to the bucket. The check goes on when the runner hangs up, and a repeated request finds its result.
func (s *Server) handleBuildCommit(w http.ResponseWriter, r *http.Request) {
	build, ok := s.sessionBuild(w, r)
	if !ok {
		return
	}
	var req buildrunner.Commit
	if !decodeRunnerJSON(w, r, 4<<10, &req) {
		return
	}
	artifact, ok := s.announced(w, r, build.ID, req.Name)
	if !ok {
		return
	}
	if !artifact.Pending {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	bucket, direct := s.packages.(blob.Direct)
	if !direct {
		refuseRunner(w, errNotArrived)
		return
	}
	release, ok := s.takeUpload(build.ID)
	if !ok {
		refuseRunner(w, errStillChecking)
		return
	}
	done := make(chan *cloudapi.Error, 1)
	ctx := context.WithoutCancel(r.Context())
	go s.guard("store package", func() {
		defer release()
		done <- s.checkPackage(ctx, bucket, build, artifact)
	})
	select {
	case refused := <-done:
		answerStored(w, refused)
	case <-time.After(commitWait):
		refuseRunner(w, errStillChecking)
	case <-r.Context().Done():
	}
}

var errNotArrived = refuseField(cloudapi.CodeNotFound, "name", "the package did not arrive")

func (s *Server) checkPackage(ctx context.Context, bucket blob.Direct, build store.Build, artifact store.BuildArtifact) *cloudapi.Error {
	ctx, cancel := context.WithTimeout(ctx, uploadWork)
	defer cancel()
	err := bucket.Verify(ctx, artifact.StorageKey, artifact.Size, artifact.SHA256)
	switch {
	case err == nil:
		return s.commitPackage(ctx, build, artifact)
	case errors.Is(err, blob.ErrMissing):
		return errNotArrived
	case errors.Is(err, blob.ErrDiffers):
		if err := bucket.Delete(ctx, artifact.StorageKey); err != nil {
			slog.ErrorContext(ctx, "delete a wrong package failed", "build", build.ID, "error", err)
		}
		return refuseField(cloudapi.CodeInvalidField, "sha256", "the package that arrived does not have the announced size and SHA-256")
	}
	return s.storageFault(ctx, build.ID, "check", err)
}

// commitPackage records a package that is in the storage.
func (s *Server) commitPackage(ctx context.Context, build store.Build, artifact store.BuildArtifact) *cloudapi.Error {
	err := s.store.CommitBuildArtifact(ctx, artifact.ID, s.now().AddDate(0, 0, build.RetentionDays))
	if errors.Is(err, store.ErrNotFound) {
		return errBuildNotRunning
	}
	if err != nil {
		return s.storageFault(ctx, build.ID, "record", err)
	}
	return nil
}

// storageFault remembers and logs a fault of the platform, so that the build is not charged if it fails because of it. A runner must not be able to cause one, so an upload that stops is none.
func (s *Server) storageFault(ctx context.Context, buildID int64, step string, cause error) *cloudapi.Error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	slog.ErrorContext(ctx, "store package failed", "build", buildID, "step", step, "error", cause)
	if err := s.store.SetBuildFault(ctx, buildID); err != nil {
		slog.ErrorContext(ctx, "record a storage fault failed", "build", buildID, "error", err)
	}
	return refuse(cloudapi.CodeInternal, "NSGo Cloud could not store the package")
}

func answerStored(w http.ResponseWriter, refused *cloudapi.Error) {
	if refused == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	refuseRunner(w, refused)
}

// handleBuildArtifact takes the content of an announced package for a store that takes none from runners.
func (s *Server) handleBuildArtifact(w http.ResponseWriter, r *http.Request) {
	build, ok := s.sessionBuild(w, r)
	if !ok {
		return
	}
	if _, direct := s.packages.(blob.Direct); direct {
		refuseRunner(w, refuse(cloudapi.CodeNotFound, "packages go to the address of their grant"))
		return
	}
	artifact, ok := s.announced(w, r, build.ID, r.URL.Query().Get("name"))
	if !ok {
		return
	}
	if !artifact.Pending {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	release, ok := s.takeUpload(build.ID)
	if !ok {
		refuseRunner(w, errStillChecking)
		return
	}
	defer release()
	body := &upload{body: http.MaxBytesReader(w, r.Body, artifact.Size), control: http.NewResponseController(w)}
	ctx := context.WithoutCancel(r.Context())
	path, size, digest, err := s.receiveArtifact(body)
	if err == nil {
		defer os.Remove(path)
	}
	switch {
	case body.err != nil && errors.As(body.err, new(*http.MaxBytesError)), err == nil && (size != artifact.Size || digest != artifact.SHA256):
		refuseRunner(w, refuseField(cloudapi.CodeInvalidField, "sha256", "the package does not have the announced size and SHA-256"))
	case body.err != nil:
		slog.WarnContext(r.Context(), "a package upload stopped", "build", build.ID, "error", body.err)
		refuseRunner(w, refuse(cloudapi.CodeInvalidField, "the package did not arrive completely"))
	case err != nil:
		refuseRunner(w, s.storageFault(ctx, build.ID, "receive", err))
	default:
		ctx, cancel := context.WithTimeout(ctx, uploadWork)
		defer cancel()
		if err := s.packages.Put(ctx, artifact.StorageKey, path, size, digest); err != nil {
			refuseRunner(w, s.storageFault(ctx, build.ID, "write", err))
			return
		}
		answerStored(w, s.commitPackage(ctx, build, artifact))
	}
}

// upload reads the content of a package. Packages take longer than the server's ordinary deadlines allow, so the deadlines move on while the content arrives. err is why the runner's side of the transfer failed.
type upload struct {
	body    io.Reader
	control *http.ResponseController
	err     error
}

func (u *upload) Read(p []byte) (int, error) {
	now := time.Now()
	_ = u.control.SetReadDeadline(now.Add(uploadPause))
	_ = u.control.SetWriteDeadline(now.Add(uploadPause + commitWait))
	n, err := u.body.Read(p)
	if err != nil && err != io.EOF {
		u.err = err
	}
	return n, err
}

// uploadFiles are the files of uploads in progress in the package directory.
const uploadFiles = "upload-*"

// removeUploads deletes what a process that was killed has left. Only one control plane uses the directory.
func (s *Server) removeUploads() {
	left, _ := filepath.Glob(filepath.Join(s.cfg.Builds.ArtifactDir, uploadFiles))
	for _, path := range left {
		if err := os.Remove(path); err != nil {
			slog.Error("delete an unfinished upload failed", "error", err)
		}
	}
}

// receiveArtifact writes a body to a temporary file, so its checksum is known
// before it is stored.
func (s *Server) receiveArtifact(body io.Reader) (path string, size int64, digest string, err error) {
	if err := os.MkdirAll(s.cfg.Builds.ArtifactDir, 0o700); err != nil {
		return "", 0, "", err
	}
	file, err := os.CreateTemp(s.cfg.Builds.ArtifactDir, uploadFiles)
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
