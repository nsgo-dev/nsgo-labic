package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// ErrAgentRevoked means the platform no longer accepts this agent. The host
// agent must stop instead of reconnecting with a dead token.
var ErrAgentRevoked = errors.New("agent revoked")

// HostClient talks to the platform on behalf of an enrolled host.
type HostClient struct {
	BaseURL string
	Client  *http.Client
	Labels  []string
	MaxJobs int
}

func (c *HostClient) apiClient() *http.Client {
	if c.Client != nil {
		return c.Client
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (c *HostClient) dialClient() *http.Client {
	if c.Client != nil {
		return c.Client
	}
	return http.DefaultClient
}

func (c *HostClient) endpoint(path string) string {
	return strings.TrimRight(c.BaseURL, "/") + path
}

func (c *HostClient) Enroll(ctx context.Context, token string, profile HostProfile) (HostState, error) {
	body, err := json.Marshal(map[string]any{
		"token":              token,
		"name":               profile.Name,
		"os":                 profile.OS,
		"arch":               profile.Arch,
		"cpu_model":          profile.CPUModel,
		"cpu_cores":          profile.CPUCores,
		"memory_total_bytes": profile.MemoryTotalBytes,
		"memory_type":        profile.MemoryType,
		"disk_type":          profile.DiskType,
		"disk_total_bytes":   profile.DiskTotalBytes,
		"labels":             c.Labels,
		"max_jobs":           c.MaxJobs,
	})
	if err != nil {
		return HostState{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint("/api/v1/agent-enroll"), bytes.NewReader(body))
	if err != nil {
		return HostState{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.apiClient().Do(req)
	if err != nil {
		return HostState{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		message, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return HostState{}, statusError{status: resp.StatusCode, message: strings.TrimSpace(string(message))}
	}
	var payload struct {
		AgentID    int64  `json:"agent_id"`
		AgentToken string `json:"agent_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		return HostState{}, err
	}
	if payload.AgentID <= 0 || payload.AgentToken == "" {
		return HostState{}, errors.New("enroll: incomplete response")
	}
	return HostState{AgentID: payload.AgentID, AgentToken: payload.AgentToken, Name: profile.Name}, nil
}

func (c *HostClient) Metrics(ctx context.Context, token string, metrics HostMetrics) error {
	body, err := json.Marshal(metrics)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint("/api/v1/agents/metrics"), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.apiClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
	if resp.StatusCode == http.StatusUnauthorized {
		return ErrAgentRevoked
	}
	if resp.StatusCode != http.StatusNoContent {
		return statusError{status: resp.StatusCode}
	}
	return nil
}

func (c *HostClient) Stream(ctx context.Context, token string) (*websocket.Conn, *http.Response, error) {
	endpoint, err := c.websocketURL()
	if err != nil {
		return nil, nil, err
	}
	header := http.Header{}
	header.Set("Authorization", "Bearer "+token)
	conn, resp, err := websocket.Dial(ctx, endpoint, &websocket.DialOptions{
		HTTPClient:      c.dialClient(),
		HTTPHeader:      header,
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusUnauthorized {
			return nil, resp, ErrAgentRevoked
		}
		return nil, resp, err
	}
	return conn, resp, nil
}

func (c *HostClient) websocketURL() (string, error) {
	parsed, err := url.Parse(strings.TrimRight(c.BaseURL, "/") + "/api/v1/agents/stream")
	if err != nil {
		return "", err
	}
	switch parsed.Scheme {
	case "http":
		parsed.Scheme = "ws"
	case "https":
		parsed.Scheme = "wss"
	default:
		return "", fmt.Errorf("unsupported agent URL scheme %q", parsed.Scheme)
	}
	return parsed.String(), nil
}

type statusError struct {
	status  int
	message string
}

func (e statusError) Error() string {
	if e.message == "" {
		return fmt.Sprintf("platform returned %d", e.status)
	}
	return fmt.Sprintf("platform returned %d: %s", e.status, e.message)
}

// HostRunner keeps one host enrolled and connected. It reuses the state file
// so a restart never creates a duplicate agent row.
type HostRunner struct {
	Client          *HostClient
	StateDir        string
	RegisterToken   string
	MetricsEvery    time.Duration
	RunnerDir       string
	WorkDir         string
	RunnerName      string
	HeartbeatEvery  time.Duration
	Out             io.Writer
	Runner          Runner
	RunnerFactory   func(dir string) Runner
	Labels          []string
	MaxJobs         int
	JobPoll         time.Duration
	JobStartTimeout time.Duration
	Log             *slog.Logger
	profile         HostProfile
	collectMetrics  func(cpuSample) (HostMetrics, cpuSample)

	agentToken string
	writeMu    sync.Mutex
	jobMu      sync.Mutex
	slotsMu    sync.Mutex
	pending    map[int64]*pendingJob
	activeJobs int
	jobSlots   []*runnerSlot
	work       chan *pendingJob
}

func (r *HostRunner) logger() *slog.Logger {
	if r.Log != nil {
		return r.Log
	}
	return slog.Default()
}

func (r *HostRunner) metricsInterval() time.Duration {
	if r.MetricsEvery > 0 {
		return r.MetricsEvery
	}
	return time.Minute
}

func (r *HostRunner) Run(ctx context.Context) error {
	if r.Client == nil {
		return errors.New("host agent: client is required")
	}
	if r.StateDir == "" {
		return errors.New("host agent: state directory is required")
	}
	state, err := LoadHostState(r.StateDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if r.RegisterToken == "" {
			return errors.New("host agent: --register-token is required for the first start")
		}
		profile := r.profile
		if profile.Name == "" {
			profile = CollectHostProfile()
		}
		if r.Client.Labels == nil {
			r.Client.Labels = r.Labels
		}
		if r.Client.MaxJobs == 0 {
			r.Client.MaxJobs = r.MaxJobs
		}
		state, err = r.Client.Enroll(ctx, r.RegisterToken, profile)
		if err != nil {
			return err
		}
		if err := SaveHostState(r.StateDir, state); err != nil {
			return err
		}
		r.logger().Info("agent enrolled", "agent", state.AgentID, "name", state.Name)
	}
	r.logger().Info("agent connected", "agent", state.AgentID, "name", state.Name)
	r.agentToken = state.AgentToken
	if err := r.initJobPool(state.AgentID); err != nil {
		return err
	}

	jobCtx, cancelJobs := context.WithCancel(ctx)
	defer cancelJobs()
	jobs := make(chan Enrollment, 1)
	if r.RunnerDir != "" {
		go r.jobWorker(jobCtx, jobs)
	}
	r.work = make(chan *pendingJob, r.maxJobs())
	go r.consumeJobs(jobCtx)

	backoff := time.Second
	for {
		err := r.runOnce(ctx, state, jobs)
		if ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, ErrAgentRevoked) {
			return err
		}
		if err != nil {
			r.logger().Warn("agent stream closed", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
		}
	}
}

func (r *HostRunner) runOnce(ctx context.Context, state HostState, jobs chan<- Enrollment) error {
	conn, _, err := r.Client.Stream(ctx, state.AgentToken)
	if err != nil {
		return err
	}
	defer conn.CloseNow()
	defer r.releasePendingOffers()

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	metricsErr := make(chan error, 1)
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				metricsErr <- fmt.Errorf("metrics loop panic: %v", recovered)
			}
		}()
		metricsErr <- r.metricsLoop(runCtx, state.AgentToken)
	}()
	readErr := make(chan error, 1)
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				readErr <- fmt.Errorf("stream loop panic: %v", recovered)
			}
		}()
		readErr <- r.readStream(runCtx, conn, jobs)
	}()
	select {
	case err := <-metricsErr:
		if err == nil {
			return nil
		}
		return err
	case err := <-readErr:
		return err
	case <-runCtx.Done():
		return nil
	}
}

func (r *HostRunner) jobWorker(ctx context.Context, jobs <-chan Enrollment) {
	for {
		select {
		case <-ctx.Done():
			return
		case job := <-jobs:
			err := func() (err error) {
				defer func() {
					if recovered := recover(); recovered != nil {
						err = fmt.Errorf("runner worker panic: %v", recovered)
					}
				}()
				return r.executeJob(ctx, job)
			}()
			if err != nil {
				r.logger().Warn("runner job failed", "runner", job.RunnerID, "error", err)
			}
		}
	}
}

func (r *HostRunner) executeJob(ctx context.Context, job Enrollment) error {
	runner := r.Runner
	if runner == nil {
		runner = &ShellRunner{Dir: r.RunnerDir, WorkDir: r.WorkDir, Name: r.RunnerName, Out: r.Out}
	}
	control := &HTTPControlPlane{BaseURL: r.Client.BaseURL, Client: r.Client.apiClient()}
	worker := &Agent{
		ControlPlane:   control,
		Runner:         runner,
		HeartbeatEvery: r.HeartbeatEvery,
		Log:            r.logger(),
	}
	if err := worker.RunEnrollment(ctx, job); err != nil {
		return err
	}
	r.logger().Info("runner finished", "runner", job.RunnerID)
	return nil
}

func (r *HostRunner) metricsLoop(ctx context.Context, token string) error {
	interval := r.metricsInterval()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	collect := r.collectMetrics
	if collect == nil {
		collect = CollectHostMetrics
	}
	var sample cpuSample
	for {
		metrics, next := collect(sample)
		sample = next
		reportCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := r.Client.Metrics(reportCtx, token, metrics)
		cancel()
		if errors.Is(err, ErrAgentRevoked) {
			return err
		}
		if err != nil && ctx.Err() == nil {
			r.logger().Warn("metric report failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func (r *HostRunner) readStream(ctx context.Context, conn *websocket.Conn, jobs chan<- Enrollment) error {
	if err := r.sendHello(ctx, conn); err != nil {
		return err
	}
	for {
		typ, body, err := conn.Read(ctx)
		if err != nil {
			if websocket.CloseStatus(err) == websocket.StatusPolicyViolation {
				return ErrAgentRevoked
			}
			return err
		}
		if typ != websocket.MessageText {
			continue
		}
		var message struct {
			Version int             `json:"v"`
			Type    string          `json:"type"`
			ID      string          `json:"id"`
			Payload json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal(body, &message); err != nil {
			continue
		}
		switch message.Type {
		case "server.disconnect":
			return ErrAgentRevoked
		case "runner.assign":
			var enrollment Enrollment
			if err := json.Unmarshal(message.Payload, &enrollment); err != nil {
				continue
			}
			if enrollment.RunnerID <= 0 || enrollment.AgentToken == "" || enrollment.RegistrationToken == "" || enrollment.RepositoryURL == "" {
				continue
			}
			if r.RunnerDir == "" {
				if err := r.writeStreamMessage(ctx, conn, "runner.rejected", message.ID, map[string]any{
					"runner_id": enrollment.RunnerID,
					"reason":    "runner directory is not configured",
				}); err != nil {
					return err
				}
				continue
			}
			select {
			case jobs <- enrollment:
				if err := r.writeStreamMessage(ctx, conn, "runner.accepted", message.ID, map[string]any{
					"runner_id": enrollment.RunnerID,
				}); err != nil {
					return err
				}
			default:
				if err := r.writeStreamMessage(ctx, conn, "runner.rejected", message.ID, map[string]any{
					"runner_id": enrollment.RunnerID,
					"reason":    "agent is busy",
				}); err != nil {
					return err
				}
			}
		case "job.offer":
			var offer JobOffer
			if err := json.Unmarshal(message.Payload, &offer); err != nil || offer.JobID <= 0 {
				continue
			}
			if ok, reason := r.acceptOffer(offer); ok {
				if err := r.writeStreamMessage(ctx, conn, "job.accepted", message.ID, map[string]any{
					"job_id": offer.JobID,
				}); err != nil {
					r.withdrawOffer(offer.JobID)
					return err
				}
			} else {
				if err := r.writeStreamMessage(ctx, conn, "job.rejected", message.ID, map[string]any{
					"job_id": offer.JobID,
					"reason": reason,
				}); err != nil {
					return err
				}
			}
		case "job.confirmed":
			var ack struct {
				JobID int64 `json:"job_id"`
			}
			if err := json.Unmarshal(message.Payload, &ack); err != nil || ack.JobID <= 0 {
				continue
			}
			if !r.confirmOffer(ack.JobID) {
				r.logger().Warn("job confirmation arrived too late", "job", ack.JobID)
			}
		case "job.withdrawn":
			var ack struct {
				JobID int64 `json:"job_id"`
			}
			if err := json.Unmarshal(message.Payload, &ack); err != nil || ack.JobID <= 0 {
				continue
			}
			r.withdrawOffer(ack.JobID)
		}
	}
}

func (r *HostRunner) writeStreamMessage(ctx context.Context, conn *websocket.Conn, typ, id string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	body, err := json.Marshal(struct {
		Version int             `json:"v"`
		Type    string          `json:"type"`
		ID      string          `json:"id,omitempty"`
		Payload json.RawMessage `json:"payload"`
	}{Version: 1, Type: typ, ID: id, Payload: raw})
	if err != nil {
		return err
	}
	writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	return conn.Write(writeCtx, websocket.MessageText, body)
}
