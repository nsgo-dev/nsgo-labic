package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/publish"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

type publicationQueue interface {
	ClaimUpload(context.Context, store.BuildTrigger) (store.Build, store.BuildTrigger, error)
	ClaimScopedPublication(context.Context, store.BuildTrigger) (store.Build, store.BuildTrigger, error)
	FinishScopedPublication(context.Context, store.BuildTrigger, int64, string) error
}

// A worker has no database or vault credentials. Its bearer token selects a scope on the server, never in the request.
func (s *Server) handlePublisher(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	p, ok := s.cfg.Builds.PublisherFor(r.Header.Get("Authorization"))
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	q, ok := s.store.(publicationQueue)
	if !ok || s.buildVault == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	scope := store.BuildTrigger{WorkspaceID: p.Workspace, RepositoryGitHubID: p.Repository, AppDir: p.Directory, Pattern: path.Join(p.Directory, "v*"), Target: p.Target, StoreApp: p.App}
	ctx := r.Context()
	var req publish.Request
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	if err != nil || json.Unmarshal(raw, &req) != nil || req.Target != scope.Target || req.App != scope.StoreApp {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if r.URL.Path == "/publish/finish" {
		if req.ID <= 0 || q.FinishScopedPublication(ctx, scope, req.ID, req.State) != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	b, t, err := q.ClaimScopedPublication(ctx, scope)
	if err == nil && b.ID == 0 && req.CanUpload && scope.Target == "ios" {
		b, t, err = q.ClaimUpload(ctx, scope)
	}
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if b.ID == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	job, err := s.publicationJob(ctx, b, t)
	if err != nil {
		save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := q.FinishScopedPublication(save, scope, b.ID, "failed"); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusUnprocessableEntity)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(job)
}

func (s *Server) publicationJob(ctx context.Context, b store.Build, t store.BuildTrigger) (publish.Job, error) {
	var job publish.Job
	arts, err := s.store.BuildArtifacts(ctx, b.ID)
	if err != nil {
		return job, err
	}
	a, err := publish.StoreArtifact(arts, t.Target)
	if err != nil {
		return job, err
	}
	user, err := s.store.UserByID(ctx, t.UserID)
	if err != nil {
		return job, err
	}
	link, err := s.packageLink(ctx, user, apiID(b.ID), apiID(a.ID))
	if err != nil {
		return job, err
	}
	auth, err := publish.Open(ctx, s.buildVault, t)
	if err != nil {
		return job, err
	}
	v, n := t.ReleaseVersion(b.Ref), ""
	if b.Publication == "uploading" {
		v, n = t.Candidate(b.Ref)
	}
	if v == "" {
		return job, store.ErrConflict
	}
	return publish.Job{ID: b.ID, Target: t.Target, App: t.StoreApp, Version: v, UploadNumber: n, Auth: auth, Package: link}, nil
}
