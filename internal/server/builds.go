package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/blob"
	"github.com/nsgo-dev/nsgo-labic/internal/launcher"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/secretbox"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	// buildLaunchTimeout is how long a machine may take to claim its build. A machine whose launch got no answer can appear for the same time.
	buildLaunchTimeout = 10 * time.Minute
	// buildLaunchTime covers a try of every zone, and buildTryTime one of them.
	buildLaunchTime = 5 * time.Minute
	buildTryTime    = time.Minute
	// maxBuildLaunches is how many machines may fail to claim a build before it ends.
	maxBuildLaunches = 3
	// buildLaunches is the key for the delay of launches after a failure, and for the search for leftover machines.
	buildLaunches = "builds"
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
	s.removeUploads()
}

// StopLaunches keeps queued builds waiting for the next process. A launch of this one could end halfway.
func (s *Server) StopLaunches() { s.stopping.Store(true) }

// WaitIdle waits until every package that has arrived is stored, and the work after requests is done. It returns false when ctx ends before.
func (s *Server) WaitIdle(ctx context.Context) bool {
	for s.working.Load() > 0 {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
	return true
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

// dispatchBuilds starts queued builds of one workspace while slots are free. After a failed launch, no build starts for a while, because the next one would fail too.
func (s *Server) dispatchBuilds(ctx context.Context, workspaceID int64) {
	if s.launcher == nil || s.stopping.Load() {
		return
	}
	plan, err := s.workspacePlan(ctx, workspaceID)
	if errors.Is(err, store.ErrNotFound) {
		return // It was deleted in the meantime.
	}
	if err != nil {
		slog.Error("load plan failed", "workspace", workspaceID, "error", err)
		return
	}
	held, err := s.heldBuilds(ctx, workspaceID)
	if err != nil {
		slog.Error("load builds that wait to sign failed", "workspace", workspaceID, "error", err)
		return
	}
	for !s.stopping.Load() && !s.machines.waiting(buildLaunches, s.now()) {
		token, err := randomToken()
		if err != nil {
			slog.Error("create launch token failed", "error", err)
			return
		}
		build, err := s.store.LaunchNextBuild(ctx, workspaceID, store.Launch{
			WorkspaceMax: plan.Concurrency, PlatformMax: s.machinesFor(plan), TokenHash: hashToken(token), RunnerSuffix: randomSuffix(4), Held: held,
			Budget: s.budgetFor(plan),
		}, s.now())
		if errors.Is(err, store.ErrNotFound) {
			return
		}
		if err != nil {
			slog.Error("start queued build failed", "workspace", workspaceID, "error", err)
			return
		}
		s.launchBuild(ctx, build, token, plan.SendBytes)
	}
}

// launchBuild starts the machine of a build. A build whose launch fails returns to the queue as if nothing had happened, because no build can cause that.
func (s *Server) launchBuild(ctx context.Context, build store.Build, token string, sendBytes int64) {
	// A launch that began is recorded even when the caller's time is over.
	ctx = context.WithoutCancel(ctx)
	launchCtx, cancel := context.WithTimeout(ctx, buildLaunchTime)
	defer cancel()
	err := launcher.FirstPlace(s.launcher.Places(), func(at launcher.Place) error {
		if err := s.store.PlaceBuildMachine(launchCtx, build.RunnerID, at.Zone, at.MachineType); err != nil {
			return err
		}
		tryCtx, cancel := context.WithTimeout(launchCtx, buildTryTime)
		defer cancel()
		err := s.launcher.Launch(tryCtx, launcher.Request{
			RunnerID: build.RunnerID, URL: s.cfg.Builds.RunnerURL, LaunchToken: token, MaxMinutes: build.MaxMinutes, SendBytes: sendBytes, Place: at,
		})
		if launcher.Refused(err) {
			slog.Warn("build machine has no place", "machine", build.RunnerID, "zone", at.Zone, "type", at.MachineType, "error", err)
		}
		return err
	})
	if err != nil {
		slog.Error("launch build runner failed", "build", build.ID, "runner", build.RunnerID, "error", err)
		s.machines.failed(buildLaunches, s.now())
		s.requeueBuild(ctx, build, s.now(), false)
		s.releaseMachine(ctx, build.RunnerID, launcher.Refused(err))
		return
	}
	s.machines.worked(buildLaunches)
	if err := s.store.BuildMachineLaunched(ctx, build.RunnerID, s.now()); err != nil {
		slog.Error("record build machine failed", "build", build.ID, "runner", build.RunnerID, "error", err)
	}
	// A build cancelled during the launch had no machine to destroy yet.
	s.releaseMachine(ctx, build.RunnerID, false)
}

// requeueBuild returns false when the machine claimed the build in the meantime, or the build ended.
func (s *Server) requeueBuild(ctx context.Context, build store.Build, notBefore time.Time, counted bool) (store.Build, bool) {
	queued, err := s.store.RequeueBuild(ctx, build.ID, build.RunnerID, notBefore, counted)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		slog.Error("requeue build failed", "build", build.ID, "error", err)
	}
	return queued, err == nil
}

// relaunchBuild gives a build another machine after one that never claimed it. The build ends when that happens too often.
func (s *Server) relaunchBuild(ctx context.Context, build store.Build) {
	delay := retryDelay{failures: build.LaunchAttempts}.after(s.now())
	queued, ok := s.requeueBuild(ctx, build, delay.until, true)
	if !ok {
		return
	}
	slog.Error("a build machine did not claim its build", "build", build.ID, "runner", build.RunnerID, "host", build.HostID, "attempt", queued.LaunchAttempts)
	if queued.LaunchAttempts >= maxBuildLaunches {
		s.endBuild(ctx, build.ID, store.BuildError, "The build machine did not start in several tries. This build was not charged.")
	}
	s.releaseMachine(ctx, build.RunnerID, false)
}

// endBuild finishes a build once and destroys its machine. It reports whether
// this call ended the build.
func (s *Server) endBuild(ctx context.Context, id int64, status store.BuildStatus, reason string) bool {
	if status == store.BuildFailed {
		s.markFailure(ctx, id)
	}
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
	s.auditWorkspace(ctx, build.WorkspaceID, platformActor, "build_"+string(build.Status), buildSubject(build.ID))
	s.releaseMachine(ctx, build.RunnerID, false)
	s.inBackground(ctx, s.sendStatuses)
}

// releaseMachine destroys a machine of the launcher that no build uses any more. The record stays open until the machine is seen to be gone, and maintenance tries again. Hosts destroy their own machines, which have no record. refused says that the launcher surely made no machine.
func (s *Server) releaseMachine(ctx context.Context, name string, refused bool) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	machine, err := s.store.BuildMachine(ctx, name)
	if errors.Is(err, store.ErrNotFound) || err == nil && (machine.Needed || machine.DeletedAt != nil) {
		return
	}
	if err != nil {
		slog.Error("load build machine failed", "runner", name, "error", err)
		return
	}
	// Without a launcher, nobody can ask for the machine. Compute Engine deletes it at its time limit.
	if s.launcher != nil {
		gone, err := s.launcher.Destroy(ctx, name, machine.Zone)
		if err != nil {
			slog.Error("destroy build runner failed", "build", machine.BuildID, "runner", name, "zone", machine.Zone, "error", err)
			// A refused account cannot delete either. Those launches must not use up the slots.
			gone = refused
		}
		mayAppear := machine.LaunchedAt == nil && !refused && s.now().Sub(machine.CreatedAt) <= buildLaunchTimeout
		if !gone || mayAppear {
			return
		}
	}
	if err := s.store.BuildMachineDeleted(ctx, name, s.now()); err != nil {
		slog.Error("record runner release failed", "runner", name, "error", err)
	}
}

