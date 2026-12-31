package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/gcp"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/launcher"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	// machineLaunchTime covers a try of every machine type in every zone, and machineTryTime one of them.
	machineLaunchTime = 15 * time.Minute
	machineTryTime    = 3 * time.Minute
	// machineOnlineTime is how long a runner may take from the start of its machine until it asks GitHub for a job.
	machineOnlineTime = 15 * time.Minute
	// machineCheckTime is how often one job or runner is compared with GitHub.
	machineCheckTime = 5 * time.Minute
	// machineGoneTime is how long after its own time limit a machine that nobody can delete counts as gone.
	machineGoneTime = 30 * time.Minute
	// runnerGoneTime is how long the control plane tries to remove a runner from GitHub, which removes offline ones itself after a day.
	runnerGoneTime = 24 * time.Hour
	// classJobTime is how long a job stays open when GitHub does not answer about it. GitHub ends queued jobs after a day.
	classJobTime = 25 * time.Hour
	// A new machine may be missing in a list of instances, and a deleted one still be there.
	machineListedTime   = 2 * time.Minute
	machineUnlistedTime = 10 * time.Minute
)

// Why a machine ended.
const (
	machineFinished    = "finished"
	machineNotNeeded   = "not_needed"
	machineNeverOnline = "never_online"
	machinePreempted   = "preempted"
	machineTimeLimit   = "time_limit"
	machineLost        = "lost"
	machineInterrupted = "interrupted"
	machineNoCapacity  = "no_capacity"
	machineLaunchError = "launch_failed"
	machineRefused     = "github_refused"
)

// machinePool is what the control plane knows about its machines only while it runs. The records are in the store. Builds use only backoff.
type machinePool struct {
	// mu lets one decision about jobs and machines run at a time. Nothing calls GitHub or Google Cloud under it.
	mu sync.Mutex
	// launching has the machines that a goroutine of this process creates.
	launching map[int64]bool
	backoff   map[string]retryDelay
	// checked says when a job or a machine was last compared with GitHub.
	checked  map[string]time.Time
	packages map[string]cachedPackage
}

// retryDelay grows with each failure, up to five minutes.
type retryDelay struct {
	failures int
	until    time.Time
}

func (d retryDelay) after(now time.Time) retryDelay {
	d.failures++
	d.until = now.Add(min(time.Minute<<min(d.failures-1, 3), 5*time.Minute))
	return d
}

type cachedPackage struct {
	githubclient.RunnerPackage
	until time.Time
}

func newMachinePool() *machinePool {
	return &machinePool{launching: map[int64]bool{}, backoff: map[string]retryDelay{}, checked: map[string]time.Time{}, packages: map[string]cachedPackage{}}
}

// due reports whether something was not checked lately, and notes that it is now.
func (p *machinePool) due(key string, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if now.Sub(p.checked[key]) < machineCheckTime {
		return false
	}
	p.checked[key] = now
	return true
}

func classKey(label string) string { return "class|" + label }

func repositoryKey(label, repository string) string { return "repository|" + label + "|" + repository }

// failed delays the next launch and returns until when. Launches that began together count as one failure.
func (p *machinePool) failed(key string, now time.Time) time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	state := p.backoff[key]
	if !now.Before(state.until) {
		state = state.after(now)
		p.backoff[key] = state
	}
	return state.until
}

// waiting reports whether the next launch is delayed.
func (p *machinePool) waiting(key string, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return now.Before(p.backoff[key].until)
}

// failures counts the launches that failed since the last one that worked.
func (p *machinePool) failures(key string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.backoff[key].failures
}

func (p *machinePool) worked(keys ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, key := range keys {
		delete(p.backoff, key)
	}
}

// jobClass returns the class of on-demand machines that a queued job asks for. When the job names a class but cannot have it, it returns the reason instead.
func (s *Server) jobClass(payload workflowJobEvent) (string, string) {
	class, ok := s.cfg.Runners.ClassOf(payload.WorkflowJob.Labels)
	if !ok {
		return "", ""
	}
	owner, _, _ := strings.Cut(payload.Repository.FullName, "/")
	if !s.cfg.Runners.Allows(owner) {
		return "", "account may not use machines of " + class.Label
	}
	if !class.Serves(payload.WorkflowJob.Labels) {
		return "", "machines of " + class.Label + " do not have all labels"
	}
	return class.Label, ""
}

