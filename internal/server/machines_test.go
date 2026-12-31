package server

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http/cookiejar"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/gcp"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

type fakeRunner struct {
	id     int64
	name   string
	labels []string
	githubclient.RunnerStatus
}

// fakeRunners is GitHub's side of on-demand runners.
type fakeRunners struct {
	runnerMu sync.Mutex
	runners  map[int64]*fakeRunner
	lastID   int64
	// repositories holds the repository of every registration.
	repositories []string
	jitErr       error
	jobs         map[int64]githubclient.WorkflowJob
	jobErr       error
	jobChecks    int
}

func (f *fakeRunners) JITRunner(_ context.Context, installationID int64, owner, repo, name string, labels []string) (githubclient.JITRunner, error) {
	f.runnerMu.Lock()
	defer f.runnerMu.Unlock()
	f.repositories = append(f.repositories, fmt.Sprintf("%d:%s/%s", installationID, owner, repo))
	if f.jitErr != nil {
		return githubclient.JITRunner{}, f.jitErr
	}
	if f.runners == nil {
		f.runners = map[int64]*fakeRunner{}
	}
	f.lastID++
	f.runners[f.lastID] = &fakeRunner{id: f.lastID, name: name, labels: labels}
	return githubclient.JITRunner{ID: f.lastID, Config: "jit" + name}, nil
}

func (f *fakeRunners) RunnerPackage(context.Context, int64, string, string, string, string) (githubclient.RunnerPackage, error) {
	return githubclient.RunnerPackage{URL: "https://github.test/runner.tar.gz", SHA256: strings.Repeat("ab", 32)}, nil
}

func (f *fakeRunners) RunnerStatus(_ context.Context, _ int64, _, _ string, id int64) (githubclient.RunnerStatus, error) {
	f.runnerMu.Lock()
	defer f.runnerMu.Unlock()
	if runner, ok := f.runners[id]; ok {
		return runner.RunnerStatus, nil
	}
	return githubclient.RunnerStatus{}, githubclient.ErrGone
}

func (f *fakeRunners) RemoveRunnerID(_ context.Context, _ int64, _, _ string, id int64) error {
	f.runnerMu.Lock()
	defer f.runnerMu.Unlock()
	if runner, ok := f.runners[id]; ok && runner.Busy {
		return githubclient.ErrRunnerBusy
	}
	delete(f.runners, id)
	return nil
}

func (f *fakeRunners) WorkflowJob(_ context.Context, _ int64, _, _ string, id int64) (githubclient.WorkflowJob, error) {
	f.runnerMu.Lock()
	defer f.runnerMu.Unlock()
	f.jobChecks++
	if f.jobErr != nil {
		return githubclient.WorkflowJob{}, f.jobErr
	}
	job, ok := f.jobs[id]
	if !ok {
		return githubclient.WorkflowJob{}, githubclient.ErrGone
	}
	return job, nil
}

func (f *fakeRunners) runner(name string) *fakeRunner {
	f.runnerMu.Lock()
	defer f.runnerMu.Unlock()
	for _, runner := range f.runners {
		if runner.name == name {
			return runner
		}
	}
	return nil
}

func (f *fakeRunners) count() int {
	f.runnerMu.Lock()
	defer f.runnerMu.Unlock()
	return len(f.runners)
}

type fakeInstance struct {
	gcp.Spec
	status string
}

// fakeCompute is a Compute Engine that keeps its instances.
type fakeCompute struct {
	gcp.Client
	mu        sync.Mutex
	instances map[string]*fakeInstance
	most      int
	// tries are the zones and machine types of all requests, and refuse the errors for some of them.
	tries     []string
	refuse    map[string]error
	created   func(name string)
	deleteErr error
	// keep accepts deletions without doing them.
	keep      bool
	preempted map[string]bool
}

func (f *fakeCompute) CreateInstance(_ context.Context, credentials []byte, spec gcp.Spec) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if string(credentials) != "key of "+spec.Project {
		return "", errors.New("wrong credentials")
	}
	place := spec.Zone + "/" + spec.MachineType
	f.tries = append(f.tries, place)
	if err := f.refuse[place]; err != nil {
		return "", err
	}
	if f.instances[spec.Name] != nil {
		return "", errors.New("the name is taken")
	}
	f.instances[spec.Name] = &fakeInstance{spec, "RUNNING"}
	f.most = max(f.most, len(f.instances))
	return spec.Name, nil
}

func (f *fakeCompute) WaitOperation(_ context.Context, _ []byte, _, _, name string) error {
	if f.created != nil {
		f.created(name)
	}
	return nil
}

func (f *fakeCompute) ListInstances(_ context.Context, _ []byte, project, zone string, labels map[string]string) ([]gcp.Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []gcp.Instance
	for name, instance := range f.instances {
		match := instance.Project == project && instance.Zone == zone
		for key, value := range labels {
			match = match && instance.Labels[key] == value
		}
		if match {
			out = append(out, gcp.Instance{Name: name, Status: instance.status, Labels: instance.Labels})
		}
	}
	return out, nil
}

func (f *fakeCompute) DeleteInstance(_ context.Context, _ []byte, project, zone, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteErr != nil {
		return f.deleteErr
	}
	if instance := f.instances[name]; instance != nil && instance.Project == project && instance.Zone == zone && !f.keep {
		delete(f.instances, name)
	}
	return nil
}