// sweepBuildMachines deletes the machines of this control plane that are not on record, or that appeared after they counted as gone. It sees only machines with the labels of its builds, so never those of on-demand runners or of another deployment.
func (s *Server) sweepBuildMachines(ctx context.Context) {
	if s.launcher == nil || !s.machines.due(buildLaunches, s.now()) {
		return
	}
	listed := s.now()
	machines, err := s.launcher.List(ctx)
	if err != nil {
		slog.Error("list build machines failed", "error", err)
	}
	for _, found := range machines {
		machine, err := s.store.BuildMachine(ctx, found.Name)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			slog.Error("load build machine failed", "runner", found.Name, "error", err)
			continue
		}
		// The record is older than its machine. One in another zone is what an earlier try left there.
		known := err == nil && (machine.Zone == "" || machine.Zone == found.Zone)
		if known && (machine.DeletedAt == nil || !machine.DeletedAt.Before(listed)) {
			continue
		}
		slog.Warn("deleting a build machine that nothing needs", "runner", found.Name, "zone", found.Zone)
		if _, err := s.launcher.Destroy(ctx, found.Name, found.Zone); err != nil {
			slog.Error("destroy build runner failed", "runner", found.Name, "zone", found.Zone, "error", err)
		}
	}
}

// checkLaunch gives a build another machine when its own does not claim it.
func (s *Server) checkLaunch(ctx context.Context, build store.Build, now time.Time) {
	switch {
	case build.LaunchedAt == nil:
	case now.Sub(*build.LaunchedAt) > buildLaunchTimeout:
		s.relaunchBuild(ctx, build)
	case build.LaunchedAt.Before(s.started):
		// The previous process may have stopped before it asked for the machine. Its launch token is lost then.
		machine, err := s.store.BuildMachine(ctx, build.RunnerID)
		if err == nil && machine.LaunchedAt == nil {
			s.requeueBuild(ctx, build, now, false)
			s.releaseMachine(ctx, build.RunnerID, false)
		}
	}
}