// applyJobEvent changes the job and the machine that ran it together, so that no plan sees one of them without the other.
func (s *Server) applyJobEvent(ctx context.Context, payload workflowJobEvent) error {
	err := func() error {
		s.machines.mu.Lock()
		defer s.machines.mu.Unlock()
		s.updateMachineOfJob(ctx, payload)
		if err := s.storeUnknownJob(ctx, payload); err != nil {
			return err
		}
		if payload.Action == "completed" {
			return s.handleCompletedWebhook(ctx, payload)
		}
		return s.handleStartedWebhook(ctx, payload)
	}()
	if s.cfg.Runners.Enabled() {
		s.background(s.settleMachines)
	}
	return err
}

// storeUnknownJob adds a job whose queued event is lost or comes after this one. When that comes, the job already has its state and does not wait again.
func (s *Server) storeUnknownJob(ctx context.Context, payload workflowJobEvent) error {
	if payload.WorkflowJob.Conclusion == "skipped" {
		// It never waited for a runner.
		return nil
	}
	_, err := s.store.JobByGitHubID(ctx, payload.WorkflowJob.ID)
	if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	job, _, err := s.jobOf(ctx, payload)
	if err != nil || job == nil {
		return err
	}
	_, err = s.store.UpsertJob(ctx, *job, s.now())
	return err
}

// updateMachineOfJob follows the runner that GitHub gave the job to. That can be a runner that was made for another job, and the job can be one that the store does not know.
func (s *Server) updateMachineOfJob(ctx context.Context, payload workflowJobEvent) {
	if !s.cfg.Runners.Enabled() || payload.WorkflowJob.RunnerName == "" {
		return
	}
	machine, err := s.store.MachineByName(ctx, payload.WorkflowJob.RunnerName)
	if errors.Is(err, store.ErrNotFound) {
		return
	}
	if err != nil {
		slog.Error("load machine of job failed", "error", err)
		return
	}
	// Anyone can install the App and give a runner of their own any name.
	if machine.InstallationGitHubID != payload.Installation.ID || machine.RepositoryFullName != payload.Repository.FullName {
		return
	}
	if payload.Action == "completed" {
		s.endMachine(ctx, machine, machineFinished, func(m *store.Machine) { m.GitHubJobID = payload.WorkflowJob.ID })
		return
	}
	s.markMachineRunning(ctx, machine, payload.WorkflowJob.ID)
}

func (s *Server) markMachineRunning(ctx context.Context, machine store.Machine, githubJobID int64) {
	now := s.now()
	if _, err := s.store.UpdateMachine(ctx, machine.ID, func(m *store.Machine) bool {
		if m.State != store.MachineCreating && m.State != store.MachineWaiting {
			return false
		}
		m.State, m.StartedAt = store.MachineRunning, &now
		if githubJobID != 0 {
			m.GitHubJobID = githubJobID
		}
		return true
	}); err != nil {
		slog.Error("record running machine failed", "machine", machine.Name, "error", err)
	}
}

// endMachine records that nothing needs the machine any more. The first reason stays.
func (s *Server) endMachine(ctx context.Context, machine store.Machine, reason string, change func(*store.Machine)) store.Machine {
	now, ended := s.now(), false
	updated, err := s.store.UpdateMachine(ctx, machine.ID, func(m *store.Machine) bool {
		if m.State == store.MachineEnded {
			return false
		}
		ended = true
		m.State, m.Reason, m.EndedAt = store.MachineEnded, reason, &now
		if change != nil {
			change(m)
		}
		return true
	})
	if err != nil {
		slog.Error("record ended machine failed", "machine", machine.Name, "error", err)
		return machine
	}
	if ended {
		slog.Info("runner machine ended", "machine", machine.Name, "class", machine.Class, "reason", reason)
		s.auditMachine(ctx, updated, "machine_"+reason)
	}
	return updated
}

func (s *Server) auditMachine(ctx context.Context, machine store.Machine, action string) {
	if err := s.store.AddAudit(ctx, machine.UserID, action, "machine:"+machine.Name); err != nil {
		slog.Warn("audit machine failed", "error", err)
	}
}

// settleMachines removes what ended machines left and adjusts the number of machines to the queue.
func (s *Server) settleMachines() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	machines, err := s.store.OpenMachines(ctx)
	if err != nil {
		slog.Error("load runner machines failed", "error", err)
		return
	}
	for _, machine := range machines {
		// The regular pass retries what failed here.
		if machine.State == store.MachineEnded && machine.InstanceDeletedAt == nil {
			s.cleanMachine(ctx, machine)
		}
	}
	s.scheduleMachines(ctx)
}

