package server

import (
	"context"
	"errors"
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
		background := context.WithoutCancel(ctx)
		s.background(func() { s.dispatchBuilds(background, workspace.ID) })
	}
	return nil
}

// signs reports whether a build would get signing credentials.
func (s *Server) signs(ctx context.Context, workspace store.Workspace, build store.Build) (bool, error) {
	plan, err := s.planSigning(ctx, build, plans.ForWorkspace(workspace))
	return len(plan.secrets) > 0, err
}

// heldBuilds returns the queued builds of a workspace that wait because signing is paused.
func (s *Server) heldBuilds(ctx context.Context, workspaceID int64) ([]int64, error) {
	workspace, err := s.store.WorkspaceByID(ctx, workspaceID)
	if err != nil || !workspace.SigningPaused {
		return nil, err
	}
	open, err := s.store.OpenBuilds(ctx)
	if err != nil {
		return nil, err
	}
	held := []int64{}
	for _, build := range open {
		if build.WorkspaceID != workspaceID || build.Status != store.BuildQueued {
			continue
		}
		waits, err := s.signs(ctx, workspace, build)
		if err != nil {
			return nil, err
		}
		if waits {
			held = append(held, build.ID)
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
	s.releaseMachine(ctx, build.RunnerID, false)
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

// waitReason says why a queued build waits. It is empty when only the machines are busy.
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
	if workspace.SigningPaused {
		if waits, err := s.signs(ctx, workspace, build); waits || err != nil {
			return signingPaused, err
		}
	}
	wait, err := s.budgetWait(ctx, build)
	if wait == "" {
		return "", err
	}
	return "This build waits, because " + wait + ".", nil
}
