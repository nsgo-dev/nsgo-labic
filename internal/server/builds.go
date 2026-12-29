package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/blob"
	"github.com/nsgo-dev/nsgo-labic/internal/launcher"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/secretbox"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	// buildLaunchTimeout is how long a machine may take to claim its build.
	buildLaunchTimeout = 10 * time.Minute
	// buildGrace lets a runner report its own timeout before the platform does.
	buildGrace = 2 * time.Minute
	// buildQueueTimeout ends builds that no machine became free for.
	buildQueueTimeout = 6 * time.Hour
	maxBuildLogLines  = 20000
)

// UseBuilds sets the machine launcher and the vault for signing secrets. It is
// required when builds are enabled. A nil launcher leaves all builds to build
// hosts.
func (s *Server) UseBuilds(l launcher.Launcher, vault *secretbox.Vault) {
	s.launcher = l
	s.buildVault = vault
	if s.packages == nil {
		s.packages = blob.Dir(s.cfg.Builds.ArtifactDir)
	}
}

// UsePackageStore replaces the package directory.
func (s *Server) UsePackageStore(packages blob.Store) { s.packages = packages }

func buildPeriodStart(now time.Time) time.Time {
	return store.MonthStart(now)
}

func buildSubject(id int64) string { return "build:" + strconv.FormatInt(id, 10) }

// platformActor marks audit events that no member caused.
const platformActor = "platform"

func (s *Server) auditWorkspace(ctx context.Context, workspaceID int64, actor, action, subject string) {
	event := store.WorkspaceEvent{WorkspaceID: workspaceID, Actor: actor, Action: action, Subject: subject, CreatedAt: s.now()}
	if err := s.store.AddWorkspaceEvent(ctx, event); err != nil {
		slog.Warn("audit workspace failed", "action", action, "error", err)
	}
}

// workspacePlan returns the plan, which runs no builds while the workspace is
// suspended.
func (s *Server) workspacePlan(ctx context.Context, workspaceID int64) (plans.Plan, error) {
	workspace, err := s.store.WorkspaceByID(ctx, workspaceID)
	if err != nil {
		return plans.Plan{}, err
	}
	plan := plans.ForWorkspace(workspace)
	if workspace.Suspended != "" {
		plan.Concurrency = 0
	}
	return plan, nil
}

// machinesFor returns how many machines may run on the platform when a build of
// the plan starts. Free builds leave half of them to paying customers.
func (s *Server) machinesFor(plan plans.Plan) int {
	if plan.Paid() {
		return s.cfg.Builds.MaxRunners
	}
	return max(s.cfg.Builds.MaxRunners/2, 1)
}

// secretContext ties a signing secret to its workspace, repository and name.
func secretContext(secret store.BuildSecret) string {
	return fmt.Sprintf("build-secret:%d:%d:%s:%s", secret.WorkspaceID, secret.RepositoryGitHubID, secret.Kind, secret.Name)
}

// dispatchBuilds starts queued builds of one workspace while slots are free.
func (s *Server) dispatchBuilds(ctx context.Context, workspaceID int64) {
	if s.launcher == nil {
		return
	}
	plan, err := s.workspacePlan(ctx, workspaceID)
	if err != nil {
		slog.Error("load plan failed", "workspace", workspaceID, "error", err)
		return
	}
	for {
		token, err := randomToken()
		if err != nil {
			slog.Error("create launch token failed", "error", err)
			return
		}
		build, err := s.store.LaunchNextBuild(ctx, workspaceID, store.Launch{
			WorkspaceMax: plan.Concurrency, PlatformMax: s.machinesFor(plan), TokenHash: hashToken(token), RunnerSuffix: randomSuffix(4),
		}, s.now())
		if errors.Is(err, store.ErrNotFound) {
			return
		}
		if err != nil {
			slog.Error("start queued build failed", "workspace", workspaceID, "error", err)
			return
		}
		launchCtx, cancel := context.WithTimeout(ctx, time.Minute)
		err = s.launcher.Launch(launchCtx, launcher.Request{
			RunnerID: build.RunnerID, URL: s.cfg.Builds.RunnerURL, LaunchToken: token, MaxMinutes: build.MaxMinutes,
		})
		cancel()
		if err != nil {
			slog.Error("launch build runner failed", "build", build.ID, "error", err)
			s.endBuild(ctx, build.ID, store.BuildError, "The build machine could not be started. This build was not charged.")
			continue
		}
		// A build cancelled during the launch had no machine to destroy yet.
		if current, err := s.store.BuildByID(ctx, workspaceID, build.ID); err == nil && current.Status.Terminal() {
			s.releaseRunner(ctx, current)
		}
	}
}

