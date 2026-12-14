package agent

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeControlPlane struct {
	enrollments  int
	beats        []string
	token        string
	enrollErr    error
	jobs         []Enrollment
	machineBeats int
	machineToken string
	onEmpty      func()

	mu      sync.Mutex
	specs   []Specs
	usages  []Usage
	streams int
	stream  func(context.Context, func()) error
}

func (f *fakeControlPlane) Enroll(_ context.Context, token string) (Enrollment, error) {
	if f.enrollErr != nil {
		return Enrollment{}, f.enrollErr
	}
	f.enrollments++
	f.token = token
	return Enrollment{
		RunnerID:          7,
		AgentToken:        "agent-secret-token",
		RegistrationToken: "registration-secret-token",
		Repository:        "acme/one",
		RepositoryURL:     "https://github.com/acme/one",
		Label:             "labic-linux-x64",
	}, nil
}

func (f *fakeControlPlane) MachineHeartbeat(_ context.Context, machineToken string) error {
	f.machineBeats++
	f.machineToken = machineToken
	return nil
}

func (f *fakeControlPlane) ClaimJob(_ context.Context, machineToken string) (Enrollment, bool, error) {
	f.machineToken = machineToken
	if len(f.jobs) == 0 {
		if f.onEmpty != nil {
			f.onEmpty()
		}
		return Enrollment{}, false, nil
	}
	job := f.jobs[0]
	f.jobs = f.jobs[1:]
	return job, true, nil
}

func (f *fakeControlPlane) Heartbeat(_ context.Context, runnerID int64, agentToken, state string) error {
	f.beats = append(f.beats, state)
	return nil
}

func (f *fakeControlPlane) ReportSpecs(_ context.Context, _ string, specs Specs) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.specs = append(f.specs, specs)
	return nil
}

func (f *fakeControlPlane) ReportUsage(_ context.Context, _ string, usage Usage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.usages = append(f.usages, usage)
	return nil
}

func (f *fakeControlPlane) Stream(ctx context.Context, _ string, onJob func()) error {
	f.mu.Lock()
	f.streams++
	stream := f.stream
	f.mu.Unlock()
	if stream != nil {
		return stream(ctx, onJob)
	}
	<-ctx.Done()
	return ctx.Err()
}

func (f *fakeControlPlane) reported() ([]Specs, []Usage, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Specs(nil), f.specs...), append([]Usage(nil), f.usages...), f.streams
}

type fakeRunner struct {
	configuredURL string
	configuredReg string
	configuredLbl string
	configureErr  error
	runErr        error
	runs          int
}

func (f *fakeRunner) Configure(_ context.Context, repositoryURL, registrationToken, labels string) error {
	if f.configureErr != nil {
		return f.configureErr
	}
	f.configuredURL = repositoryURL
	f.configuredReg = registrationToken
	f.configuredLbl = labels
	return nil
}

func (f *fakeRunner) Run(context.Context) error {
	f.runs++
	return f.runErr
}

func newTestAgent(cp *fakeControlPlane, runner *fakeRunner, log *bytes.Buffer) *Agent {
	var handler slog.Handler = slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug})
	return &Agent{
		ControlPlane:   cp,
		Runner:         runner,
		HeartbeatEvery: time.Hour,
		Log:            slog.New(handler),
	}
}

func TestRunReportsLifecycle(t *testing.T) {
	cp := &fakeControlPlane{}
	runner := &fakeRunner{}
	logs := &bytes.Buffer{}
	aget := newTestAgent(cp, runner, logs)

	if err := aget.Run(context.Background(), "enrollment-token"); err != nil {
		t.Fatalf("run: %v", err)
	}
	if cp.enrollments != 1 || cp.token != "enrollment-token" {
		t.Fatalf("enrollments = %d token = %q", cp.enrollments, cp.token)
	}
	if runner.runs != 1 {
		t.Fatalf("runs = %d", runner.runs)
	}
	if runner.configuredReg != "registration-secret-token" || runner.configuredLbl != "labic-linux-x64" {
		t.Fatalf("configure = %q %q", runner.configuredReg, runner.configuredLbl)
	}
	if runner.configuredURL != "https://github.com/acme/one" {
		t.Fatalf("configure url = %q", runner.configuredURL)
	}
	if strings.Join(cp.beats, ",") != "running,completed" {
		t.Fatalf("beats = %v", cp.beats)
	}
	for _, secret := range []string{"enrollment-token", "agent-secret-token", "registration-secret-token"} {
		if strings.Contains(logs.String(), secret) {
			t.Fatalf("log contains %q", secret)
		}
	}
}

func TestRunReportsFailure(t *testing.T) {
	cp := &fakeControlPlane{}
	runner := &fakeRunner{runErr: errors.New("job failed")}
	aget := newTestAgent(cp, runner, &bytes.Buffer{})

	if err := aget.Run(context.Background(), "token"); err == nil {
		t.Fatal("expected an error")
	}
	if strings.Join(cp.beats, ",") != "running,failed" {
		t.Fatalf("beats = %v", cp.beats)
	}
}

func TestConfigureFailureSkipsRun(t *testing.T) {
	cp := &fakeControlPlane{}
	runner := &fakeRunner{configureErr: errors.New("config.sh failed")}
	aget := newTestAgent(cp, runner, &bytes.Buffer{})

	if err := aget.Run(context.Background(), "token"); err == nil {
		t.Fatal("expected an error")
	}
	if runner.runs != 0 {
		t.Fatalf("runs = %d", runner.runs)
	}
	if strings.Join(cp.beats, ",") != "failed" {
		t.Fatalf("beats = %v", cp.beats)
	}
}

func TestEnrollFailureStopsEarly(t *testing.T) {
	cp := &fakeControlPlane{enrollErr: errors.New("401")}
	runner := &fakeRunner{}
	aget := newTestAgent(cp, runner, &bytes.Buffer{})

	if err := aget.Run(context.Background(), "token"); err == nil {
		t.Fatal("expected an error")
	}
	if runner.runs != 0 || len(cp.beats) != 0 {
		t.Fatal("agent continued after a failed enrollment")
	}
}

func machineJob(id int64) Enrollment {
	return Enrollment{
		RunnerID:          id,
		AgentToken:        "agent-token",
		RegistrationToken: "registration-token",
		Repository:        "acme/one",
		RepositoryURL:     "https://github.com/acme/one",
		Label:             "labic-linux-x64",
	}
}

func TestMachineModeRunsQueuedJobs(t *testing.T) {
	cp := &fakeControlPlane{jobs: []Enrollment{machineJob(1), machineJob(2)}}
	runner := &fakeRunner{}
	logs := &bytes.Buffer{}
	ctx, cancel := context.WithCancel(context.Background())
	cp.onEmpty = cancel
	aget := newTestAgent(cp, runner, logs)
	aget.MachineIdle = time.Millisecond

	if err := aget.RunMachine(ctx, "machine-secret-token"); err != nil {
		t.Fatalf("run machine: %v", err)
	}
	if runner.runs != 2 {
		t.Fatalf("runs = %d", runner.runs)
	}
	if strings.Join(cp.beats, ",") != "running,completed,running,completed" {
		t.Fatalf("beats = %v", cp.beats)
	}
	if cp.machineBeats < 2 || cp.machineToken != "machine-secret-token" {
		t.Fatalf("machine beats = %d token = %q", cp.machineBeats, cp.machineToken)
	}
	if strings.Contains(logs.String(), "machine-secret-token") {
		t.Fatal("log contains the machine token")
	}
}
