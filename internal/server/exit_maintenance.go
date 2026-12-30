package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	// purgeDelay is how long the rest of a deleted workspace or account stays after its deletion, and a build after its end. No request that began before is open then, and no upload address works, so nothing arrives after its place was emptied.
	purgeDelay = time.Hour
	// purgeBuilds is how many builds of one workspace a pass deletes, so that large ones do not hold up the others.
	purgeBuilds = 200
	// revokeTries is how long a deleted account keeps its GitHub authorization while GitHub does not let the control plane end it.
	revokeTries = 7 * 24 * time.Hour
)

// MaintainExits deletes what deleted workspaces and accounts left. Every step can stop at any point, and the next pass goes on. One that fails does not hold up the others.
func (s *Server) MaintainExits(ctx context.Context) error {
	s.working.Add(1)
	defer s.working.Add(-1)
	workspaces, err := s.store.DeletedWorkspaces(ctx)
	if err != nil {
		return err
	}
	for _, workspace := range workspaces {
		if err := s.purgeWorkspace(ctx, workspace); err != nil {
			slog.Error("delete the rest of a workspace failed", "workspace", workspace.ID, "error", err)
		}
	}
	accounts, err := s.store.DeletedAccounts(ctx)
	if err != nil {
		return err
	}
	for _, account := range accounts {
		if err := s.finishAccount(ctx, account); err != nil {
			slog.Warn("revoke the github authorization of a deleted account failed", "user", account.UserID, "error", err)
		}
	}
	return s.store.PruneFreeBuildHolds(ctx, s.now())
}

func (s *Server) purgeWorkspace(ctx context.Context, workspace store.Workspace) error {
	s.stripeMu.Lock()
	failed := s.closeStripe(ctx, workspace)
	s.stripeMu.Unlock()
	now := s.now()
	builds, err := s.store.DeletableBuilds(ctx, workspace.ID, now.Add(-purgeDelay), purgeBuilds)
	if err != nil {
		return errors.Join(failed, err)
	}
	for _, build := range builds {
		if err := s.purgeBuild(ctx, workspace.ID, build); err != nil {
			failed = errors.Join(failed, err)
		}
	}
	if failed != nil || now.Sub(*workspace.DeletedAt) < purgeDelay {
		return failed
	}
	done, err := s.store.FinishWorkspaceDeletion(ctx, workspace.ID, now)
	if done {
		slog.Info("nothing is left of a deleted workspace", "workspace", workspace.ID)
	}
	return err
}

// purgeBuild deletes the packages of a build and then the build. A record goes after its package, so a package without one cannot stay in the bucket.
func (s *Server) purgeBuild(ctx context.Context, workspaceID, id int64) error {
	artifacts, err := s.store.StoredArtifacts(ctx, id)
	if err != nil {
		return err
	}
	for _, artifact := range artifacts {
		// A wrong record must not delete what belongs to someone else.
		if !strings.HasPrefix(artifact.StorageKey, fmt.Sprintf("%d/%d/", workspaceID, id)) {
			return fmt.Errorf("package %d is not in the folder of build %d", artifact.ID, id)
		}
		if err := s.packages.Delete(ctx, artifact.StorageKey); err != nil {
			return fmt.Errorf("delete package %d: %w", artifact.ID, err)
		}
		if err := s.store.DeleteBuildArtifact(ctx, artifact.ID); err != nil {
			return err
		}
	}
	return s.store.DeleteBuild(ctx, workspaceID, id)
}

// closeStripe ends what could still charge the customer of a deleted workspace. The caller holds stripeMu.
func (s *Server) closeStripe(ctx context.Context, workspace store.Workspace) error {
	if s.stripe == nil || !s.hasStripeCustomer(workspace) {
		return nil
	}
	cancelled, err := s.stripe.Close(ctx, workspace.StripeCustomer)
	if cancelled > 0 {
		// Only a checkout that was open during the deletion can do this, and an operator who deletes a paid workspace.
		slog.Error("cancelled a subscription of a deleted workspace; check in Stripe whether to refund it", "workspace", workspace.ID, "count", cancelled)
	}
	return err
}

// finishAccount gives the authorization on GitHub back and erases it here. It comes again until purgeDelay is over, for what late requests wrote.
func (s *Server) finishAccount(ctx context.Context, account store.DeletedAccount) error {
	token, err := s.userGitHubToken(ctx, account.UserID)
	if err == nil {
		err = s.github.RevokeAuthorization(ctx, token)
	}
	if err != nil && !needsSignIn(err) {
		if s.now().Sub(account.DeletedAt) < revokeTries {
			return err
		}
		slog.Error("gave up revoking the github authorization of a deleted account", "user", account.UserID, "error", err)
	}
	now := s.now()
	return s.store.FinishAccountDeletion(ctx, account.UserID, now.Sub(account.DeletedAt) >= purgeDelay, now)
}
