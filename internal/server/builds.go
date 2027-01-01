package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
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
	// releaseTime covers the deletion of one machine, and recordTime what the database has to know after a launch, which can be a deletion as well.
	releaseTime = time.Minute
	recordTime  = 2 * time.Minute
	// maxBuildLaunches is how many machines may fail to claim a build before it ends.
	maxBuildLaunches = 3
	// buildLaunches is the key for the delay of launches after a failure.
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
		slog.WarnContext(ctx, "audit workspace failed", "action", action, "error", err)
	}
}

// workspacePlan returns the plan, which runs no builds while the workspace is
// suspended.
func (s *Server) workspacePlan(ctx context.Context, workspaceID int64) (plans.Plan, error) {
	workspace, err := s.store.WorkspaceByID(ctx, workspaceID)
	if err != nil {
		return plans.Plan{}, err
	}
	return runningPlan(workspace), nil
}

func runningPlan(workspace store.Workspace) plans.Plan {
	plan := plans.ForWorkspace(workspace)
	if workspace.Suspended != "" {
		plan.Concurrency = 0
	}
	return plan
}

// machinesFor returns how many of the platform's machines with one system may exist when a build of the plan starts. Free builds leave half of them to paying customers.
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

// launchBuild starts the machine of a build. A build whose launch fails returns to the queue as if nothing had happened, because no build can cause that.
func (s *Server) launchBuild(ctx context.Context, build store.Build, token string, plan plans.Plan) {
	launchCtx, cancel := context.WithTimeout(ctx, buildLaunchTime)
	defer cancel()
	asked := s.now()
	err := launcher.FirstPlace(s.launcher.Places(), func(at launcher.Place) error {
		if err := s.store.PlaceBuildMachine(launchCtx, build.RunnerID, at.Zone, at.MachineType); err != nil {
			return err
		}
		tryCtx, cancel := context.WithTimeout(launchCtx, buildTryTime)
		defer cancel()
		err := s.launcher.Launch(tryCtx, launcher.Request{
			RunnerID: build.RunnerID, URL: s.cfg.Builds.RunnerURL, LaunchToken: token, MaxMinutes: build.MaxMinutes, SendBytes: plan.SendBytes, Place: at,
		})
		if launcher.Refused(err) {
			slog.WarnContext(ctx, "build machine has no place", "machine", build.RunnerID, "zone", at.Zone, "type", at.MachineType, "error", err)
		}
		return err
	})
	s.metrics.launched(build, plan.Paid(), asked, s.now(), err)
	// How a launch ended is recorded even when its own time is over.
	ctx, cancelRecord := context.WithTimeout(ctx, recordTime)
	defer cancelRecord()
	if err != nil {
		slog.ErrorContext(ctx, "launch build runner failed", "build", build.ID, "runner", build.RunnerID, "error", err)
		s.scheduleAt(s.machines.failed(buildLaunches, s.now()))
		s.requeueBuild(ctx, build, s.now(), false)
		s.releaseMachine(ctx, build.RunnerID, launcher.Refused(err))
		return
	}
	s.machines.worked(buildLaunches)
	if err := s.store.BuildMachineLaunched(ctx, build.RunnerID, s.now()); err != nil {
		slog.ErrorContext(ctx, "record build machine failed", "build", build.ID, "runner", build.RunnerID, "error", err)
	}
	// A build cancelled during the launch had no machine to destroy yet.
	s.releaseMachine(ctx, build.RunnerID, false)
}

// requeueBuild returns false when the machine claimed the build in the meantime, or the build ended.
func (s *Server) requeueBuild(ctx context.Context, build store.Build, notBefore time.Time, counted bool) (store.Build, bool) {
	queued, err := s.store.RequeueBuild(ctx, build.ID, build.RunnerID, notBefore, counted)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		slog.ErrorContext(ctx, "requeue build failed", "build", build.ID, "error", err)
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
	s.metrics.unclaimed.Inc()
	s.scheduleAt(delay.until)
	slog.ErrorContext(ctx, "a build machine did not claim its build", "build", build.ID, "runner", build.RunnerID, "host", build.HostID, "attempt", queued.LaunchAttempts)
	if queued.LaunchAttempts >= maxBuildLaunches {
		s.endBuild(ctx, build.ID, store.BuildError, "The build machine did not start in several tries. This build was not charged.")
	}
	s.releaseLater(ctx, build.RunnerID)
}

