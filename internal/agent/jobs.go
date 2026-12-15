package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const (
	defaultJobPollInterval = 250 * time.Millisecond
	runnerSlotsFile        = "runner_slots.json"
	jobEventRetryDelay     = time.Second
	jobEventRetries        = 10
	runnerLogBatchLines    = 64
	runnerLogBatchBytes    = 8 << 10
	runnerLogLineMax       = 500
	runnerLogMaxPending    = 4096
	runnerLogRetryBase     = 200 * time.Millisecond
	runnerLogRetryMax      = 5 * time.Second
	slotRebindCooldown     = 2 * time.Minute
	slotRebindFailureDelay = 30 * time.Second
)

// CapacityRequest asks an agent to provide a number of runners for one
// repository and label set.
type CapacityRequest struct {
	Repository    string   `json:"repository"`
	RepositoryURL string   `json:"repository_url"`
	Labels        []string `json:"labels"`
	Desired       int      `json:"desired"`
}

// CapacityAck reports the number of runners the agent can serve.
type CapacityAck struct {
	Repository string   `json:"repository"`
	Labels     []string `json:"labels"`
	Count      int      `json:"count"`
	Runners    []string `json:"runners,omitempty"`
	Reason     string   `json:"reason,omitempty"`
}

// RunnerPrepare is the registration material for one runner.
type RunnerPrepare struct {
	Repository        string   `json:"repository"`
	RepositoryURL     string   `json:"repository_url"`
	Labels            []string `json:"labels"`
	RegistrationToken string   `json:"registration_token"`
	ExpiresAt         string   `json:"expires_at"`
}

// RunnerEvent reports a runner lifecycle change to the platform.
type RunnerEvent struct {
	RunnerName string   `json:"runner_name"`
	Repository string   `json:"repository"`
	Labels     []string `json:"labels"`
	Event      string   `json:"event"`
	Message    string   `json:"message,omitempty"`
}

// RunnerJobEvent reports a local job start or finish for a runner.
type RunnerJobEvent struct {
	RunnerName string `json:"runner_name"`
	Event      string `json:"event"`
	Result     string `json:"result,omitempty"`
	Message    string `json:"message,omitempty"`
	OccurredAt string `json:"occurred_at"`
	EventKey   string `json:"event_key"`
}

