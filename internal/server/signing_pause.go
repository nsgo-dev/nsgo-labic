package server

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	signingPaused = "Signing is paused in this workspace."
	// heldAgain is how long a build waits that got a machine although it needs to sign, unless signing resumes before.
	heldAgain = 10 * time.Minute
)

// pauseSigning keeps the builds that sign waiting, or lets them start again.
func (s *Server) pauseSigning(ctx context.Context, user store.User, workspace store.Membership, paused bool) error {
	if err := requireRole(workspace.Role, store.RoleAdmin); err != nil {
		return err
	}
	if workspace.SigningPaused == paused {
		return nil
	}
	if err := s.store.SetSigningPause(ctx, workspace.ID, paused, s.now()); err != nil {
		return err
	}
	action := "signing_resumed"
	if paused {
		action = "signing_paused"
	}
	s.auditWorkspace(ctx, workspace.ID, user.Login, action, "")
	if !paused {
		s.scheduleBuilds()
	}
	return nil
}

// signs reports whether a build would get signing credentials.
func (s *Server) signs(ctx context.Context, workspace store.Workspace, build store.Build) (bool, error) {
	plan, err := s.planSigning(ctx, build, plans.ForWorkspace(workspace))
	return len(plan.secrets) > 0, err
}

// holds reports whether a queued build waits because signing is paused.
func (s *Server) holds(ctx context.Context, workspace store.Workspace, build store.Build) (bool, error) {
	if !workspace.SigningPaused || build.Status != store.BuildQueued {
		return false, nil
	}
	return s.signs(ctx, workspace, build)
}

// heldBuilds returns the builds in the queue of a system and pool that wait because signing is paused. One that cannot be checked waits too.
func (s *Server) heldBuilds(ctx context.Context, system string, pool store.BuildPool, workspaceID int64) ([]int64, error) {
	ctx, cancel := context.WithTimeout(ctx, chooseTime)
	defer cancel()
	queue, err := s.store.BuildQueue(ctx, system, pool, workspaceID)
	if err != nil {
		return nil, err
	}
	return s.heldIn(ctx, queue)
}

func (s *Server) heldIn(ctx context.Context, queue store.BuildQueue) ([]int64, error) {
	held := []int64{}
	for _, workspace := range queue.Workspaces {
		if !workspace.SigningPaused {
			continue
		}
		for _, waiting := range workspace.Builds {
			build, err := s.store.BuildByID(ctx, workspace.ID, waiting.ID)
			if err != nil {
				return nil, err
			}
			waits, err := s.holds(ctx, workspace.Workspace, build)
			if err != nil {
				slog.ErrorContext(ctx, "check a build that may have to sign failed", "build", build.ID, "error", err)
			}
			if waits || err != nil {
				held = append(held, build.ID)
			}
		}
	}
	return held, nil
}

// holdSigningBuild returns a build to the queue whose machine asks for credentials although signing was paused after the launch.
func (s *Server) holdSigningBuild(ctx context.Context, build store.Build) (bool, error) {
	workspace, err := s.store.WorkspaceByID(ctx, build.WorkspaceID)
	if err != nil || !workspace.SigningPaused {
		return false, err
	}
	ctx = context.WithoutCancel(ctx)
	s.requeueBuild(ctx, build, s.now().Add(heldAgain), false)
	s.releaseLater(ctx, build.RunnerID)
	return true, nil
}

// queuePause is the pause that counts for a build in the queue. Its time there starts again after either kind.
func queuePause(all store.BuildPause, signingChanged *time.Time, held bool) store.BuildPause {
	if held && all.Reason == "" {
		all.Reason = signingPaused
	}
	if signingChanged != nil && signingChanged.After(all.ChangedAt) {
		all.ChangedAt = *signingChanged
	}
	return all
}

// waitReason says why a queued build waits, for the page and the API. It is empty when the build starts at this moment.
func (s *Server) waitReason(ctx context.Context, build store.Build) (string, error) {
	pause, err := s.store.BuildPause(ctx)
	if err != nil || pause.Reason != "" {
		return pause.Reason, err
	}
	workspace, err := s.store.WorkspaceByID(ctx, build.WorkspaceID)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if workspace.Suspended != "" {
		return "Builds of this workspace are stopped: " + workspace.Suspended, nil
	}
	if waits, err := s.holds(ctx, workspace, build); waits || err != nil {
		return signingPaused, err
	}
	wait, err := s.budgetWait(ctx, build)
	if err != nil {
		return "", err
	}
	if wait == "" {
		return s.queueWait(ctx, workspace, build)
	}
	return "This build waits, because " + wait + ".", nil
}