// endBuild finishes a build once and destroys its machine. It reports whether
// this call ended the build.
func (s *Server) endBuild(ctx context.Context, id int64, status store.BuildStatus, reason string) bool {
	if status == store.BuildFailed {
		s.markFailure(ctx, id)
	}
	build, changed, err := s.store.FinishBuild(ctx, id, status, reason, s.now())
	if err != nil {
		slog.ErrorContext(ctx, "finish build failed", "build", id, "error", err)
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
	s.metrics.ended(build)
	// The plan has a free place now, also when the machine takes long to go.
	s.scheduleBuilds()
	s.releaseLater(ctx, build.RunnerID)
	s.inBackground(context.WithoutCancel(ctx), s.sendStatuses)
}

// releaseLater destroys a machine without holding up the caller.
func (s *Server) releaseLater(ctx context.Context, name string) {
	ctx = context.WithoutCancel(ctx)
	s.background(func() { s.releaseMachine(ctx, name, false) })
}

// releaseMachine destroys a machine of the launcher that no build uses any more. The record stays open until the machine is seen to be gone, and maintenance tries again. Hosts destroy their own machines, which have no record. refused says that the launcher surely made no machine.
func (s *Server) releaseMachine(ctx context.Context, name string, refused bool) {
	ctx, cancel := context.WithTimeout(ctx, releaseTime)
	defer cancel()
	machine, err := s.store.BuildMachine(ctx, name)
	if errors.Is(err, store.ErrNotFound) || err == nil && (machine.Needed || machine.DeletedAt != nil) {
		return
	}
	if err != nil {
		slog.ErrorContext(ctx, "load build machine failed", "runner", name, "error", err)
		return
	}
	// Without a launcher, nobody can ask for the machine. Compute Engine deletes it at its time limit.
	if s.launcher != nil {
		gone, err := s.launcher.Destroy(ctx, name, machine.Zone)
		if err != nil {
			slog.ErrorContext(ctx, "destroy build runner failed", "build", machine.BuildID, "runner", name, "zone", machine.Zone, "error", err)
			// A refused account cannot delete either. Those launches must not use up the slots.
			gone = refused
		}
		mayAppear := machine.LaunchedAt == nil && !refused && s.now().Sub(machine.CreatedAt) <= buildLaunchTimeout
		if !gone || mayAppear {
			return
		}
	}
	if err := s.store.BuildMachineDeleted(ctx, name, s.now()); err != nil {
		slog.ErrorContext(ctx, "record runner release failed", "runner", name, "error", err)
		return
	}
	s.scheduleBuilds()
}

// releaseMachines tries again to delete the machines that no build needs. There are never more of them than machines that may exist, so all are asked for at once, and a deletion that hangs holds up no other.
func (s *Server) releaseMachines(ctx context.Context) error {
	unneeded, err := s.store.UnneededBuildMachines(ctx)
	if err != nil {
		return err
	}
	var deletions sync.WaitGroup
	for _, machine := range unneeded {
		deletions.Go(func() {
			s.guard("release", func() { s.releaseMachine(ctx, machine.Name, false) })
		})
	}
	deletions.Wait()
	return nil
}

// sweepBuildMachines deletes the machines of this control plane that are not on record, or that appeared after they counted as gone. It sees only machines with the labels of its builds, so never those of on-demand runners or of another deployment.
func (s *Server) sweepBuildMachines(ctx context.Context) error {
	if s.launcher == nil {
		return nil
	}
	listed := s.now()
	machines, err := s.launcher.List(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "list build machines failed", "error", err)
	}
	failed := err
	for _, found := range machines {
		machine, err := s.store.BuildMachine(ctx, found.Name)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			slog.ErrorContext(ctx, "load build machine failed", "runner", found.Name, "error", err)
			continue
		}
		// The record is older than its machine. One in another zone is what an earlier try left there.
		known := err == nil && (machine.Zone == "" || machine.Zone == found.Zone)
		if known && (machine.DeletedAt == nil || !machine.DeletedAt.Before(listed)) {
			continue
		}
		slog.WarnContext(ctx, "deleting a build machine that nothing needs", "runner", found.Name, "zone", found.Zone)
		deleteCtx, cancel := context.WithTimeout(ctx, releaseTime)
		if _, err := s.launcher.Destroy(deleteCtx, found.Name, found.Zone); err != nil {
			slog.ErrorContext(ctx, "destroy build runner failed", "runner", found.Name, "zone", found.Zone, "error", err)
		}
		cancel()
	}
	return failed
}