type plannedMachine struct {
	machine store.Machine
	class   config.RunnerClass
}

func (s *Server) scheduleMachines(ctx context.Context) {
	// Machines that go make room for others, so there is a second plan after them.
	for range 2 {
		launch, retire, err := s.planMachines(ctx)
		if err != nil {
			slog.Error("plan runner machines failed", "error", err)
		}
		for _, planned := range launch {
			s.background(func() { s.launchMachine(planned.machine, planned.class) })
		}
		for _, machine := range retire {
			s.retireMachine(ctx, machine, machineNotNeeded)
		}
		if len(retire) == 0 {
			return
		}
	}
}

// planMachines compares the waiting jobs with the machines that have no job yet, for each repository and class. GitHub chooses which runner gets a job, so only the numbers count, never which machine was started for which job. It records the machines to launch before anything is created, and returns the ones that no job needs.
func (s *Server) planMachines(ctx context.Context) ([]plannedMachine, []store.Machine, error) {
	pool := s.machines
	pool.mu.Lock()
	defer pool.mu.Unlock()
	jobs, err := s.store.OpenClassJobs(ctx)
	if err != nil {
		return nil, nil, err
	}
	machines, err := s.store.OpenMachines(ctx)
	if err != nil {
		return nil, nil, err
	}
	now := s.now()
	type queue struct {
		repositoryID int64
		class        string
	}
	free, held, creating, total := map[queue][]store.Machine{}, map[string]int{}, map[string]int{}, 0
	for _, machine := range machines {
		if machine.InstanceDeletedAt == nil {
			held[machine.Class]++
			total++
		}
		if machine.State == store.MachineCreating {
			creating[machine.Class]++
		}
		if machine.State == store.MachineCreating || machine.State == store.MachineWaiting {
			key := queue{machine.RepositoryID, machine.Class}
			free[key] = append(free[key], machine)
		}
	}
	limits, allowed, launch := s.cfg.Runners, map[int64]bool{}, []plannedMachine{}
	for _, job := range jobs {
		if job.State != store.JobPending {
			continue
		}
		class, ok := limits.Class(job.RunnerClass)
		if !ok {
			continue
		}
		if _, known := allowed[job.RepositoryID]; !known {
			allowed[job.RepositoryID] = s.mayUseMachines(ctx, job)
		}
		if !allowed[job.RepositoryID] {
			continue
		}
		key := queue{job.RepositoryID, class.Label}
		if len(free[key]) > 0 {
			free[key] = free[key][1:]
			continue
		}
		classWait, repositoryWait := pool.backoff[classKey(class.Label)], pool.backoff[repositoryKey(class.Label, job.RepositoryFullName)]
		switch {
		case held[class.Label] >= class.MaxMachines, limits.MaxMachines > 0 && total >= limits.MaxMachines:
			continue
		case now.Before(classWait.until), now.Before(repositoryWait.until):
			continue
		// After failures, one machine shows whether there is room again.
		case classWait.failures > 0 && creating[class.Label] > 0:
			continue
		}
		machine, err := s.store.CreateMachine(ctx, store.Machine{
			Name: "labic-job-" + randomSuffix(8), Class: class.Label, UserID: job.UserID, RepositoryID: job.RepositoryID,
			InstallationGitHubID: job.InstallationGitHubID, Project: class.Project, CreatedAt: now,
		})
		if err != nil {
			return launch, nil, err
		}
		pool.launching[machine.ID] = true
		held[class.Label]++
		creating[class.Label]++
		total++
		launch = append(launch, plannedMachine{machine, class})
	}
	var retire []store.Machine
	for _, rest := range free {
		for _, machine := range rest {
			if machine.State == store.MachineWaiting {
				retire = append(retire, machine)
			}
		}
	}
	return launch, retire, nil
}

// mayUseMachines checks again what was true when the job came, because the operator, the owner or GitHub may have changed it since.
func (s *Server) mayUseMachines(ctx context.Context, job store.Job) bool {
	owner, _, _ := strings.Cut(job.RepositoryFullName, "/")
	if !s.cfg.Runners.Allows(owner) {
		return false
	}
	repo, _, installationID, err := s.store.RepositoryDispatch(ctx, job.RepositoryFullName)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			slog.Error("load repository for runner machine failed", "error", err)
		}
		return false
	}
	return repo.Active && installationID == job.InstallationGitHubID
}

