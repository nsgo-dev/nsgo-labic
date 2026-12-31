package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/blob"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// packageLinkPath serves packages of the package directory to whoever has a signed address. A bucket serves its own.
const packageLinkPath = "/package-links/{build}/{package}"

func (s *Server) packageSignature(workspace, build, artifact, expires int64) []byte {
	mac := hmac.New(sha256.New, s.cfg.SecretKey)
	fmt.Fprintf(mac, "package-link:%d:%d:%d:%d", workspace, build, artifact, expires)
	return mac.Sum(nil)
}

// packageLink returns an address of a package that works for a few minutes without a token.
func (s *Server) packageLink(ctx context.Context, user store.User, buildID, id string) (cloudapi.PackageLink, error) {
	build, _, err := s.memberBuild(ctx, user, buildID, store.RoleViewer)
	if err != nil {
		return cloudapi.PackageLink{}, err
	}
	artifact, err := s.buildPackage(ctx, build, id)
	if err != nil {
		return cloudapi.PackageLink{}, err
	}
	now := s.now()
	expires := now.Add(blob.LinkLife).UTC().Truncate(time.Second)
	address := s.packages.Link(artifact.StorageKey, artifact.Name, now)
	if address != "" {
		s.countLink(ctx, build, artifact)
	} else {
		query := url.Values{
			"workspace": {apiID(build.WorkspaceID)}, "expires": {strconv.FormatInt(expires.Unix(), 10)},
			"signature": {hex.EncodeToString(s.packageSignature(build.WorkspaceID, build.ID, artifact.ID, expires.Unix()))},
		}
		address = fmt.Sprintf("%s/package-links/%d/%d?%s", s.cfg.BaseURL, build.ID, artifact.ID, query.Encode())
	}
	s.auditWorkspace(ctx, build.WorkspaceID, user.Login, "build_package_downloaded", buildSubject(build.ID)+" "+artifact.Name)
	return cloudapi.PackageLink{URL: address, ExpiresAt: expires, SHA256: artifact.SHA256, Size: artifact.Size}, nil
}

// handlePackageLink sends a package for a signed address. Like a bucket, it refuses a request with a token, which a client must not send here.
func (s *Server) handlePackageLink(w http.ResponseWriter, r *http.Request) {
	// The signature covers the workspace, whose downloads count.
	build := store.Build{ID: idOf(r.PathValue("build")), WorkspaceID: idOf(r.URL.Query().Get("workspace"))}
	id, expires := idOf(r.PathValue("package")), idOf(r.URL.Query().Get("expires"))
	signature, err := hex.DecodeString(r.URL.Query().Get("signature"))
	w.Header().Set("Cache-Control", "private, no-store")
	if err != nil || !hmac.Equal(signature, s.packageSignature(build.WorkspaceID, build.ID, id, expires)) || s.now().Unix() >= expires || r.Header.Get("Authorization") != "" {
		http.Error(w, "This link does not work any more.", http.StatusNotFound)
		return
	}
	artifact, err := s.buildPackage(r.Context(), build, apiID(id))
	if cloudapi.CodeOf(err) == cloudapi.CodeNotFound {
		http.Error(w, "This package does not exist any more.", http.StatusNotFound)
		return
	}
	if err == nil {
		sent := &countingWriter{ResponseWriter: w}
		err = s.sendPackage(sent, r, artifact)
		s.countServed(r.Context(), build, sent.bytes)
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "send package failed", "artifact", id, "error", err)
		http.Error(w, "The package could not be read.", http.StatusInternalServerError)
	}
}

// sendPackage answers with a package or the part of it that Range asks for. An error means that nothing was sent.
func (s *Server) sendPackage(w http.ResponseWriter, r *http.Request, artifact store.BuildArtifact) error {
	file, err := s.packages.Open(r.Context(), artifact.StorageKey)
	if err != nil {
		return err
	}
	defer file.Close()
	content, ok := file.(io.ReadSeeker)
	if !ok {
		return fmt.Errorf("server: the package store has no links and cannot seek")
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Hour))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": artifact.Name}))
	w.Header().Set("ETag", `"`+artifact.SHA256+`"`)
	http.ServeContent(w, r, "", time.Time{}, content)
	return nil
}
