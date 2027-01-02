package server

import (
	"context"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/publish"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// RunStoreReviews reconciles receipts independently of the workers. This loop never schedules submissions.
func (s *Server) RunStoreReviews(ctx context.Context, db *store.Postgres) {
	for ctx.Err() == nil {
		work, cancel := context.WithTimeout(ctx, 90*time.Second)
		task, err := db.ClaimReview(work)
		if err == nil && task.BuildID > 0 {
			err = s.checkStore(work, db, task)
		}
		cancel()
		delay := 30 * time.Second
		if err != nil {
			slog.WarnContext(ctx, "store review check deferred", "build", task.BuildID)
		} else if task.BuildID != 0 {
			delay = time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

func (s *Server) checkStore(ctx context.Context, db *store.Postgres, a store.ReviewTask) error {
	t := a.Trigger
	if !s.canPublish(t) {
		return nil
	}
	if a.Identity == "" {
		arts, err := db.BuildArtifacts(ctx, a.BuildID)
		if err != nil {
			return err
		}
		art, err := publish.StoreArtifact(arts, t.Target)
		if err != nil {
			return err
		}
		a.Identity = art.SHA256
		if t.Target == "ios" {
			a.Identity, err = s.ipaNumber(ctx, *art, t.StoreApp, a.Version)
			if err != nil {
				return err
			}
		}
	}
	auth, err := publish.Open(ctx, s.buildVault, t)
	if err != nil {
		return err
	}
	state, err := publish.Review(ctx, t.Target, t.StoreApp, a.Version, a.Identity, auth)
	if err != nil {
		return err
	}
	if err = db.SaveReview(ctx, a, state); err != nil {
		return err
	}
	if state != "" && a.Previous != state {
		s.auditWorkspace(ctx, t.WorkspaceID, "system", "store_"+state, buildSubject(a.BuildID))
		slog.InfoContext(ctx, "store review changed", "build", a.BuildID, "state", state)
	}
	return nil
}

func (s *Server) ipaNumber(ctx context.Context, a store.BuildArtifact, app, version string) (string, error) {
	body, err := s.packages.Open(ctx, a.StorageKey)
	if err != nil {
		return "", err
	}
	defer body.Close()
	path, size, digest, err := s.receiveArtifact(io.LimitReader(body, a.Size+1))
	if err != nil {
		return "", err
	}
	defer os.Remove(path)
	if size != a.Size || digest != a.SHA256 {
		return "", store.ErrConflict
	}
	return publish.InspectIPA(path, app, version, "")
}

func (s *Server) correctReview(ctx context.Context, caller apiCaller, ws store.Membership, in cloudapi.ProjectRequest) (cloudapi.Project, error) {
	var out cloudapi.Project
	b, _, err := s.memberBuild(ctx, caller.user, in.Correction.Build, store.RoleOwner)
	if err != nil {
		return out, err
	}
	denied := refuseField(cloudapi.CodeInvalidField, "correction", "Check the rejected version, active authorization and review notes.")
	if b.WorkspaceID != ws.ID || b.UserID != caller.user.ID || b.Target != "ios" || b.CommitSHA != in.Commit || b.Review != "rejected" {
		return out, denied
	}
	_, access, err := s.readableRepository(ctx, caller.user.ID, ws.ID, b.RepositoryGitHubID, fieldRepository)
	if err != nil {
		return out, err
	}
	if access < githubclient.Write {
		return out, refuse(cloudapi.CodeForbiddenRole, "Write access is required.")
	}
	db, ok := s.store.(*store.Postgres)
	if !ok {
		return out, denied
	}
	a, err := db.ReserveCorrection(ctx, b.ID, caller.user.ID)
	if err != nil || !s.canPublish(a.Trigger) {
		return out, denied
	}
	work, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	auth, err := publish.Open(work, s.buildVault, a.Trigger)
	if err != nil {
		return out, denied
	}
	video := in.Correction.Video
	if video != nil && video.Phase != "" {
		defer func() {
			save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			if e := db.EndVideoStep(save, a); e != nil {
				slog.WarnContext(save, "video step lease will expire", "build", a.BuildID)
			}
		}()
	} else {
		s.auditWorkspace(ctx, ws.ID, b.CreatedBy, "store_correction_requested", buildSubject(b.ID))
	}
	var result cloudapi.VideoTransfer
	state, err := publish.CorrectReview(work, auth, a.Trigger.StoreApp, a.Version, a.Identity, *in.Correction, &result)
	if err != nil {
		return out, denied
	}
	if video != nil && video.Phase != "" {
		out.Transfer = &result
		return out, nil
	}
	save, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	if err = db.SaveReview(save, a, state); err != nil {
		return out, denied
	}
	s.auditWorkspace(save, ws.ID, b.CreatedBy, "store_resubmitted", buildSubject(b.ID))
	out.Identifier, out.ReviewState = a.Trigger.StoreApp, state
	return out, nil
}