func (s *Server) launchMachine(machine store.Machine, class config.RunnerClass) {
	ctx, cancel := context.WithTimeout(context.Background(), machineLaunchTime)
	defer cancel()
	defer s.settleMachines()
	// Also after a panic, which the process survives. The next check then retires the machine.
	defer func() {
		s.machines.mu.Lock()
		defer s.machines.mu.Unlock()
		delete(s.machines.launching, machine.ID)
	}()
	s.auditMachine(ctx, machine, "machine_created")
	reason, err := s.createMachine(ctx, &machine, class)
	if err != nil {
		slog.Error("launch runner machine failed", "machine", machine.Name, "class", class.Label, "repository", machine.RepositoryFullName, "reason", reason, "error", err)
		key := classKey(class.Label)
		if reason == machineRefused {
			key = repositoryKey(class.Label, machine.RepositoryFullName)
		}
		s.machines.failed(key, s.now())
		s.endMachine(ctx, machine, reason, nil)
	} else {
		s.machines.worked(classKey(class.Label), repositoryKey(class.Label, machine.RepositoryFullName))
	}
}

// createMachine registers the runner and creates the instance in the first zone and machine type that has room. It returns why there is none.
func (s *Server) createMachine(ctx context.Context, machine *store.Machine, class config.RunnerClass) (string, error) {
	owner, repo, _ := strings.Cut(machine.RepositoryFullName, "/")
	pack, err := s.runnerPackage(ctx, *machine, class)
	if err != nil {
		return machineRefused, err
	}
	runner, err := s.github.JITRunner(ctx, machine.InstallationGitHubID, owner, repo, machine.Name, class.RunnerLabels())
	if err != nil {
		return machineRefused, err
	}
	if *machine, err = s.store.UpdateMachine(ctx, machine.ID, func(m *store.Machine) bool { m.RunnerID = runner.ID; return true }); err != nil {
		return machineLaunchError, err
	}
	places := []launcher.Place{}
	for _, zone := range class.Zones {
		for _, machineType := range class.MachineTypes {
			places = append(places, launcher.Place{Zone: zone, MachineType: machineType})
		}
	}
	err = launcher.FirstPlace(places, func(at launcher.Place) error {
		expires := s.now().Add(launcher.RunnerLifetime(class))
		if *machine, err = s.store.UpdateMachine(ctx, machine.ID, func(m *store.Machine) bool {
			m.Zone, m.MachineType, m.ExpiresAt = at.Zone, at.MachineType, &expires
			return true
		}); err != nil {
			return err
		}
		err := s.tryMachine(ctx, class, launcher.RunnerRequest{
			Name: machine.Name, Zone: at.Zone, MachineType: at.MachineType, JITConfig: runner.Config,
			PackageURL: pack.URL, PackageSHA256: pack.SHA256, Deployment: s.cfg.Runners.Deployment,
		})
		if launcher.Refused(err) {
			slog.Warn("runner machine has no place", "machine", machine.Name, "zone", at.Zone, "type", at.MachineType, "error", err)
		}
		return err
	})
	switch {
	case err == nil:
		return "", s.recordLaunch(ctx, machine)
	case errors.Is(err, gcp.ErrCapacity), errors.Is(err, gcp.ErrQuota):
		return machineNoCapacity, err
	}
	return machineLaunchError, err
}

func (s *Server) tryMachine(ctx context.Context, class config.RunnerClass, req launcher.RunnerRequest) error {
	ctx, cancel := context.WithTimeout(ctx, machineTryTime)
	defer cancel()
	return launcher.LaunchRunner(ctx, s.gcp, class, req)
}

func (s *Server) recordLaunch(ctx context.Context, machine *store.Machine) error {
	now := s.now()
	updated, err := s.store.UpdateMachine(ctx, machine.ID, func(m *store.Machine) bool {
		m.LaunchedAt = &now
		// The runner can have its job before Compute Engine reports that the machine is there.
		if m.State == store.MachineCreating {
			m.State = store.MachineWaiting
		}
		return true
	})
	if err != nil {
		return err
	}
	*machine = updated
	return nil
}