func (f *fakeCompute) GetInstanceStatus(_ context.Context, _ []byte, project, zone, name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteErr != nil {
		return "", f.deleteErr
	}
	if instance := f.instances[name]; instance != nil && instance.Project == project && instance.Zone == zone {
		return instance.status, nil
	}
	return "NOT_FOUND", nil
}

func (f *fakeCompute) Preempted(_ context.Context, _ []byte, _, _, name string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.preempted[name], nil
}

func (f *fakeCompute) names() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Sorted(maps.Keys(f.instances))
}

type machineHarness struct {
	*harness
	compute  *fakeCompute
	clock    time.Time
	delivery int
}

// newMachineHarness has a user with the repository acme/one, whose account may use the classes labic-linux and labic-windows.
func newMachineHarness(t *testing.T, edit func(*config.Runners)) *machineHarness {
	t.Helper()
	class := config.RunnerClass{
		Label: "labic-linux", OS: "linux", Arch: "x64", Project: "p1", Credentials: []byte("key of p1"), Zones: []string{"a", "b"}, MachineTypes: []string{"c3d", "n2"},
		Image: "projects/images/global/images/ci", DiskGB: 100, Spot: true, Network: "runners", Subnet: "runners", MaxMinutes: 60, MaxMachines: 5,
	}
	windows := class
	windows.Label, windows.OS, windows.Project, windows.Credentials = "labic-windows", "windows", "p2", []byte("key of p2")
	runners := config.Runners{Deployment: "test", Accounts: []string{"acme"}, Classes: []config.RunnerClass{class, windows}}
	if edit != nil {
		edit(&runners)
	}
	h := &machineHarness{
		harness: newHarness(t, func(cfg *config.Config, gh *fakeGitHub) {
			singleUser(t, gh)
			gh.repos["alice-token"][10] = append(gh.repos["alice-token"][10], githubclient.Repo{ID: 102, FullName: "acme/two"})
			cfg.Runners = runners
		}),
		compute: &fakeCompute{instances: map[string]*fakeInstance{}, refuse: map[string]error{}, preempted: map[string]bool{}},
		clock:   time.Now(),
	}
	h.login(t, "alice-code")
	h.connect(t, "10")
	h.attach(h.app)
	return h
}

func (h *machineHarness) attach(app *Server) {
	h.app = app
	app.gcp = h.compute
	app.now = func() time.Time { return h.clock }
	app.background = func(work func()) { work() }
}

func (h *machineHarness) event(t *testing.T, action string, job int64, labels []string, conclusion, runner string, edit ...func(map[string]any)) {
	t.Helper()
	payload := webhookJob(action, job, labels, conclusion, runner)
	for _, change := range edit {
		change(payload)
	}
	h.delivery++
	if resp, body := h.postWebhook(t, "workflow_job", fmt.Sprintf("machine-%d", h.delivery), payload); resp.StatusCode != 202 {
		t.Fatalf("webhook = %d %s", resp.StatusCode, body)
	}
}

func inRepository(name string, installation int64) func(map[string]any) {
	return func(payload map[string]any) {
		payload["repository"] = map[string]any{"full_name": name}
		payload["installation"] = map[string]any{"id": installation}
	}
}

func (h *machineHarness) queue(t *testing.T, job int64, edit ...func(map[string]any)) {
	t.Helper()
	h.event(t, "queued", job, []string{"labic-linux"}, "", "", edit...)
}

func (h *machineHarness) pass() { h.app.MaintainMachines(context.Background()) }