// overdueBuild decides whether an open build must end, and how. started is when
// the control plane began to listen or its database came back, because its own downtime is not a runner's
// silence, and a build that ended in that time still has to report. A lost runner is charged: the build's code can stop it on purpose, and
// an operator can give credits back after a real fault. The time in the queue
// starts again after a pause.
func overdueBuild(b store.Build, pause store.BuildPause, started, now time.Time) (store.BuildStatus, string, bool) {
	switch {
	case b.Status == store.BuildQueued && pause.Reason == "" && now.Sub(b.CreatedAt) > buildQueueTimeout && now.Sub(pause.ChangedAt) > buildQueueTimeout:
		return store.BuildError, "No build machine became free in time. This build was not charged.", true
	case b.Status == store.BuildRunning && b.ClaimedAt != nil && now.Sub(*b.ClaimedAt) > time.Duration(b.MaxMinutes)*time.Minute+buildGrace && now.Sub(started) > store.LostAfter+buildGrace:
		return store.BuildFailed, fmt.Sprintf("The build reached its limit of %d minutes.", b.MaxMinutes), true
	case b.Status == store.BuildRunning && b.LastSeenAt != nil && now.Sub(*b.LastSeenAt) > store.LostAfter && now.Sub(started) > store.LostAfter:
		return store.BuildFailed, "The build machine stopped responding. A build that uses all memory or stops its own runner can cause this. The time until its last contact was charged.", true
	}
	return "", "", false
}

// MaintainBuilds ends overdue builds, replaces machines that did not start,
// retries machine cleanup, starts queued builds and deletes packages and logs
// past their retention.
func (s *Server) MaintainBuilds(ctx context.Context) error {
	s.working.Add(1)
	defer s.working.Add(-1)
	now := s.now()
	open, err := s.store.OpenBuilds(ctx)
	if err != nil {
		s.outage = true
		return err
	}
	if s.outage {
		s.outage, s.recovered = false, now
	}
	started := s.started
	if s.recovered.After(started) {
		started = s.recovered
	}
	pause, err := s.store.BuildPause(ctx)
	if err != nil {
		return err
	}
	workspaces, seen := []int64{}, map[int64]bool{}
	stopped, resumed, held := map[int64]string{}, map[int64]*time.Time{}, []int64{}
	for _, build := range open {
		if _, known := stopped[build.WorkspaceID]; !known {
			workspace, err := s.store.WorkspaceByID(ctx, build.WorkspaceID)
			switch {
			case errors.Is(err, store.ErrNotFound):
				stopped[build.WorkspaceID] = workspaceDeleted
			case err != nil:
				return err
			case workspace.Suspended != "":
				stopped[build.WorkspaceID] = "Builds of this workspace were stopped."
			default:
				stopped[build.WorkspaceID], resumed[build.WorkspaceID] = "", workspace.SigningChangedAt
				waiting, err := s.heldBuilds(ctx, build.WorkspaceID)
				if err != nil {
					return err
				}
				held = append(held, waiting...)
			}
		}
		if reason := stopped[build.WorkspaceID]; reason != "" {
			s.endBuild(ctx, build.ID, store.BuildCancelled, reason)
			continue
		}
		if status, reason, overdue := overdueBuild(build, queuePause(pause, resumed[build.WorkspaceID], slices.Contains(held, build.ID)), started, now); overdue {
			if wait, err := s.budgetWait(ctx, build); err != nil {
				return err
			} else if wait != "" {
				reason = "This build did not start in time, because " + wait + ". It was not charged."
			}
			s.endBuild(ctx, build.ID, status, reason)
		} else if build.Status == store.BuildLaunching {
			s.checkLaunch(ctx, build, now)
		}
		if !seen[build.WorkspaceID] {
			seen[build.WorkspaceID] = true
			workspaces = append(workspaces, build.WorkspaceID)
		}
	}
	if err := s.endRevokedHostBuilds(ctx); err != nil {
		return err
	}
	unneeded, err := s.store.UnneededBuildMachines(ctx)
	if err != nil {
		return err
	}
	for _, machine := range unneeded {
		s.releaseMachine(ctx, machine.Name, false)
	}
	s.sweepBuildMachines(ctx)
	s.watchBudget(ctx, now)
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
	if err := s.store.PruneAPIRequests(ctx, now); err != nil {
		return err
	}
	return s.store.PruneBuildLogs(ctx, now)
}