// runnerPackage returns the runner program that GitHub offers now, for images without one.
func (s *Server) runnerPackage(ctx context.Context, machine store.Machine, class config.RunnerClass) (githubclient.RunnerPackage, error) {
	pool, key, now := s.machines, class.OS+"/"+class.Arch, s.now()
	pool.mu.Lock()
	cached := pool.packages[key]
	pool.mu.Unlock()
	if now.Before(cached.until) {
		return cached.RunnerPackage, nil
	}
	owner, repo, _ := strings.Cut(machine.RepositoryFullName, "/")
	pack, err := s.github.RunnerPackage(ctx, machine.InstallationGitHubID, owner, repo, class.OS, class.Arch)
	if err != nil {
		return githubclient.RunnerPackage{}, err
	}
	pool.mu.Lock()
	pool.packages[key] = cachedPackage{pack, now.Add(time.Hour)}
	pool.mu.Unlock()
	return pack, nil
}

// retireMachine ends a machine whose runner has no job. The registration goes first: GitHub refuses when the runner has just got a job, and then the machine must stay.
func (s *Server) retireMachine(ctx context.Context, machine store.Machine, reason string) {
	err := s.removeRunner(ctx, machine)
	if errors.Is(err, githubclient.ErrRunnerBusy) {
		s.markMachineRunning(ctx, machine, 0)
		return
	}
	if err != nil {
		slog.Warn("remove runner of machine failed", "machine", machine.Name, "error", err)
		return
	}
	now := s.now()
	s.cleanMachine(ctx, s.endMachine(ctx, machine, reason, func(m *store.Machine) { m.RunnerRemovedAt = &now }))
}

func (s *Server) removeRunner(ctx context.Context, machine store.Machine) error {
	owner, repo, _ := strings.Cut(machine.RepositoryFullName, "/")
	if machine.RunnerID == 0 {
		// The answer to the registration may have been lost.
		return s.github.RemoveRunner(ctx, machine.InstallationGitHubID, owner, repo, machine.Name)
	}
	return s.github.RemoveRunnerID(ctx, machine.InstallationGitHubID, owner, repo, machine.RunnerID)
}

// cleanMachine deletes the instance and the runner of an ended machine. What fails is retried in the next pass.
func (s *Server) cleanMachine(ctx context.Context, machine store.Machine) {
	if machine.State != store.MachineEnded {
		return
	}
	now := s.now()
	instanceGone, runnerGone := machine.InstanceDeletedAt != nil, machine.RunnerRemovedAt != nil
	if !instanceGone {
		err := s.deleteMachineInstance(ctx, machine)
		instanceGone = err == nil
		if err != nil {
			slog.Error("delete runner machine failed", "machine", machine.Name, "project", machine.Project, "zone", machine.Zone, "error", err)
			// Compute Engine deletes the machine by itself, so it must not hold a slot forever.
			instanceGone = now.After(machine.ExpiresAt.Add(machineGoneTime))
		}
	}
	if !runnerGone {
		err := s.removeRunner(ctx, machine)
		runnerGone = err == nil
		if err != nil {
			slog.Warn("remove runner of machine failed", "machine", machine.Name, "error", err)
			runnerGone = machine.EndedAt != nil && now.After(machine.EndedAt.Add(runnerGoneTime))
		}
	}
	if _, err := s.store.UpdateMachine(ctx, machine.ID, func(m *store.Machine) bool {
		if instanceGone && m.InstanceDeletedAt == nil {
			m.InstanceDeletedAt = &now
		}
		if runnerGone && m.RunnerRemovedAt == nil {
			m.RunnerRemovedAt = &now
		}
		return true
	}); err != nil {
		slog.Error("record deleted machine failed", "machine", machine.Name, "error", err)
	}
}

func (s *Server) deleteMachineInstance(ctx context.Context, machine store.Machine) error {
	if machine.ExpiresAt == nil {
		// Nothing asked for an instance yet.
		return nil
	}
	credentials, err := s.projectCredentials(machine.Class, machine.Project)
	if err != nil {
		return err
	}
	return s.gcp.DeleteInstance(ctx, credentials, machine.Project, machine.Zone, machine.Name)
}

// projectCredentials returns the credentials of the class, or of another class in the project after the operator removed or moved the class.
func (s *Server) projectCredentials(label, project string) ([]byte, error) {
	if class, ok := s.cfg.Runners.Class(label); ok && class.Project == project {
		return class.Credentials, nil
	}
	for _, class := range s.cfg.Runners.Classes {
		if class.Project == project {
			return class.Credentials, nil
		}
	}
	return nil, fmt.Errorf("no class has the project %s", project)
}