// recent returns the user's machines, the oldest first.
func (h *machineHarness) recent(t *testing.T) []store.Machine {
	t.Helper()
	machines, err := h.store.MachinesByUser(context.Background(), 1, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(machines)
	return machines
}

func (h *machineHarness) expect(t *testing.T, what string, instances int) {
	t.Helper()
	if names := h.compute.names(); len(names) != instances {
		t.Fatalf("%s: %d instances instead of %d: %v", what, len(names), instances, names)
	}
}

// expectClean checks that nothing is left on Google Cloud, on GitHub or open in the store.
func (h *machineHarness) expectClean(t *testing.T, what string) {
	t.Helper()
	h.expect(t, what, 0)
	if runners := h.github.count(); runners != 0 {
		t.Fatalf("%s: %d runners are still registered", what, runners)
	}
	if open, _ := h.store.OpenMachines(context.Background()); len(open) != 0 {
		t.Fatalf("%s: open machines = %+v", what, open)
	}
}

func TestQueuedJobGetsOneMachine(t *testing.T) {
	for name, labels := range map[string][]string{"label alone": {"labic-linux"}, "with self-hosted": {"self-hosted", "Linux", "X64", "Labic-Linux"}} {
		t.Run(name, func(t *testing.T) {
			h := newMachineHarness(t, nil)
			h.event(t, "queued", 501, labels, "", "")
			// GitHub may deliver an event again.
			h.event(t, "queued", 501, labels, "", "")
			h.pass()
			h.expect(t, "one queued job", 1)
			machine := h.recent(t)[0]
			spec := h.compute.instances[machine.Name].Spec
			if machine.State != store.MachineWaiting || machine.Zone != "a" || machine.MachineType != "c3d" || !spec.Spot || spec.MaxRunSeconds != 75*60 || spec.Labels["labic-deployment"] != "test" {
				t.Fatalf("machine = %+v, spec = %+v", machine, spec)
			}
			if !strings.Contains(spec.Metadata["startup-script"], "jit"+machine.Name) {
				t.Fatal("the machine does not have the configuration of its runner")
			}
			runner := h.github.runner(machine.Name)
			if runner == nil || !slices.Equal(runner.labels, []string{"self-hosted", "linux", "x64", "labic-linux"}) || !slices.Equal(h.github.repositories, []string{"10:acme/one"}) {
				t.Fatalf("runner = %+v in %v", runner, h.github.repositories)
			}

			h.event(t, "in_progress", 501, labels, "", machine.Name)
			if machine = h.recent(t)[0]; machine.State != store.MachineRunning || machine.GitHubJobID != 501 {
				t.Fatalf("running machine = %+v", machine)
			}
			h.expect(t, "a running job", 1)
			h.event(t, "completed", 501, labels, "success", machine.Name)
			h.expectClean(t, "a completed job")
			if machine = h.recent(t)[0]; machine.Reason != machineFinished {
				t.Fatalf("ended machine = %+v", machine)
			}
		})
	}
}

func TestOnlyListedAccountsGetMachines(t *testing.T) {
	stranger := func(r *config.Runners) { r.Accounts = []string{"someone-else"} }
	nobody := func(r *config.Runners) { r.Accounts = nil }
	for name, edit := range map[string]func(*config.Runners){"other account": stranger, "nobody": nobody} {
		t.Run(name, func(t *testing.T) {
			h := newMachineHarness(t, edit)
			h.queue(t, 501)
			h.event(t, "queued", 502, []string{"self-hosted", "labic-linux"}, "", "")
			h.pass()
			if len(h.compute.tries) != 0 || len(h.github.repositories) != 0 || len(h.recent(t)) != 0 {
				t.Fatalf("tries = %v, registrations = %v", h.compute.tries, h.github.repositories)
			}
			ignored, _ := h.store.IgnoredJobsByUser(context.Background(), 1, 10)
			if len(ignored) != 1 || !strings.Contains(ignored[0].Reason, "may not use") {
				t.Fatalf("ignored = %+v", ignored)
			}
			// The job with self-hosted waits for an agent, as before.
			if job, err := h.store.JobByGitHubID(context.Background(), 502); err != nil || job.RunnerClass != "" || job.State != store.JobPending {
				t.Fatalf("self-hosted job = %+v, %v", job, err)
			}
		})
	}
	t.Run("removed after the job came", func(t *testing.T) {
		h := newMachineHarness(t, func(r *config.Runners) { r.MaxMachines = 1 })
		h.queue(t, 501)
		h.queue(t, 502)
		h.app.cfg.Runners.Accounts = nil
		h.event(t, "in_progress", 501, nil, "", h.recent(t)[0].Name)
		h.event(t, "completed", 501, nil, "success", h.recent(t)[0].Name)
		h.pass()
		if h.expectClean(t, "after the removal"); len(h.compute.tries) != 1 {
			t.Fatalf("tries = %v", h.compute.tries)
		}
	})
}

func TestMachinesNeedAConnectedActiveRepository(t *testing.T) {
	h := newMachineHarness(t, nil)
	h.queue(t, 501, inRepository("acme/unknown", 10))
	h.queue(t, 502, inRepository("acme/one", 99))
	if _, err := h.store.SetRepositoryActive(context.Background(), 1, 102, false); err != nil {
		t.Fatal(err)
	}
	h.queue(t, 503, inRepository("acme/two", 10))
	h.pass()
	if len(h.compute.tries) != 0 {
		t.Fatalf("tries = %v", h.compute.tries)
	}
}

func TestOtherLabelsGetNoMachine(t *testing.T) {
	h := newMachineHarness(t, nil)
	h.event(t, "queued", 501, []string{"ubuntu-latest"}, "", "")
	h.event(t, "queued", 502, []string{"self-hosted", "linux", "x64"}, "", "")
	h.event(t, "queued", 503, []string{"labic-linux", "gpu"}, "", "")
	h.pass()
	if len(h.compute.tries) != 0 {
		t.Fatalf("tries = %v", h.compute.tries)
	}
	if jobs, _ := h.store.JobsByUser(context.Background(), 1, 10); len(jobs) != 1 || jobs[0].GitHubJobID != 502 {
		t.Fatalf("jobs = %+v", jobs)
	}
	if ignored, _ := h.store.IgnoredJobsByUser(context.Background(), 1, 10); len(ignored) != 1 || ignored[0].GitHubJobID != 503 {
		t.Fatalf("ignored = %+v", ignored)
	}
}

func TestAgentsDoNotGetClassJobs(t *testing.T) {
	h := newMachineHarness(t, func(r *config.Runners) { r.MaxMachines = 1 })
	h.queue(t, 501)
	h.event(t, "queued", 502, []string{"self-hosted", "labic-linux"}, "", "")
	enrollment := h.enrollPoolAgent(t, []string{"labic-linux"}, 4)
	conn, _, err := h.dialAgent(t, enrollment.AgentToken)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	h.app.scheduleUserJobs(1)
	h.app.jobMu.Lock()
	defer h.app.jobMu.Unlock()
	for _, pools := range h.app.allocations {
		for key, count := range pools {
			if count > 0 {
				t.Fatalf("an agent runs %s", key)
			}
		}
	}
}

func TestGitHubGivesJobsToOtherRunners(t *testing.T) {
	h := newMachineHarness(t, nil)
	h.queue(t, 501)
	h.queue(t, 502)
	h.expect(t, "two jobs", 2)
	first, second := h.recent(t)[0], h.recent(t)[1]

	// The machine that was started for the first job runs the second one.
	h.event(t, "in_progress", 502, nil, "", first.Name)
	h.expect(t, "swapped jobs", 2)
	h.event(t, "completed", 502, nil, "success", first.Name)
	if names := h.compute.names(); !slices.Equal(names, []string{second.Name}) {
		t.Fatalf("after the second job: %v", names)
	}
	// A job that names only the general labels takes the other runner, so the first job needs a new machine.
	h.event(t, "queued", 600, []string{"self-hosted", "linux"}, "", "")
	h.event(t, "in_progress", 600, nil, "", second.Name)
	h.expect(t, "a runner that another job took", 2)
	h.event(t, "completed", 600, nil, "failure", second.Name)
	third := h.recent(t)[2]
	h.event(t, "in_progress", 501, nil, "", third.Name)
	h.event(t, "completed", 501, nil, "success", third.Name)
	h.expectClean(t, "all jobs done")
	if made := len(h.recent(t)); made != 3 {
		t.Fatalf("%d machines for three jobs", made)
	}

	// The same for a job that the control plane never heard of.
	h.queue(t, 503)
	h.event(t, "in_progress", 999, nil, "", h.recent(t)[3].Name)
	h.expect(t, "a runner that an unknown job took", 2)
	h.event(t, "completed", 999, nil, "success", h.recent(t)[3].Name)
	h.expect(t, "an unknown job done", 1)
}

func TestCancelledJobReleasesItsMachine(t *testing.T) {
	h := newMachineHarness(t, nil)
	h.queue(t, 501)
	h.queue(t, 502)
	h.event(t, "completed", 501, nil, "cancelled", "")
	h.expect(t, "one of two jobs cancelled", 1)
	// The remaining runner gets the other job at the moment of the cancellation, before its event arrives.
	runner := h.github.runner(h.compute.names()[0])
	runner.Busy = true
	h.event(t, "completed", 502, nil, "cancelled", "")
	h.expect(t, "a busy runner", 1)
	runner.Busy = false
	h.event(t, "completed", 777, nil, "success", runner.name)
	h.expectClean(t, "everything done")
	if reason := h.recent(t)[0].Reason + h.recent(t)[1].Reason; !strings.Contains(reason, machineNotNeeded) {
		t.Fatalf("reasons = %s", reason)
	}
}

func TestMachineLimits(t *testing.T) {
	windows := []string{"labic-windows"}
	h := newMachineHarness(t, func(r *config.Runners) {
		r.MaxMachines, r.Classes[0].MaxMachines = 3, 2
	})
	for id := int64(501); id <= 504; id++ {
		h.queue(t, id)
	}
	h.expect(t, "the limit of the class", 2)
	h.event(t, "queued", 601, windows, "", "")
	h.event(t, "queued", 602, windows, "", "")
	h.expect(t, "the limit of all classes", 3)
	if h.compute.instances[h.recent(t)[2].Name].Project != "p2" {
		t.Fatal("the third machine is not for windows")
	}
	// A finished job makes room for the next one, but an instance that is still there does not.
	first := h.recent(t)[0].Name
	h.compute.deleteErr = errors.New("unavailable")
	h.event(t, "in_progress", 501, nil, "", first)
	h.event(t, "completed", 501, nil, "success", first)
	h.expect(t, "an instance that cannot be deleted", 3)
	if made := len(h.recent(t)); made != 3 {
		t.Fatalf("%d machines were made", made)
	}
	h.compute.deleteErr = nil
	h.pass()
	h.expect(t, "a free slot", 3)
	if h.compute.instances[first] != nil {
		t.Fatal("the finished machine is still there")
	}
	// The machine of a cancelled job leaves its slot to another repository at once.
	h.queue(t, 701, inRepository("acme/two", 10))
	for id := int64(502); id <= 504; id++ {
		h.event(t, "completed", id, nil, "cancelled", "")
	}
	if last := h.recent(t); last[len(last)-1].RepositoryFullName != "acme/two" {
		t.Fatalf("machines = %+v", last)
	}
}

func TestMachineTriesTypesThenZones(t *testing.T) {
	h := newMachineHarness(t, nil)
	h.compute.refuse = map[string]error{"a/c3d": gcp.ErrCapacity, "a/n2": gcp.ErrQuota, "b/c3d": gcp.ErrConfiguration}
	h.queue(t, 501)
	if want := []string{"a/c3d", "a/n2", "b/c3d", "b/n2"}; !slices.Equal(h.compute.tries, want) {
		t.Fatalf("tries = %v", h.compute.tries)
	}
	if machine := h.recent(t)[0]; machine.State != store.MachineWaiting || machine.Zone != "b" || machine.MachineType != "n2" || len(h.github.repositories) != 1 {
		t.Fatalf("machine = %+v", machine)
	}
}

func TestMachineWithoutAPlaceTriesAgainLater(t *testing.T) {
	h := newMachineHarness(t, func(r *config.Runners) { r.Classes[0].Zones, r.Classes[0].MachineTypes = []string{"a"}, []string{"n2"} })
	h.compute.refuse["a/n2"] = gcp.ErrCapacity
	h.queue(t, 501)
	h.queue(t, 502)
	h.expectClean(t, "a full zone")
	if machine := h.recent(t)[0]; machine.Reason != machineNoCapacity || len(h.compute.tries) != 1 {
		t.Fatalf("machine = %+v after %v", machine, h.compute.tries)
	}
	h.github.jobs = map[int64]githubclient.WorkflowJob{501: {Status: "queued"}, 502: {Status: "queued"}}
	// The waits grow, and one machine at a time looks for room.
	tried := []time.Duration{}
	start := h.clock
	for h.clock.Sub(start) < 20*time.Minute {
		h.clock = h.clock.Add(30 * time.Second)
		before := len(h.compute.tries)
		h.pass()
		if len(h.compute.tries) > before+1 {
			t.Fatalf("%d tries at once", len(h.compute.tries)-before)
		}
		if len(h.compute.tries) > before {
			tried = append(tried, h.clock.Sub(start))
		}
	}
	if want := []time.Duration{time.Minute, 3 * time.Minute, 7 * time.Minute, 12 * time.Minute, 17 * time.Minute}; !slices.Equal(tried, want) {
		t.Fatalf("tried after %v", tried)
	}
	h.event(t, "completed", 502, nil, "cancelled", "")
	delete(h.compute.refuse, "a/n2")
	h.clock = h.clock.Add(5 * time.Minute)
	h.pass()
	h.expect(t, "room again", 1)
	h.queue(t, 503)
	h.expect(t, "no wait after a success", 2)
}

func TestUnclearLaunchDoesNotUseTheNameTwice(t *testing.T) {
	h := newMachineHarness(t, nil)
	h.compute.refuse["a/c3d"] = errors.New("connection reset")
	h.queue(t, 501)
	h.expectClean(t, "an unclear answer")
	if machine := h.recent(t)[0]; machine.Reason != machineLaunchError || len(h.compute.tries) != 1 {
		t.Fatalf("machine = %+v after %v", machine, h.compute.tries)
	}
}

func TestGitHubRefusesARunner(t *testing.T) {
	h := newMachineHarness(t, nil)
	h.github.jitErr = errors.New("403")
	h.queue(t, 501)
	h.pass()
	if h.expectClean(t, "a refused runner"); len(h.github.repositories) != 1 || len(h.compute.tries) != 0 {
		t.Fatalf("registrations = %v, tries = %v", h.github.repositories, h.compute.tries)
	}
	// The runner may exist although the answer was an error, so it is removed by its name.
	if want := "10:acme/one:" + h.recent(t)[0].Name; !slices.Contains(h.github.removed, want) {
		t.Fatalf("removed = %v", h.github.removed)
	}
	// Other repositories do not wait.
	h.github.jitErr = nil
	h.queue(t, 502, inRepository("acme/two", 10))
	h.expect(t, "another repository", 1)
	h.clock = h.clock.Add(time.Minute)
	h.pass()
	h.expect(t, "the first repository later", 2)
}

func TestJobStartsBeforeTheLaunchIsRecorded(t *testing.T) {
	h := newMachineHarness(t, nil)
	h.compute.created = func(name string) { h.event(t, "in_progress", 501, nil, "", name) }
	h.queue(t, 501)
	if machine := h.recent(t)[0]; machine.State != store.MachineRunning || machine.LaunchedAt == nil {
		t.Fatalf("machine = %+v", machine)
	}
	h.expect(t, "an early job", 1)
}

func TestPassLeavesALaunchAlone(t *testing.T) {
	h := newMachineHarness(t, nil)
	h.compute.created = func(string) { h.pass() }
	h.queue(t, 501)
	if machines := h.recent(t); len(machines) != 1 || machines[0].State != store.MachineWaiting {
		t.Fatalf("machines = %+v", machines)
	}
	h.expect(t, "a launch during a pass", 1)
}

// TestPanicInALaunchReplacesTheMachine survives a panic that used to end the process, whose next start cleaned up.
func TestPanicInALaunchReplacesTheMachine(t *testing.T) {
	h := newMachineHarness(t, nil)
	h.app.background = func(work func()) { h.app.guard("background", work) }
	h.compute.created = func(string) { panic("broken launch") }
	h.queue(t, 501)
	h.compute.created = nil
	h.clock = h.clock.Add(time.Minute)
	h.pass()
	h.pass()
	machines := h.recent(t)
	if len(machines) != 2 || machines[0].Reason != machineInterrupted || machines[1].State != store.MachineWaiting {
		t.Fatalf("machines = %+v", machines)
	}
	h.expect(t, "after a panic", 1)
}

func TestRestartKeepsMachines(t *testing.T) {
	h := newMachineHarness(t, nil)
	ctx := context.Background()
	h.queue(t, 501)
	h.queue(t, 502)
	h.event(t, "in_progress", 501, nil, "", h.recent(t)[0].Name)
	kept := h.compute.names()

	// The process ended while it created a third machine.
	interrupted, err := h.store.CreateMachine(ctx, store.Machine{Name: "labic-job-cut", Class: "labic-linux", UserID: 1, RepositoryID: h.recent(t)[0].RepositoryID, InstallationGitHubID: 10, Project: "p1", CreatedAt: h.clock})
	if err != nil {
		t.Fatal(err)
	}
	expires := h.clock.Add(time.Hour)
	if _, err := h.store.UpdateMachine(ctx, interrupted.ID, func(m *store.Machine) bool { m.Zone, m.ExpiresAt = "a", &expires; return true }); err != nil {
		t.Fatal(err)
	}
	h.compute.instances["labic-job-cut"] = &fakeInstance{gcp.Spec{Project: "p1", Zone: "a", Labels: h.compute.instances[kept[0]].Labels}, "RUNNING"}

	app, err := New(h.cfg, h.store, h.github, h.compute, h.app.box)
	if err != nil {
		t.Fatal(err)
	}
	h.attach(app)
	h.pass()
	if names := h.compute.names(); !slices.Equal(names, kept) {
		t.Fatalf("after a restart %v, before %v", names, kept)
	}
	if machine, _ := h.store.MachineByName(ctx, "labic-job-cut"); machine.Reason != machineInterrupted {
		t.Fatalf("machine = %+v", machine)
	}
}

func TestUnknownInstancesAreDeleted(t *testing.T) {
	h := newMachineHarness(t, nil)
	h.queue(t, 501)
	ours := h.compute.instances[h.recent(t)[0].Name].Labels
	add := func(name, project, zone string, labels map[string]string) {
		h.compute.instances[name] = &fakeInstance{gcp.Spec{Project: project, Zone: zone, Labels: labels}, "RUNNING"}
	}
	add("labic-job-lost", "p1", "b", ours)
	add("labic-job-lost-2", "p2", "a", ours)
	add("labic-job-other-deployment", "p1", "a", map[string]string{"managed-by": "labic-runners", "labic-deployment": "other"})
	add("labic-build-1", "p1", "a", map[string]string{"managed-by": "labic-builds", "labic-deployment": "test"})
	add("labic-job-by-hand", "p1", "a", nil)
	h.pass()
	want := []string{"labic-build-1", "labic-job-by-hand", "labic-job-other-deployment", h.recent(t)[0].Name}
	slices.Sort(want)
	if names := h.compute.names(); !slices.Equal(names, want) {
		t.Fatalf("instances = %v, want %v", names, want)
	}
}

func TestPreemptedMachineIsReplaced(t *testing.T) {
	h := newMachineHarness(t, nil)
	h.queue(t, 501)
	h.queue(t, 502)
	waiting, running := h.recent(t)[0], h.recent(t)[1]
	h.event(t, "in_progress", 502, nil, "", running.Name)
	h.github.runner(running.Name).Busy = true
	h.clock = h.clock.Add(3 * time.Minute)
	// One instance is still stopping, and the other is gone.
	h.compute.preempted[waiting.Name], h.compute.preempted[running.Name] = true, true
	h.compute.instances[waiting.Name].status = "STOPPING"
	delete(h.compute.instances, running.Name)
	h.pass()
	h.expect(t, "one job waits again", 1)
	machines := h.recent(t)
	if machines[0].Reason != machinePreempted || machines[1].Reason != machinePreempted || len(machines) != 3 {
		t.Fatalf("machines = %+v", machines)
	}
	if h.github.runner(waiting.Name) != nil {
		t.Fatal("the runner is still registered")
	}
	// GitHub keeps a busy runner until it notices that the machine is gone.
	h.github.runner(running.Name).Busy = false
	h.clock = h.clock.Add(time.Minute)
	h.pass()
	if h.github.runner(running.Name) != nil {
		t.Fatal("the busy runner is still registered")
	}
	events, _ := h.store.AuditByUser(context.Background(), 1, 50)
	if !slices.ContainsFunc(events, func(e store.AuditEvent) bool {
		return e.Action == "machine_preempted" && e.Subject == "machine:"+waiting.Name
	}) {
		t.Fatal("the preemption is not in the audit log")
	}
}

func TestStoppedMachineIsDeleted(t *testing.T) {
	h := newMachineHarness(t, nil)
	h.queue(t, 501)
	h.compute.instances[h.recent(t)[0].Name].status = "TERMINATED"
	h.event(t, "completed", 501, nil, "cancelled", "")
	h.queue(t, 502)
	h.compute.instances[h.recent(t)[1].Name].status = "TERMINATED"
	h.pass()
	if machines := h.recent(t); machines[1].Reason != machineLost || h.compute.instances[machines[1].Name] != nil {
		t.Fatalf("machines = %+v", machines)
	}
}

func TestRunnerThatNeverComesOnline(t *testing.T) {
	h := newMachineHarness(t, nil)
	h.github.jobs = map[int64]githubclient.WorkflowJob{501: {Status: "queued"}}
	h.queue(t, 501)
	first := h.recent(t)[0].Name
	h.github.runner(first).Online = false
	for range 14 {
		h.clock = h.clock.Add(time.Minute)
		h.pass()
	}
	if machine := h.recent(t)[0]; machine.State != store.MachineWaiting {
		t.Fatalf("machine = %+v", machine)
	}
	for range 7 {
		h.clock = h.clock.Add(time.Minute)
		h.pass()
	}
	machines := h.recent(t)
	if machines[0].Reason != machineNeverOnline || h.compute.instances[first] != nil || h.github.runner(first) != nil || len(machines) != 2 {
		t.Fatalf("machines = %+v", machines)
	}
	// A runner that is online may wait as long as its job does.
	h.github.runner(machines[1].Name).Online = true
	for range 30 {
		h.clock = h.clock.Add(time.Minute)
		h.pass()
	}
	if machines = h.recent(t); machines[1].State != store.MachineWaiting || len(machines) != 2 {
		t.Fatalf("machines = %+v", machines)
	}
}

func TestMissedEvents(t *testing.T) {
	h := newMachineHarness(t, func(r *config.Runners) { r.MaxMachines = 2 })
	ctx := context.Background()
	h.queue(t, 501)
	h.queue(t, 502)
	h.queue(t, 503)
	first, second := h.recent(t)[0].Name, h.recent(t)[1].Name
	h.event(t, "in_progress", 501, nil, "", first)
	// The end of the first job, the start of the second one and the cancellation of the third one never arrive.
	h.github.jobs = map[int64]githubclient.WorkflowJob{
		501: {Status: "completed", Conclusion: "success", RunnerName: first},
		502: {Status: "in_progress", RunnerName: second},
		503: {Status: "completed", Conclusion: "cancelled"},
	}
	h.clock = h.clock.Add(time.Minute)
	h.pass()
	if h.github.jobChecks != 0 {
		t.Fatal("GitHub was asked about jobs that just had an event")
	}
	h.clock = h.clock.Add(5 * time.Minute)
	h.pass()
	if names := h.compute.names(); !slices.Equal(names, []string{second}) {
		t.Fatalf("instances = %v", names)
	}
	for id, want := range map[int64]store.JobState{501: store.JobCompleted, 502: store.JobRunning, 503: store.JobCancelled} {
		if job, _ := h.store.JobByGitHubID(ctx, id); job.State != want {
			t.Fatalf("job %d = %s", id, job.State)
		}
	}
	checks := h.github.jobChecks
	h.clock = h.clock.Add(time.Minute)
	h.pass()
	if h.github.jobChecks != checks {
		t.Fatal("GitHub is asked about a job every minute")
	}
	// GitHub has no such job any more, for example because someone deleted the run.
	delete(h.github.jobs, 502)
	h.github.runnerMu.Lock()
	clear(h.github.runners)
	h.github.runnerMu.Unlock()
	h.clock = h.clock.Add(5 * time.Minute)
	h.pass()
	h.expectClean(t, "a deleted run")
}

func TestJobDoesNotStayOpenWhenGitHubDoesNotAnswer(t *testing.T) {
	h := newMachineHarness(t, nil)
	h.github.jobErr = errors.New("503")
	h.queue(t, 501)
	h.clock = h.clock.Add(24 * time.Hour)
	h.pass()
	if job, _ := h.store.JobByGitHubID(context.Background(), 501); job.State != store.JobPending {
		t.Fatalf("job = %+v", job)
	}
	h.clock = h.clock.Add(2 * time.Hour)
	h.pass()
	if job, _ := h.store.JobByGitHubID(context.Background(), 501); job.State != store.JobFailed || job.Conclusion != "stale" {
		t.Fatalf("job = %+v", job)
	}
	h.pass()
	h.expectClean(t, "a stale job")
}

func TestMachineEndsAtItsTimeLimit(t *testing.T) {
	h := newMachineHarness(t, nil)
	h.github.jobs = map[int64]githubclient.WorkflowJob{501: {Status: "in_progress"}}
	h.queue(t, 501)
	first := h.recent(t)[0].Name
	h.event(t, "in_progress", 501, nil, "", first)
	h.github.runner(first).Busy = true
	h.clock = h.clock.Add(75 * time.Minute)
	h.pass()
	h.expect(t, "at the limit", 1)
	h.clock = h.clock.Add(6 * time.Minute)
	h.pass()
	h.expect(t, "after the limit", 0)
	if machine := h.recent(t)[0]; machine.Reason != machineTimeLimit {
		t.Fatalf("machine = %+v", machine)
	}
}

func TestMachineThatCannotBeDeletedDoesNotHoldItsSlotForever(t *testing.T) {
	h := newMachineHarness(t, func(r *config.Runners) { r.MaxMachines = 1 })
	h.queue(t, 501)
	first := h.recent(t)[0].Name
	h.event(t, "in_progress", 501, nil, "", first)
	h.compute.deleteErr = errors.New("403")
	h.event(t, "completed", 501, nil, "success", first)
	h.queue(t, 502)
	h.github.jobs = map[int64]githubclient.WorkflowJob{502: {Status: "queued"}}
	h.clock = h.clock.Add(time.Hour)
	h.pass()
	if made := len(h.recent(t)); made != 1 {
		t.Fatalf("%d machines", made)
	}
	// By then Compute Engine has deleted the instance itself.
	h.clock = h.clock.Add(time.Hour)
	h.pass()
	if made := len(h.recent(t)); made != 2 {
		t.Fatalf("%d machines", made)
	}
}

func TestStrangersCannotEndAMachine(t *testing.T) {
	h := newMachineHarness(t, nil)
	h.queue(t, 501)
	name := h.recent(t)[0].Name
	h.event(t, "completed", 901, nil, "success", name, inRepository("mallory/repo", 66))
	h.event(t, "completed", 902, nil, "success", name, inRepository("acme/one", 66))
	h.event(t, "completed", 903, nil, "success", name, inRepository("acme/two", 10))
	if machine := h.recent(t)[0]; machine.State != store.MachineWaiting {
		t.Fatalf("machine = %+v", machine)
	}
	h.expect(t, "a foreign event", 1)
}

// TestManyJobsAtOnce runs everything concurrently, as in production.
func TestManyJobsAtOnce(t *testing.T) {
	h := newMachineHarness(t, func(r *config.Runners) { r.Classes[0].MaxMachines = 4 })
	var work sync.WaitGroup
	h.app.background = func(task func()) { work.Go(task) }
	const jobs = 24
	h.github.jobs = map[int64]githubclient.WorkflowJob{}
	for id := range int64(jobs) {
		h.github.jobs[1000+id] = githubclient.WorkflowJob{Status: "queued"}
	}
	var events sync.WaitGroup
	ctx := context.Background()
	apply := func(action string, job int64, conclusion, runner string) {
		var event workflowJobEvent
		event.Action, event.WorkflowJob.ID, event.WorkflowJob.Labels = action, job, []string{"labic-linux"}
		event.WorkflowJob.Conclusion, event.WorkflowJob.RunnerName = conclusion, runner
		event.Repository.FullName, event.Installation.ID = "acme/one", 10
		if action == "queued" {
			h.app.handleQueuedWebhook(ctx, event)
			return
		}
		h.app.applyJobEvent(ctx, event)
	}
	for id := range int64(jobs) {
		events.Go(func() { apply("queued", 1000+id, "", "") })
	}
	events.Wait()
	next := int64(0)
	for deadline := time.Now().Add(time.Minute); next < jobs; {
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d jobs ran", next, jobs)
		}
		open, err := h.store.OpenMachines(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, machine := range open {
			if machine.State == store.MachineWaiting && next < jobs {
				job := 1000 + next
				next++
				events.Go(func() {
					apply("in_progress", job, "", machine.Name)
					apply("completed", job, "success", machine.Name)
				})
			}
		}
		events.Wait()
		h.app.scheduleMachines(ctx)
	}
	events.Wait()
	work.Wait()
	h.pass()
	work.Wait()
	h.expectClean(t, "all jobs done")
	if h.compute.most > 4 {
		t.Fatalf("%d machines at once", h.compute.most)
	}
	if made := len(h.recent(t)); made != jobs {
		t.Fatalf("%d machines for %d jobs", made, jobs)
	}
}

func TestPagesShowMachines(t *testing.T) {
	h := newMachineHarness(t, func(r *config.Runners) { r.Classes[0].MaxMachines = 2 })
	h.queue(t, 501)
	h.event(t, "queued", 502, []string{"self-hosted", "labic-linux"}, "", "")
	h.queue(t, 503)
	running, waiting := h.recent(t)[0].Name, h.recent(t)[1].Name
	h.event(t, "in_progress", 501, nil, "", running)
	page := func(path string, want ...string) string {
		t.Helper()
		resp, body := h.get(t, path)
		if resp.StatusCode != 200 {
			t.Fatalf("%s = %d", path, resp.StatusCode)
		}
		for _, text := range want {
			if !strings.Contains(body, text) {
				t.Errorf("%s does not show %q", path, text)
			}
		}
		return body
	}
	// Both ways to write the label are one row: two jobs wait and one machine is ready.
	page("/dashboard", `<td class="mono" data-label="Labels">labic-linux</td>`, "1 / 2", `data-label="Agent">on-demand</td>`, "or name an on-demand class")
	page("/runners", running, waiting, "c3d in a", "state-running", "state-waiting")
	if body := page("/runners?source=on-demand&state=running", running); strings.Contains(body, waiting) {
		t.Error("the filter shows a waiting machine as running")
	}
	job, _ := h.store.JobByGitHubID(context.Background(), 501)
	if body := page(fmt.Sprintf("/jobs/%d", job.ID), "c3d in a · running", "https://github.com/acme/one/actions/runs/500/job/501"); strings.Contains(body, "Waiting for runner output") {
		t.Error("the job page waits for a log that no agent sends")
	} else if strings.Contains(body, "Accepted") {
		t.Error("the job page shows when an agent accepted the job")
	}
	h.compute.preempted[running] = true
	h.compute.instances[running].status = "STOPPING"
	h.pass()
	page("/runners?state=failed", running, "preempted")
	page(fmt.Sprintf("/jobs/%d", job.ID), "c3d in a · preempted")

	// Another person sees neither.
	h.github.codes["bob-code"], h.github.users["bob-token"] = "bob-token", githubclient.User{ID: 2, Login: "bob"}
	h.client.Jar, _ = cookiejar.New(nil)
	h.login(t, "bob-code")
	if body := page("/runners"); strings.Contains(body, "labic-job-") {
		t.Error("someone else sees the machines")
	}
}