// endBuild finishes a build once and destroys its machine. It reports whether
// this call ended the build.
func (s *Server) endBuild(ctx context.Context, id int64, status store.BuildStatus, reason string) bool {
	build, changed, err := s.store.FinishBuild(ctx, id, status, reason, s.now())
	if err != nil {
		slog.Error("finish build failed", "build", id, "error", err)
		return false
	}
	if changed {
		s.afterBuild(ctx, build)
	}
	return changed
}

// afterBuild records the end of a build, destroys its machine and reports the
// result to GitHub.
func (s *Server) afterBuild(ctx context.Context, build store.Build) {
	s.storeFaults.Delete(build.ID)
	s.auditWorkspace(ctx, build.WorkspaceID, platformActor, "build_"+string(build.Status), buildSubject(build.ID))
	s.releaseRunner(ctx, build)
	background := context.WithoutCancel(ctx)
	s.background(func() { s.reportStatus(background, build) })
}

// releaseRunner destroys a machine of the launcher. A failure leaves the build
// unreleased and maintenance tries again. Hosts destroy their own machines and
// report it.
func (s *Server) releaseRunner(ctx context.Context, build store.Build) {
	if build.RunnerID == "" || build.HostID != 0 || s.launcher == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if err := s.launcher.Destroy(ctx, build.RunnerID); err != nil {
		slog.Error("destroy build runner failed", "build", build.ID, "runner", build.RunnerID, "error", err)
		return
	}
	if err := s.store.MarkBuildReleased(ctx, build.ID); err != nil {
		slog.Error("record runner release failed", "build", build.ID, "error", err)
	}
}

// overdueBuild decides whether an open build must end, and how. started is when
// the control plane began to listen, because its own downtime is not a runner's
// silence. A lost runner is charged: the build's code can stop it on purpose, and
// an operator can give credits back after a real fault.
func overdueBuild(b store.Build, started, now time.Time) (store.BuildStatus, string, bool) {
	switch {
	case b.Status == store.BuildQueued && now.Sub(b.CreatedAt) > buildQueueTimeout:
		return store.BuildError, "No build machine became free in time. This build was not charged.", true
	case b.Status == store.BuildLaunching && b.LaunchedAt != nil && now.Sub(*b.LaunchedAt) > buildLaunchTimeout:
		return store.BuildError, "The build machine did not start in time. This build was not charged.", true
	case b.Status == store.BuildRunning && b.ClaimedAt != nil && now.Sub(*b.ClaimedAt) > time.Duration(b.MaxMinutes)*time.Minute+buildGrace:
		return store.BuildFailed, fmt.Sprintf("The build reached its limit of %d minutes.", b.MaxMinutes), true
	case b.Status == store.BuildRunning && b.LastSeenAt != nil && now.Sub(*b.LastSeenAt) > store.LostAfter && now.Sub(started) > store.LostAfter:
		return store.BuildFailed, "The build machine stopped responding. A build that uses all memory or stops its own runner can cause this. The time until its last contact was charged.", true
	}
	return "", "", false
}

// MaintainBuilds ends overdue builds, retries machine cleanup, starts queued
// builds and deletes packages and logs past their retention.
func (s *Server) MaintainBuilds(ctx context.Context) error {
	now := s.now()
	open, err := s.store.OpenBuilds(ctx)
	if err != nil {
		return err
	}
	workspaces, seen := []int64{}, map[int64]bool{}
	suspended := map[int64]bool{}
	for _, build := range open {
		if _, known := suspended[build.WorkspaceID]; !known {
			workspace, err := s.store.WorkspaceByID(ctx, build.WorkspaceID)
			if err != nil {
				return err
			}
			suspended[build.WorkspaceID] = workspace.Suspended != ""
		}
		if suspended[build.WorkspaceID] {
			s.endBuild(ctx, build.ID, store.BuildCancelled, "Builds of this workspace were stopped.")
			continue
		}
		if status, reason, overdue := overdueBuild(build, s.started, now); overdue {
			s.endBuild(ctx, build.ID, status, reason)
		}
		if !seen[build.WorkspaceID] {
			seen[build.WorkspaceID] = true
			workspaces = append(workspaces, build.WorkspaceID)
		}
	}
	if err := s.endRevokedHostBuilds(ctx); err != nil {
		return err
	}
	unreleased, err := s.store.UnreleasedBuilds(ctx)
	if err != nil {
		return err
	}
	for _, build := range unreleased {
		s.releaseRunner(ctx, build)
	}
	for _, workspace := range workspaces {
		s.dispatchBuilds(ctx, workspace)
	}
	expired, err := s.store.ExpiredBuildArtifacts(ctx, now)
	if err != nil {
		return err
	}
	for _, artifact := range expired {
		if err := s.packages.Delete(ctx, artifact.StorageKey); err != nil {
			slog.Error("delete expired package failed", "artifact", artifact.ID, "error", err)
			continue
		}
		if err := s.store.DeleteBuildArtifact(ctx, artifact.ID); err != nil {
			return err
		}
	}
	return s.store.PruneBuildLogs(ctx, now)
}