// RunMachines keeps on-demand machines in step with GitHub and Google Cloud until the context ends.
func (s *Server) RunMachines(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		passCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		s.MaintainMachines(passCtx)
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// MaintainMachines corrects what webhooks and earlier passes missed, also after a restart.
func (s *Server) MaintainMachines(ctx context.Context) {
	s.checkClassJobs(ctx)
	s.compareInstances(ctx)
	machines, err := s.store.OpenMachines(ctx)
	if err != nil {
		slog.Error("load runner machines failed", "error", err)
		return
	}
	for _, machine := range machines {
		s.checkMachine(ctx, machine)
	}
	s.forgetChecks()
	s.scheduleMachines(ctx)
}

func (s *Server) forgetChecks() {
	s.machines.mu.Lock()
	defer s.machines.mu.Unlock()
	for key, at := range s.machines.checked {
		if s.now().Sub(at) > 2*machineCheckTime {
			delete(s.machines.checked, key)
		}
	}
}

// checkClassJobs asks GitHub about open jobs that had no event for a while, because a missed event would hold a machine, or start one for nobody.
func (s *Server) checkClassJobs(ctx context.Context) {
	jobs, err := s.store.OpenClassJobs(ctx)
	if err != nil {
		slog.Error("load jobs of runner machines failed", "error", err)
		return
	}
	for _, job := range jobs {
		now := s.now()
		if now.Sub(job.UpdatedAt) < machineCheckTime || !s.machines.due(fmt.Sprintf("job|%d", job.ID), now) {
			continue
		}
		owner, repo, _ := strings.Cut(job.RepositoryFullName, "/")
		found, err := s.github.WorkflowJob(ctx, job.InstallationGitHubID, owner, repo, job.GitHubJobID)
		if errors.Is(err, githubclient.ErrGone) || err != nil && now.Sub(job.CreatedAt) > classJobTime && now.Sub(job.UpdatedAt) > s.classTime(job.RunnerClass) {
			s.finishStaleJob(ctx, job, now)
			continue
		}
		if err != nil {
			slog.Warn("check job with github failed", "job", job.ID, "error", err)
			continue
		}
		var event workflowJobEvent
		if !event.become(found) || event.Action == "in_progress" && job.State == store.JobRunning {
			continue
		}
		event.WorkflowJob.ID, event.Repository.FullName, event.Installation.ID = job.GitHubJobID, job.RepositoryFullName, job.InstallationGitHubID
		if err := s.applyJobEvent(ctx, event); err != nil {
			slog.Error("apply job from github failed", "job", job.ID, "error", err)
		}
	}
}

// classTime is the longest that a machine of the class lives.
func (s *Server) classTime(label string) time.Duration {
	class, _ := s.cfg.Runners.Class(label)
	return launcher.RunnerLifetime(class)
}

// compareInstances looks at all instances with the labels of this control plane. It deletes the ones without a record, and ends the machines whose instance stopped or is gone. It never sees an instance without the labels.
func (s *Server) compareInstances(ctx context.Context) {
	type place struct{ project, zone string }
	places := map[place]bool{}
	for _, class := range s.cfg.Runners.Classes {
		for _, zone := range class.Zones {
			places[place{class.Project, zone}] = true
		}
	}
	open, err := s.store.OpenMachines(ctx)
	if err != nil {
		slog.Error("load runner machines failed", "error", err)
		return
	}
	for _, machine := range open {
		if machine.ExpiresAt != nil {
			places[place{machine.Project, machine.Zone}] = true
		}
	}
	started, listed := s.now(), map[place]map[string]bool{}
	for at := range places {
		credentials, err := s.projectCredentials("", at.project)
		if err != nil {
			// The operator removed the project, and the machine's own time limit ends it.
			continue
		}
		instances, err := s.gcp.ListInstances(ctx, credentials, at.project, at.zone, launcher.RunnerLabels(s.cfg.Runners.Deployment))
		if err != nil {
			slog.Error("list runner machines failed", "project", at.project, "zone", at.zone, "error", err)
			continue
		}
		listed[at] = map[string]bool{}
		for _, instance := range instances {
			listed[at][instance.Name] = true
			// The record is older than its instance, so an instance without one now never had one or lost it.
			machine, err := s.store.MachineByName(ctx, instance.Name)
			switch {
			case errors.Is(err, store.ErrNotFound) || err == nil && machine.InstanceDeletedAt != nil && started.Sub(*machine.InstanceDeletedAt) > machineUnlistedTime:
				slog.Warn("deleting a runner machine that nothing needs", "machine", instance.Name, "project", at.project, "zone", at.zone)
				if err := s.gcp.DeleteInstance(ctx, credentials, at.project, at.zone, instance.Name); err != nil {
					slog.Error("delete runner machine failed", "machine", instance.Name, "project", at.project, "zone", at.zone, "error", err)
				}
			case err != nil:
				slog.Error("load machine of instance failed", "machine", instance.Name, "error", err)
			case instanceStopped(instance.Status):
				s.loseMachine(ctx, machine)
			}
		}
	}
	for _, machine := range open {
		names, ok := listed[place{machine.Project, machine.Zone}]
		if ok && !names[machine.Name] && machine.LaunchedAt != nil && started.Sub(*machine.LaunchedAt) > machineListedTime {
			s.loseMachine(ctx, machine)
		}
	}
}

func instanceStopped(status string) bool {
	switch status {
	case "PROVISIONING", "STAGING", "PENDING", "RUNNING", "REPAIRING":
		return false
	}
	return true
}

// loseMachine ends a machine whose instance stopped without the control plane.
func (s *Server) loseMachine(ctx context.Context, machine store.Machine) {
	// The read is newer than the list, in which a machine that ended normally may still be missing or stopping.
	machine, err := s.store.MachineByName(ctx, machine.Name)
	if err != nil || machine.State == store.MachineEnded {
		return
	}
	reason := machineLost
	if machine.ExpiresAt != nil && !s.now().Before(machine.ExpiresAt.Add(-time.Minute)) {
		reason = machineTimeLimit
	}
	if credentials, err := s.projectCredentials(machine.Class, machine.Project); err == nil {
		preempted, err := s.gcp.Preempted(ctx, credentials, machine.Project, machine.Zone, machine.Name)
		if err != nil {
			slog.Warn("check preemption failed", "machine", machine.Name, "error", err)
		}
		if preempted {
			reason = machinePreempted
		}
	}
	s.cleanMachine(ctx, s.endMachine(ctx, machine, reason, nil))
}

func (s *Server) checkMachine(ctx context.Context, machine store.Machine) {
	now := s.now()
	if machine.State == store.MachineCreating {
		s.machines.mu.Lock()
		launching := s.machines.launching[machine.ID]
		s.machines.mu.Unlock()
		if launching {
			return
		}
		// A launch records its result before it stops being one, so this read is final.
		machine, err := s.store.MachineByName(ctx, machine.Name)
		if err == nil && machine.State == store.MachineCreating {
			s.retireMachine(ctx, machine, machineInterrupted)
		}
		return
	}
	if machine.State == store.MachineEnded {
		s.cleanMachine(ctx, machine)
		return
	}
	if machine.ExpiresAt != nil && now.After(machine.ExpiresAt.Add(machineCheckTime)) {
		s.cleanMachine(ctx, s.endMachine(ctx, machine, machineTimeLimit, nil))
		return
	}
	if !s.machines.due("machine|"+machine.Name, now) {
		return
	}
	owner, repo, _ := strings.Cut(machine.RepositoryFullName, "/")
	status, err := s.github.RunnerStatus(ctx, machine.InstallationGitHubID, owner, repo, machine.RunnerID)
	switch {
	case errors.Is(err, githubclient.ErrGone):
		// GitHub removes the runner after its one job.
		s.cleanMachine(ctx, s.endMachine(ctx, machine, machineFinished, func(m *store.Machine) { m.RunnerRemovedAt = &now }))
	case err != nil:
		slog.Warn("check runner with github failed", "machine", machine.Name, "error", err)
	case status.Busy:
		s.markMachineRunning(ctx, machine, 0)
	case machine.State == store.MachineWaiting && !status.Online && now.Sub(*cmp.Or(machine.LaunchedAt, &machine.CreatedAt)) > machineOnlineTime:
		slog.Error("a runner did not come online", "machine", machine.Name, "class", machine.Class)
		s.machines.failed(classKey(machine.Class), now)
		s.retireMachine(ctx, machine, machineNeverOnline)
	}
}