// checkLaunch gives a build another machine when its own does not claim it.
func (s *Server) checkLaunch(ctx context.Context, build store.Build, now time.Time) {
	switch {
	case build.LaunchedAt == nil:
	case now.Sub(*build.LaunchedAt) > buildLaunchTimeout:
		s.relaunchBuild(ctx, build)
	case build.LaunchedAt.Before(s.started):
		// The previous process may have stopped before it asked for the machine. Its launch token is lost then. The first check comes a minute after the start, when a process that lost the lock of the database has surely stopped, so two processes never ask for a machine of the same build.
		machine, err := s.store.BuildMachine(ctx, build.RunnerID)
		if err == nil && machine.LaunchedAt == nil {
			s.requeueBuild(ctx, build, now, false)
			s.releaseLater(ctx, build.RunnerID)
		}
	}
}

// overdueBuild decides whether an open build must end, and how. started is when
// the control plane began to listen or its database came back, because its own downtime is not a runner's
// silence, and a build that ended in that time still has to report. A lost runner is charged: the build's code can stop it on purpose, and
// an operator can give credits back after a real fault. The time in the queue
// starts again after a pause, and with an approval.
func overdueBuild(b store.Build, pause store.BuildPause, started, now time.Time) (store.BuildStatus, string, bool) {
	switch {
	case b.Status == store.BuildQueued && pause.Reason == "" && now.Sub(b.QueuedSince()) > buildQueueTimeout && now.Sub(pause.ChangedAt) > buildQueueTimeout:
		return store.BuildError, "No build machine became free in time. This build was not charged.", true
	case b.Status == store.BuildRunning && b.ClaimedAt != nil && now.Sub(*b.ClaimedAt) > time.Duration(b.MaxMinutes)*time.Minute+buildGrace && now.Sub(started) > store.LostAfter+buildGrace:
		return store.BuildFailed, fmt.Sprintf("The build reached its limit of %d minutes.", b.MaxMinutes), true
	case b.Status == store.BuildRunning && b.LastSeenAt != nil && now.Sub(*b.LastSeenAt) > store.LostAfter && now.Sub(started) > store.LostAfter:
		return store.BuildFailed, "The build machine stopped responding. A build that uses all memory or stops its own runner can cause this. The time until its last contact was charged.", true
	}
	return "", "", false
}

// RunBuilds starts queued builds and looks after the open ones until the context ends. The checks begin after their first pause, when a new pod is reachable for the machines that lost the previous one.
func (s *Server) RunBuilds(ctx context.Context) {
	var loops sync.WaitGroup
	for _, p := range append(s.buildPasses(), pass{name: "exits", every: time.Minute, limit: 5 * time.Minute, run: s.MaintainExits}) {
		s.metrics.expect(p.name, s.now())
		loops.Go(func() { s.repeat(ctx, p) })
	}
	loops.Wait()
}