func (c *HostClient) PrepareRunner(ctx context.Context, token, repository string, labels []string) (RunnerPrepare, error) {
	body, err := json.Marshal(map[string]any{"repository": repository, "labels": labels})
	if err != nil {
		return RunnerPrepare{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.endpoint("/api/v1/agents/runners/prepare"), bytes.NewReader(body))
	if err != nil {
		return RunnerPrepare{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.apiClient().Do(req)
	if err != nil {
		return RunnerPrepare{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return RunnerPrepare{}, ErrAgentRevoked
	}
	if resp.StatusCode != http.StatusOK {
		message, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return RunnerPrepare{}, statusError{status: resp.StatusCode, message: strings.TrimSpace(string(message))}
	}
	var prepare RunnerPrepare
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&prepare); err != nil {
		return RunnerPrepare{}, err
	}
	if prepare.RepositoryURL == "" || prepare.RegistrationToken == "" {
		return RunnerPrepare{}, errors.New("prepare: incomplete response")
	}
	return prepare, nil
}

func (c *HostClient) ReportRunnerEvent(ctx context.Context, token string, event RunnerEvent) error {
	return c.postRunnerJSON(ctx, token, "/api/v1/agents/runners/events", event)
}

func (c *HostClient) ReportRunnerJob(ctx context.Context, token string, event RunnerJobEvent) error {
	return c.postRunnerJSON(ctx, token, "/api/v1/agents/runners/jobs", event)
}

// RunnerLogBatch is one incremental slice of a runner log file.
type RunnerLogBatch struct {
	RunnerName  string   `json:"runner_name"`
	LogFile     string   `json:"log_file"`
	StartOffset int64    `json:"start_offset"`
	Lines       []string `json:"lines"`
}

func (c *HostClient) ReportRunnerLogs(ctx context.Context, token string, batch RunnerLogBatch) error {
	return c.postRunnerJSON(ctx, token, "/api/v1/agents/runners/logs", batch)
}

func (c *HostClient) RemoveRunner(ctx context.Context, token, runnerName, repository, reason string) error {
	return c.postRunnerJSON(ctx, token, "/api/v1/agents/runners/remove", map[string]any{
		"runner_name": runnerName,
		"repository":  repository,
		"reason":      reason,
	})
}

func (c *HostClient) postRunnerJSON(ctx context.Context, token, path string, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint(path), bytes.NewReader(body))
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

type runnerSlot struct {
	Index      int
	Dir        string
	Name       string
	Key        string
	Repository string
	Labels     []string
	Configured bool

	rebinding   bool
	lastRebind  time.Time
	rebindAfter time.Time

	mu           sync.Mutex
	running      bool
	stopping     bool
	jobActive    bool
	stopAfterJob bool
	cancel       context.CancelFunc
	runner       Runner
}

type runnerPool struct {
	Key        string
	Repository string
	Labels     []string
	Slots      []*runnerSlot
}

type slotState struct {
	Slots []slotStateEntry `json:"slots"`
}

type slotStateEntry struct {
	Index      int    `json:"index"`
	Name       string `json:"name"`
	Key        string `json:"key"`
	Repository string `json:"repository"`
	Labels     string `json:"labels"`
	Configured bool   `json:"configured"`
}

func (r *HostRunner) maxJobs() int {
	if r.MaxJobs <= 0 {
		return 1
	}
	if r.MaxJobs > 64 {
		return 64
	}
	return r.MaxJobs
}

func (r *HostRunner) jobPollInterval() time.Duration {
	if r.JobPoll > 0 {
		return r.JobPoll
	}
	return defaultJobPollInterval
}

// runnerReady reports whether this host can run jobs and why not. A custom
// Runner or RunnerFactory bypasses the on-disk actions runner check.
func (r *HostRunner) runnerReady() (bool, string) {
	if r.RunnerDir == "" {
		return false, "runner directory is not configured"
	}
	if r.Runner != nil || r.RunnerFactory != nil {
		return true, ""
	}
	configName, runName := "config.sh", "run.sh"
	if runtime.GOOS == "windows" {
		configName, runName = "config.cmd", "run.cmd"
	}
	dir := r.slotDir(0)
	if _, err := os.Stat(filepath.Join(dir, configName)); err != nil {
		return false, "actions runner is not installed in " + dir + "; run the install script or pass --runner-dir"
	}
	if _, err := os.Stat(filepath.Join(dir, runName)); err != nil {
		return false, "actions runner is incomplete in " + dir + "; run the install script or pass --runner-dir"
	}
	return true, ""
}

func (r *HostRunner) slotDir(index int) string {
	if r.maxJobs() == 1 {
		return r.RunnerDir
	}
	return filepath.Join(r.RunnerDir, strconv.Itoa(index+1))
}

func (r *HostRunner) initJobPool(agentID int64) error {
	r.slotsMu.Lock()
	defer r.slotsMu.Unlock()
	r.jobSlots = make([]*runnerSlot, 0, r.maxJobs())
	r.pools = map[string]*runnerPool{}
	for i := 0; i < r.maxJobs(); i++ {
		r.jobSlots = append(r.jobSlots, &runnerSlot{
			Index: i,
			Dir:   r.slotDir(i),
			Name:  fmt.Sprintf("labic-%d-%d", agentID, i+1),
		})
	}
	if r.StateDir == "" {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(r.StateDir, runnerSlotsFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil {
		var state slotState
		if err := json.Unmarshal(raw, &state); err != nil {
			return fmt.Errorf("parse runner slots: %w", err)
		}
		for _, entry := range state.Slots {
			if entry.Index < 0 || entry.Index >= len(r.jobSlots) {
				continue
			}
			slot := r.jobSlots[entry.Index]
			if entry.Name != "" {
				slot.Name = entry.Name
			}
			slot.Key = entry.Key
			slot.Repository = entry.Repository
			slot.Labels = splitLabels(entry.Labels)
			slot.Configured = entry.Configured
			if slot.Key == "" && slot.Repository != "" {
				slot.Key = poolKeyAgent(slot.Repository, slot.Labels)
			}
			if slot.Repository == "" && slot.Key != "" {
				repository, labelsText, _ := strings.Cut(slot.Key, "|")
				slot.Repository = repository
				if len(slot.Labels) == 0 {
					slot.Labels = splitLabels(labelsText)
				}
			}
			if slot.Key != "" {
				r.poolLocked(slot.Key, slot.Repository, slot.Labels)
			}
		}
	}
	return r.saveSlotsLocked()
}

func (r *HostRunner) poolLocked(key, repository string, labels []string) *runnerPool {
	pool := r.pools[key]
	if pool == nil {
		pool = &runnerPool{Key: key, Repository: repository, Labels: labels}
		r.pools[key] = pool
	}
	return pool
}

func (r *HostRunner) saveSlotsLocked() error {
	if r.StateDir == "" {
		return nil
	}
	state := slotState{Slots: make([]slotStateEntry, 0, len(r.jobSlots))}
	for _, slot := range r.jobSlots {
		state.Slots = append(state.Slots, slotStateEntry{
			Index: slot.Index, Name: slot.Name, Key: slot.Key,
			Repository: slot.Repository, Labels: strings.Join(slot.Labels, ","),
			Configured: slot.Configured,
		})
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	path := filepath.Join(r.StateDir, runnerSlotsFile)
	if err := os.MkdirAll(r.StateDir, 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (r *HostRunner) runnerFor(slot *runnerSlot) Runner {
	if slot.runner != nil {
		return slot.runner
	}
	if r.RunnerFactory != nil {
		slot.runner = r.RunnerFactory(slot.Dir)
		return slot.runner
	}
	slot.runner = &ShellRunner{Dir: slot.Dir, WorkDir: r.WorkDir, Name: slot.Name, Out: r.Out}
	return slot.runner
}

func poolKeyAgent(repository string, labels []string) string {
	return repository + "|" + strings.Join(labels, ",")
}

func (r *HostRunner) servesLabels(labels []string) bool {
	available := map[string]bool{"self-hosted": true}
	osLabel := normalizeRunnerLabel(runtime.GOOS)
	available[osLabel] = true
	if osLabel == "darwin" || osLabel == "macos" {
		available["darwin"] = true
		available["macos"] = true
	}
	arch := runtime.GOARCH
	switch arch {
	case "amd64":
		arch = "x64"
	case "aarch64":
		arch = "arm64"
	}
	available[normalizeRunnerLabel(arch)] = true
	for _, label := range r.Labels {
		available[normalizeRunnerLabel(label)] = true
	}
	for _, label := range labels {
		if !available[normalizeRunnerLabel(label)] {
			return false
		}
	}
	return true
}

func normalizeRunnerLabel(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	var b strings.Builder
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		case r == ' ' || r == '_' || r == '.':
			b.WriteByte('-')
		}
	}
	return b.String()
}

// applyCapacity reconciles the runner count for one repository and label set.
// The agent never binds a runner to a specific job; GitHub assigns the queued
// job to a matching runner.
func (r *HostRunner) applyCapacity(runCtx context.Context, req CapacityRequest) CapacityAck {
	labels := normalizeLabels(req.Labels)
	ack := CapacityAck{Repository: req.Repository, Labels: labels}
	if ok, reason := r.runnerReady(); !ok {
		ack.Reason = reason
		return ack
	}
	if !r.servesLabels(labels) {
		ack.Reason = "labels are not served by this agent"
		return ack
	}
	target := req.Desired
	if target < 0 {
		target = 0
	}
	if target > r.maxJobs() {
		target = r.maxJobs()
	}
	key := poolKeyAgent(req.Repository, labels)
	start := []*runnerSlot{}
	var stop []*runnerSlot

	r.slotsMu.Lock()
	pool := r.poolLocked(key, req.Repository, labels)
	active := pool.Slots
	now := time.Now()
	rebinds := []rebindPlan{}
	if target > len(active) {
		for _, slot := range r.jobSlots {
			if len(active) >= target {
				break
			}
			if slot.Key == key && !containsSlot(active, slot) {
				active = append(active, slot)
				continue
			}
			if slot.Key == "" {
				slot.Key = key
				slot.Repository = req.Repository
				slot.Labels = labels
				active = append(active, slot)
				continue
			}
			if slot.Key == key || !r.slotIdleForRebindLocked(slot, now) {
				continue
			}
			oldPool := r.pools[slot.Key]
			if oldPool != nil && len(oldPool.Slots) > 0 {
				continue
			}
			slot.rebinding = true
			rebinds = append(rebinds, rebindPlan{slot: slot, oldKey: slot.Key, oldRepository: slot.Repository})
			active = append(active, slot)
		}
	}
	if target < len(active) {
		stop = append(stop, active[target:]...)
		active = active[:target]
	}
	pool.Slots = active
	_ = r.saveSlotsLocked()
	r.slotsMu.Unlock()

	for _, plan := range rebinds {
		if err := r.rebindSlot(runCtx, plan, key, req.Repository, labels); err != nil {
			r.logger().Warn("slot rebind failed", "runner", plan.slot.Name, "from", plan.oldRepository, "to", req.Repository, "error", err)
			r.slotsMu.Lock()
			pool.Slots = removeSlot(pool.Slots, plan.slot)
			plan.slot.rebinding = false
			plan.slot.rebindAfter = time.Now().Add(slotRebindFailureDelay)
			_ = r.saveSlotsLocked()
			r.slotsMu.Unlock()
		}
	}
	for _, slot := range active {
		if slotRunning(slot) {
			continue
		}
		if len(start) < target && containsSlot(pool.Slots, slot) {
			start = append(start, slot)
		}
	}
	for _, slot := range start {
		if err := r.startSlot(runCtx, slot); err != nil {
			ack.Reason = err.Error()
			r.slotsMu.Lock()
			pool.Slots = removeSlot(pool.Slots, slot)
			r.slotsMu.Unlock()
		}
	}
	for _, slot := range stop {
		r.stopSlot(slot, false)
	}

	r.slotsMu.Lock()
	active = pool.Slots
	r.slotsMu.Unlock()
	ack.Count = len(active)
	for _, slot := range active {
		ack.Runners = append(ack.Runners, slot.Name)
	}
	return ack
}

type rebindPlan struct {
	slot          *runnerSlot
	oldKey        string
	oldRepository string
}

func (r *HostRunner) rebindCooldown() time.Duration {
	if r.RebindCooldown > 0 {
		return r.RebindCooldown
	}
	return slotRebindCooldown
}

// slotIdleForRebindLocked reports whether a bound slot can move to another
// pool. The caller holds slotsMu.
func (r *HostRunner) slotIdleForRebindLocked(slot *runnerSlot, now time.Time) bool {
	if slot.rebinding {
		return false
	}
	if !slot.lastRebind.IsZero() && now.Sub(slot.lastRebind) < r.rebindCooldown() {
		return false
	}
	if !slot.rebindAfter.IsZero() && now.Before(slot.rebindAfter) {
		return false
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	return !slot.running && !slot.stopping && !slot.jobActive && !slot.stopAfterJob
}

func (r *HostRunner) rebindSlot(runCtx context.Context, plan rebindPlan, key, repository string, labels []string) error {
	removeCtx, cancel := context.WithTimeout(runCtx, 20*time.Second)
	err := r.Client.RemoveRunner(removeCtx, r.agentToken, plan.slot.Name, plan.oldRepository, "rebalance")
	cancel()
	if err != nil {
		return err
	}
	r.slotsMu.Lock()
	plan.slot.Key = key
	plan.slot.Repository = repository
	plan.slot.Labels = labels
	plan.slot.Configured = false
	plan.slot.rebinding = false
	plan.slot.lastRebind = time.Now()
	plan.slot.rebindAfter = time.Time{}
	_ = r.saveSlotsLocked()
	r.slotsMu.Unlock()
	return nil
}

func containsSlot(slots []*runnerSlot, want *runnerSlot) bool {
	for _, slot := range slots {
		if slot == want {
			return true
		}
	}
	return false
}

func removeSlot(slots []*runnerSlot, want *runnerSlot) []*runnerSlot {
	out := slots[:0]
	for _, slot := range slots {
		if slot != want {
			out = append(out, slot)
		}
	}
	return out
}

func slotRunning(slot *runnerSlot) bool {
	slot.mu.Lock()
	defer slot.mu.Unlock()
	return slot.running
}

func (r *HostRunner) startSlot(runCtx context.Context, slot *runnerSlot) error {
	slot.mu.Lock()
	if slot.running {
		slot.mu.Unlock()
		return nil
	}
	repository := slot.Repository
	labels := slot.Labels
	slot.mu.Unlock()

	if !slot.Configured {
		prepareCtx, cancel := context.WithTimeout(runCtx, 30*time.Second)
		prepare, err := r.Client.PrepareRunner(prepareCtx, r.agentToken, repository, labels)
		cancel()
		if err != nil {
			r.reportRunnerEvent(runCtx, slot, "failed", "prepare failed: "+err.Error())
			return err
		}
		configureCtx, cancel := context.WithTimeout(runCtx, 5*time.Minute)
		err = r.runnerFor(slot).Configure(configureCtx, prepare.RepositoryURL, prepare.RegistrationToken, strings.Join(labels, ","))
		cancel()
		if err != nil {
			r.reportRunnerEvent(runCtx, slot, "failed", "configure failed: "+err.Error())
			return err
		}
		r.slotsMu.Lock()
		slot.Configured = true
		_ = r.saveSlotsLocked()
		r.slotsMu.Unlock()
	}

	cursor := r.runnerLogCursor(slot.Dir)
	slotCtx, cancel := context.WithCancel(runCtx)
	slot.mu.Lock()
	slot.cancel = cancel
	slot.running = true
	slot.stopping = false
	slot.mu.Unlock()
	r.reportRunnerEvent(runCtx, slot, "started", "")
	go r.watchSlot(slotCtx, slot, cursor)
	go func() {
		err := r.runnerFor(slot).Run(slotCtx)
		slot.mu.Lock()
		slot.running = false
		stopping := slot.stopping
		slot.stopping = false
		slot.mu.Unlock()
		if err != nil && !stopping && slotCtx.Err() == nil {
			r.reportRunnerEvent(runCtx, slot, "failed", "runner exited: "+err.Error())
		} else {
			r.reportRunnerEvent(runCtx, slot, "stopped", "")
		}
	}()
	return nil
}

func (r *HostRunner) stopSlot(slot *runnerSlot, immediate bool) {
	slot.mu.Lock()
	if !slot.running && !slot.jobActive {
		slot.mu.Unlock()
		return
	}
	if slot.jobActive && !immediate {
		slot.stopAfterJob = true
		slot.mu.Unlock()
		return
	}
	slot.stopping = true
	slot.stopAfterJob = false
	cancel := slot.cancel
	slot.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (r *HostRunner) stopAllSlots() {
	r.slotsMu.Lock()
	slots := append([]*runnerSlot(nil), r.jobSlots...)
	r.slotsMu.Unlock()
	for _, slot := range slots {
		r.stopSlot(slot, true)
	}
}

func (r *HostRunner) watchSlot(ctx context.Context, slot *runnerSlot, cursor runnerLogCursor) {
	ticker := time.NewTicker(r.jobPollInterval())
	defer ticker.Stop()
	pending := []runnerLogEntry{}
	var retryAt time.Time
	backoff := time.Duration(0)

	flush := func(flushCtx context.Context) bool {
		if len(pending) == 0 {
			return true
		}
		first := pending[0]
		lines := make([]string, 0, runnerLogBatchLines)
		total := 0
		count := 0
		for count < len(pending) && count < runnerLogBatchLines {
			text := truncateRunnerLogLine(redactRunnerLogLine(pending[count].Text))
			if count > 0 && total+len(text) > runnerLogBatchBytes {
				break
			}
			lines = append(lines, text)
			total += len(text)
			count++
		}
		sendCtx, cancel := context.WithTimeout(flushCtx, 10*time.Second)
		err := r.Client.ReportRunnerLogs(sendCtx, r.agentToken, RunnerLogBatch{
			RunnerName: slot.Name, LogFile: first.File, StartOffset: first.Offset, Lines: lines,
		})
		cancel()
		if err != nil {
			if errors.Is(err, ErrAgentRevoked) {
				pending = nil
				return true
			}
			r.logger().Warn("runner log batch failed", "runner", slot.Name, "error", err)
			if backoff == 0 {
				backoff = runnerLogRetryBase
			} else if backoff < runnerLogRetryMax {
				backoff *= 2
				if backoff > runnerLogRetryMax {
					backoff = runnerLogRetryMax
				}
			}
			retryAt = time.Now().Add(backoff)
			return false
		}
		backoff = 0
		pending = pending[count:]
		return true
	}

	flushAll := func(flushCtx context.Context) {
		for len(pending) > 0 {
			before := len(pending)
			if !flush(flushCtx) {
				return
			}
			if len(pending) == before {
				return
			}
		}
	}

	for {
		entries := readRunnerLogEntries(slot.Dir, &cursor)
		stopAfter := false
		for _, entry := range entries {
			if name, ok := runnerJobStarted(entry.Text); ok {
				slot.mu.Lock()
				slot.jobActive = true
				slot.mu.Unlock()
				r.reportRunnerJob(ctx, slot, "started", "", name)
				continue
			}
			if result, ok := runnerJobFinished(entry.Text); ok {
				slot.mu.Lock()
				slot.jobActive = false
				stopAfter = slot.stopAfterJob
				slot.stopAfterJob = false
				slot.mu.Unlock()
				r.reportRunnerJob(ctx, slot, "finished", result, "")
			}
		}
		if len(entries) > 0 {
			pending = append(pending, entries...)
			if len(pending) > runnerLogMaxPending {
				r.logger().Warn("runner log queue overflow, dropping oldest lines", "runner", slot.Name, "dropped", len(pending)-runnerLogMaxPending)
				pending = pending[len(pending)-runnerLogMaxPending:]
			}
		}
		if len(pending) > 0 && !time.Now().Before(retryAt) {
			flushAll(ctx)
		}
		if stopAfter {
			r.stopSlot(slot, true)
			return
		}
		select {
		case <-ctx.Done():
			if len(pending) > 0 && !errors.Is(ctx.Err(), context.Canceled) {
				flushAll(ctx)
			}
			return
		case <-ticker.C:
		}
	}
}

func (r *HostRunner) reportRunnerJob(ctx context.Context, slot *runnerSlot, event, result, jobName string) {
	eventKey := fmt.Sprintf("%s:%s:%d", slot.Name, event, time.Now().UnixNano())
	payload := RunnerJobEvent{
		RunnerName: slot.Name,
		Event:      event,
		Result:     result,
		Message:    jobName,
		OccurredAt: time.Now().UTC().Format(time.RFC3339),
		EventKey:   eventKey,
	}
	for attempt := 0; attempt < jobEventRetries; attempt++ {
		err := r.Client.ReportRunnerJob(ctx, r.agentToken, payload)
		if err == nil || errors.Is(err, ErrAgentRevoked) {
			return
		}
		var status statusError
		if !errors.As(err, &status) || status.status != http.StatusNotFound {
			r.logger().Warn("runner job event failed", "runner", slot.Name, "event", event, "error", err)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(jobEventRetryDelay):
		}
	}
	r.logger().Warn("runner job event was not accepted", "runner", slot.Name, "event", event)
}

func (r *HostRunner) reportRunnerEvent(_ context.Context, slot *runnerSlot, event, message string) {
	if r.Client == nil || r.agentToken == "" {
		return
	}
	reportCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := r.Client.ReportRunnerEvent(reportCtx, r.agentToken, RunnerEvent{
		RunnerName: slot.Name,
		Repository: slot.Repository,
		Labels:     slot.Labels,
		Event:      event,
		Message:    message,
	}); err != nil {
		r.logger().Warn("runner event failed", "runner", slot.Name, "event", event, "error", err)
	}
}

func (r *HostRunner) runnerLogCursor(dir string) runnerLogCursor {
	matches, err := filepath.Glob(filepath.Join(dir, "_diag", "Runner_*.log"))
	if err != nil || len(matches) == 0 {
		return runnerLogCursor{}
	}
	sort.Strings(matches)
	path := matches[len(matches)-1]
	info, err := os.Stat(path)
	if err != nil {
		return runnerLogCursor{}
	}
	return runnerLogCursor{path: path, offset: info.Size()}
}

type runnerLogCursor struct {
	path          string
	offset        int64
	partial       string
	partialOffset int64
}

func runnerJobStarted(line string) (string, bool) {
	const marker = "Running job: "
	index := strings.Index(line, marker)
	if index < 0 {
		return "", false
	}
	name := strings.TrimSpace(line[index+len(marker):])
	return name, name != ""
}

func runnerJobFinished(line string) (string, bool) {
	const marker = "completed with result: "
	index := strings.Index(line, marker)
	if index < 0 {
		return "", false
	}
	result := strings.TrimSpace(line[index+len(marker):])
	switch strings.ToLower(result) {
	case "succeeded":
		return "success", true
	case "failed":
		return "failed", true
	case "cancelled":
		return "cancelled", true
	}
	if result == "" {
		return "", false
	}
	return strings.ToLower(result), true
}

type runnerLogEntry struct {
	Text   string
	File   string
	Offset int64
}

// readRunnerLogEntries returns complete new lines with their byte offset in the
// current runner log file.
func readRunnerLogEntries(dir string, cursor *runnerLogCursor) []runnerLogEntry {
	matches, err := filepath.Glob(filepath.Join(dir, "_diag", "Runner_*.log"))
	if err != nil || len(matches) == 0 {
		return nil
	}
	sort.Strings(matches)
	path := matches[len(matches)-1]
	if path != cursor.path {
		cursor.path = path
		cursor.offset = 0
		cursor.partial = ""
		cursor.partialOffset = 0
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil
	}
	if info.Size() < cursor.offset {
		cursor.offset = 0
		cursor.partial = ""
		cursor.partialOffset = 0
	}
	handle, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer handle.Close()
	if _, err := handle.Seek(cursor.offset, io.SeekStart); err != nil {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(handle, 1<<20))
	if err != nil {
		return nil
	}
	if len(raw) == 0 && cursor.partial == "" {
		return nil
	}
	base := cursor.offset
	if cursor.partial != "" {
		base = cursor.partialOffset
	}
	cursor.offset += int64(len(raw))
	combined := cursor.partial + string(raw)
	file := filepath.Base(path)
	entries := []runnerLogEntry{}
	pos := 0
	for {
		index := strings.IndexByte(combined[pos:], '\n')
		if index < 0 {
			break
		}
		text := strings.TrimSuffix(combined[pos:pos+index], "\r")
		entries = append(entries, runnerLogEntry{Text: text, File: file, Offset: base + int64(pos)})
		pos += index + 1
	}
	if pos < len(combined) {
		cursor.partial = combined[pos:]
		cursor.partialOffset = base + int64(pos)
	} else {
		cursor.partial = ""
		cursor.partialOffset = 0
	}
	return entries
}

func readRunnerLogLines(dir string, offset *int64, partial *string, current *string) []string {
	cursor := runnerLogCursor{path: *current, offset: *offset, partial: *partial}
	entries := readRunnerLogEntries(dir, &cursor)
	*offset = cursor.offset
	*partial = cursor.partial
	*current = cursor.path
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry.Text)
	}
	return out
}

var agentLogSecretPatterns = []struct {
	re   *regexp.Regexp
	repl string
}{
	{regexp.MustCompile(`gh[pousr]_[A-Za-z0-9_]{20,}`), "[redacted]"},
	{regexp.MustCompile(`github_pat_[A-Za-z0-9_]{20,}`), "[redacted]"},
	{regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9._~+/=-]{10,}`), "Bearer [redacted]"},
	{regexp.MustCompile(`(?i)\b(token|password|secret|api[_-]?key)\s*[:=]\s*[^\s"']+`), "${1}=[redacted]"},
}

func redactRunnerLogLine(line string) string {
	for _, pattern := range agentLogSecretPatterns {
		line = pattern.re.ReplaceAllString(line, pattern.repl)
	}
	return line
}

func truncateRunnerLogLine(line string) string {
	line = strings.ReplaceAll(line, "\r", "")
	if len(line) <= runnerLogLineMax {
		return line
	}
	cut := 0
	for index := range line {
		if index > runnerLogLineMax {
			break
		}
		cut = index
	}
	if cut == 0 {
		return line[:runnerLogLineMax]
	}
	return line[:cut] + "…"
}

func normalizeLabels(values []string) []string {
	out := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		label := normalizeRunnerLabel(value)
		if label == "" || seen[label] {
			continue
		}
		seen[label] = true
		out = append(out, label)
	}
	return out
}

func splitLabels(value string) []string {
	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func (r *HostRunner) sendHello(ctx context.Context, conn *websocket.Conn) error {
	type helloRunner struct {
		Name       string   `json:"name"`
		Repository string   `json:"repository"`
		Labels     []string `json:"labels"`
		State      string   `json:"state"`
	}
	r.slotsMu.Lock()
	runners := make([]helloRunner, 0, len(r.jobSlots))
	for _, slot := range r.jobSlots {
		if slot.Key == "" {
			continue
		}
		state := "stopped"
		if slotRunning(slot) {
			state = "running"
		}
		runners = append(runners, helloRunner{
			Name: slot.Name, Repository: slot.Repository, Labels: slot.Labels, State: state,
		})
	}
	r.slotsMu.Unlock()
	payload := map[string]any{
		"labels":   r.Labels,
		"max_jobs": r.maxJobs(),
		"runners":  runners,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	body, err := json.Marshal(struct {
		Version int             `json:"v"`
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	}{Version: 1, Type: "agent.hello", Payload: raw})
	if err != nil {
		return err
	}
	writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	return conn.Write(writeCtx, websocket.MessageText, body)
}