func (s *Server) buildPasses() []pass {
	return []pass{
		{name: "check", every: time.Minute, limit: 5 * time.Minute, run: s.checkBuilds},
		{name: "release", every: time.Minute, limit: 2 * releaseTime, run: s.releaseMachines},
		{name: "sweep", every: machineCheckTime, limit: 5 * time.Minute, run: s.sweepBuildMachines},
		{name: "schedule", every: scheduleInterval, limit: chooseTime, run: s.wakeScheduler, now: true},
		{name: "retention", every: time.Minute, limit: 5 * time.Minute, run: s.pruneBuilds},
	}
}

func (s *Server) wakeScheduler(context.Context) error {
	s.scheduleBuilds()
	return nil
}

// MaintainBuilds runs every pass of RunBuilds once and in order.
func (s *Server) MaintainBuilds(ctx context.Context) error {
	s.working.Add(1)
	defer s.working.Add(-1)
	var failed error
	for _, p := range s.buildPasses() {
		failed = errors.Join(failed, p.run(ctx))
	}
	return failed
}

// checkBuilds ends overdue builds and those of stopped workspaces, and replaces machines that did not start.
func (s *Server) checkBuilds(ctx context.Context) error {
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
	// What fails for one workspace leaves the builds of the others to their checks.
	var failed error
	workspaces := map[int64]store.Workspace{}
	for _, build := range open {
		workspace, known := workspaces[build.WorkspaceID]
		if !known {
			if workspace, err = s.store.WorkspaceByID(ctx, build.WorkspaceID); err != nil {
				if errors.Is(err, store.ErrNotFound) {
					s.endBuild(ctx, build.ID, store.BuildCancelled, workspaceDeleted)
				} else {
					failed = errors.Join(failed, err)
				}
				continue
			}
			workspaces[build.WorkspaceID] = workspace
		}
		if err := s.checkBuild(ctx, workspace, build, pause, started, now); err != nil {
			failed = errors.Join(failed, fmt.Errorf("build %d: %w", build.ID, err))
		}
	}
	s.watchBudget(ctx, now)
	return errors.Join(failed, s.endRevokedHostBuilds(ctx))
}

func (s *Server) checkBuild(ctx context.Context, workspace store.Workspace, build store.Build, pause store.BuildPause, started, now time.Time) error {
	if workspace.Suspended != "" {
		s.endBuild(ctx, build.ID, store.BuildCancelled, "Builds of this workspace were stopped.")
		return nil
	}
	if build.Status == store.BuildAwaitingApproval {
		if now.Sub(build.WaitsSince()) <= approvalTimeout {
			return nil
		}
		_, err := s.refuseBuild(ctx, build.ID, nobodyApproved)
		return err
	}
	held, err := s.holds(ctx, workspace, build)
	if err != nil {
		return err
	}
	status, reason, overdue := overdueBuild(build, queuePause(pause, workspace.SigningChangedAt, held), started, now)
	if overdue {
		wait, err := s.budgetWait(ctx, build)
		if err != nil {
			return err
		}
		if wait != "" {
			reason = "This build did not start in time, because " + wait + ". It was not charged."
		}
		s.endBuild(ctx, build.ID, status, reason)
	} else if build.Status == store.BuildLaunching {
		s.checkLaunch(ctx, build, now)
	}
	return nil
}

// pruneBuilds deletes packages and logs past their retention.
func (s *Server) pruneBuilds(ctx context.Context) error {
	now := s.now()
	expired, failed := s.store.ExpiredBuildArtifacts(ctx, now)
	for _, artifact := range expired {
		if err := s.deletePackage(ctx, artifact); err != nil {
			slog.ErrorContext(ctx, "delete expired package failed", "artifact", artifact.ID, "error", err)
		}
	}
	return errors.Join(failed, s.store.PruneAPIRequests(ctx, now), s.store.PruneBuildLogs(ctx, now))
}

func (s *Server) deletePackage(ctx context.Context, artifact store.BuildArtifact) error {
	ctx, cancel := context.WithTimeout(ctx, releaseTime)
	defer cancel()
	if err := s.packages.Delete(ctx, artifact.StorageKey); err != nil {
		return err
	}
	return s.store.DeleteBuildArtifact(ctx, artifact.ID)
}
