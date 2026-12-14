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
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
)

const (
	defaultJobPollInterval  = 250 * time.Millisecond
	defaultJobStartTimeout  = 5 * time.Minute
	defaultOfferConfirmTime = 15 * time.Second
	runnerSlotsFile         = "runner_slots.json"
)

// JobOffer is one queued GitHub Actions job offered by the platform.
type JobOffer struct {
	JobID         int64    `json:"job_id"`
	GitHubJobID   int64    `json:"github_job_id"`
	RunID         int64    `json:"run_id"`
	Repository    string   `json:"repository"`
	RepositoryURL string   `json:"repository_url"`
	WorkflowName  string   `json:"workflow_name"`
	JobName       string   `json:"job_name"`
	Labels        []string `json:"labels"`
}

// JobPrepare is the registration material returned after an agent accepts.
type JobPrepare struct {
	JobID             int64    `json:"job_id"`
	GitHubJobID       int64    `json:"github_job_id"`
	Repository        string   `json:"repository"`
	RepositoryURL     string   `json:"repository_url"`
	Labels            []string `json:"labels"`
	RegistrationToken string   `json:"registration_token"`
	ExpiresAt         string   `json:"expires_at"`
}

// JobLedgerEvent is one execution event reported to the platform.
type JobLedgerEvent struct {
	Event      string `json:"event"`
	RunnerName string `json:"runner_name"`
	Result     string `json:"result,omitempty"`
	Message    string `json:"message,omitempty"`
	OccurredAt string `json:"occurred_at,omitempty"`
	EventKey   string `json:"event_key"`
}

func (c *HostClient) PrepareJob(ctx context.Context, token string, jobID int64) (JobPrepare, error) {
	endpoint := c.endpoint("/api/v1/agents/jobs/" + strconv.FormatInt(jobID, 10) + "/prepare")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return JobPrepare{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.apiClient().Do(req)
	if err != nil {
		return JobPrepare{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return JobPrepare{}, ErrAgentRevoked
	}
	if resp.StatusCode != http.StatusOK {
		message, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return JobPrepare{}, statusError{status: resp.StatusCode, message: strings.TrimSpace(string(message))}
	}
	var prepare JobPrepare
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&prepare); err != nil {
		return JobPrepare{}, err
	}
	if prepare.JobID != jobID || prepare.RegistrationToken == "" || prepare.RepositoryURL == "" {
		return JobPrepare{}, errors.New("prepare: incomplete response")
	}
	return prepare, nil
}

func (c *HostClient) ReportJobEvent(ctx context.Context, token string, jobID int64, event JobLedgerEvent) error {
	body, err := json.Marshal(event)
	if err != nil {
		return err
	}
	endpoint := c.endpoint("/api/v1/agents/jobs/" + strconv.FormatInt(jobID, 10) + "/events")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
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
	Configured bool
	active     bool
	runner     Runner
}

type slotState struct {
	Slots []slotStateEntry `json:"slots"`
}

type slotStateEntry struct {
	Index      int    `json:"index"`
	Name       string `json:"name"`
	Key        string `json:"key"`
	Configured bool   `json:"configured"`
}

type pendingJob struct {
	offer    JobOffer
	slot     *runnerSlot
	timer    *time.Timer
	released bool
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

func (r *HostRunner) jobStartTimeout() time.Duration {
	if r.JobStartTimeout > 0 {
		return r.JobStartTimeout
	}
	return defaultJobStartTimeout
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
			slot.Configured = entry.Configured
		}
	}
	if r.pending == nil {
		r.pending = map[int64]*pendingJob{}
	}
	return r.saveSlotsLocked()
}

func (r *HostRunner) saveSlotsLocked() error {
	if r.StateDir == "" {
		return nil
	}
	state := slotState{Slots: make([]slotStateEntry, 0, len(r.jobSlots))}
	for _, slot := range r.jobSlots {
		state.Slots = append(state.Slots, slotStateEntry{
			Index: slot.Index, Name: slot.Name, Key: slot.Key, Configured: slot.Configured,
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

func (r *HostRunner) slotNames() []string {
	r.slotsMu.Lock()
	defer r.slotsMu.Unlock()
	names := make([]string, 0, len(r.jobSlots))
	for _, slot := range r.jobSlots {
		names = append(names, slot.Name)
	}
	return names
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

// acceptOffer reserves one slot for the offered job. It returns false with the
// reason when the agent is busy or no slot can serve the repository.
func (r *HostRunner) acceptOffer(offer JobOffer) (bool, string) {
	if r.RunnerDir == "" {
		return false, "runner directory is not configured"
	}
	if !r.servesLabels(offer.Labels) {
		return false, "labels are not served by this agent"
	}
	key := offer.Repository + "|" + strings.Join(offer.Labels, ",")
	r.jobMu.Lock()
	defer r.jobMu.Unlock()
	if r.pending == nil {
		r.pending = map[int64]*pendingJob{}
	}
	if len(r.pending)+r.activeJobs >= r.maxJobs() {
		return false, "agent is busy"
	}
	slot := r.reserveSlotLocked(key)
	if slot == nil {
		return false, "no runner slot is available for these labels"
	}
	r.pending[offer.JobID] = &pendingJob{offer: offer, slot: slot}
	r.pending[offer.JobID].timer = time.AfterFunc(defaultOfferConfirmTime, func() {
		r.withdrawOffer(offer.JobID)
	})
	return true, ""
}

func (r *HostRunner) servesLabels(labels []string) bool {
	available := map[string]bool{"self-hosted": true}
	available[normalizeRunnerLabel(runtime.GOOS)] = true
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

func (r *HostRunner) reserveSlotLocked(key string) *runnerSlot {
	r.slotsMu.Lock()
	defer r.slotsMu.Unlock()
	for _, slot := range r.jobSlots {
		if slot.Key == key && !slot.active {
			slot.active = true
			return slot
		}
	}
	for _, slot := range r.jobSlots {
		if slot.Key == "" {
			slot.Key = key
			slot.active = true
			_ = r.saveSlotsLocked()
			return slot
		}
	}
	return nil
}

func (r *HostRunner) withdrawOffer(jobID int64) {
	r.jobMu.Lock()
	pending, ok := r.pending[jobID]
	if ok {
		delete(r.pending, jobID)
		if pending.timer != nil {
			pending.timer.Stop()
		}
	}
	r.jobMu.Unlock()
	if ok {
		r.releaseSlot(pending.slot)
	}
}

func (r *HostRunner) confirmOffer(jobID int64) bool {
	r.jobMu.Lock()
	pending, ok := r.pending[jobID]
	if ok {
		delete(r.pending, jobID)
		if pending.timer != nil {
			pending.timer.Stop()
		}
		r.activeJobs++
	}
	r.jobMu.Unlock()
	if !ok {
		return false
	}
	select {
	case r.work <- pending:
		return true
	default:
		r.activeJobs--
		r.releaseSlot(pending.slot)
		return false
	}
}

func (r *HostRunner) releasePendingOffers() {
	r.jobMu.Lock()
	pending := make([]*pendingJob, 0, len(r.pending))
	for jobID, job := range r.pending {
		if job.timer != nil {
			job.timer.Stop()
		}
		pending = append(pending, job)
		delete(r.pending, jobID)
	}
	r.jobMu.Unlock()
	for _, job := range pending {
		r.releaseSlot(job.slot)
	}
}

func (r *HostRunner) releaseSlot(slot *runnerSlot) {
	if slot == nil {
		return
	}
	r.slotsMu.Lock()
	slot.active = false
	r.slotsMu.Unlock()
}

func (r *HostRunner) consumeJobs(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case pending := <-r.work:
			go r.runOfferedJob(ctx, pending)
		}
	}
}

func (r *HostRunner) finishPendingJob(pending *pendingJob) {
	r.jobMu.Lock()
	if pending.released {
		r.jobMu.Unlock()
		return
	}
	pending.released = true
	if r.activeJobs > 0 {
		r.activeJobs--
	}
	r.jobMu.Unlock()
	r.releaseSlot(pending.slot)
}

func (r *HostRunner) runOfferedJob(ctx context.Context, pending *pendingJob) {
	defer r.finishPendingJob(pending)
	offer := pending.offer
	slot := pending.slot
	prepareCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	prepare, err := r.Client.PrepareJob(prepareCtx, r.agentToken, offer.JobID)
	cancel()
	if err != nil {
		r.reportJobEvent(ctx, offer.JobID, JobLedgerEvent{
			Event: "failed", RunnerName: slot.Name, Message: "prepare failed: " + err.Error(),
			EventKey: jobEventKey(offer.JobID, "failed"), OccurredAt: time.Now().UTC().Format(time.RFC3339),
		})
		return
	}
	if !slot.Configured {
		configureCtx, configureCancel := context.WithTimeout(ctx, 5*time.Minute)
		err = r.configureSlot(configureCtx, slot, prepare)
		configureCancel()
		if err != nil {
			r.reportJobEvent(ctx, offer.JobID, JobLedgerEvent{
				Event: "failed", RunnerName: slot.Name, Message: "configure failed: " + err.Error(),
				EventKey: jobEventKey(offer.JobID, "failed"), OccurredAt: time.Now().UTC().Format(time.RFC3339),
			})
			return
		}
	}
	r.reportJobEvent(ctx, offer.JobID, JobLedgerEvent{
		Event: "prepared", RunnerName: slot.Name,
		EventKey: jobEventKey(offer.JobID, "prepared"), OccurredAt: time.Now().UTC().Format(time.RFC3339),
	})

	jobCtx, jobCancel := context.WithCancel(ctx)
	defer jobCancel()
	cursor := r.runnerLogCursor(slot.Dir)
	runnerDone := make(chan error, 1)
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				runnerDone <- fmt.Errorf("runner panic: %v", recovered)
			}
		}()
		runnerDone <- r.runnerFor(slot).Run(jobCtx)
	}()

	result, err := r.watchRunner(jobCtx, slot, offer, runnerDone, cursor)
	if err != nil {
		r.reportJobEvent(ctx, offer.JobID, JobLedgerEvent{
			Event: "failed", RunnerName: slot.Name, Message: err.Error(),
			EventKey: jobEventKey(offer.JobID, "failed"), OccurredAt: time.Now().UTC().Format(time.RFC3339),
		})
		return
	}
	jobCancel()
	r.finishPendingJob(pending)
	r.reportJobEvent(ctx, offer.JobID, JobLedgerEvent{
		Event: "finished", RunnerName: slot.Name, Result: result,
		EventKey: jobEventKey(offer.JobID, "finished"), OccurredAt: time.Now().UTC().Format(time.RFC3339),
	})
}

func (r *HostRunner) configureSlot(ctx context.Context, slot *runnerSlot, prepare JobPrepare) error {
	labels := r.Labels
	if len(labels) == 0 {
		labels = prepare.Labels
	}
	if err := r.runnerFor(slot).Configure(ctx, prepare.RepositoryURL, prepare.RegistrationToken, strings.Join(labels, ",")); err != nil {
		return err
	}
	r.slotsMu.Lock()
	slot.Configured = true
	_ = r.saveSlotsLocked()
	r.slotsMu.Unlock()
	return nil
}

type runnerLogCursor struct {
	path    string
	offset  int64
	partial string
}

// runnerLogCursor records the current end of the newest runner log, so the
// watcher ignores completion lines from earlier jobs.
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

func (r *HostRunner) watchRunner(ctx context.Context, slot *runnerSlot, offer JobOffer, runnerDone <-chan error, cursor runnerLogCursor) (string, error) {
	deadline := time.Now().Add(r.jobStartTimeout())
	started := false
	ticker := time.NewTicker(r.jobPollInterval())
	defer ticker.Stop()
	for {
		lines := readRunnerLogLines(slot.Dir, &cursor.offset, &cursor.partial, &cursor.path)
		for _, line := range lines {
			if name, ok := runnerJobStarted(line); ok {
				if !started {
					started = true
					r.reportJobEvent(ctx, offer.JobID, JobLedgerEvent{
						Event: "started", RunnerName: slot.Name, Message: name,
						EventKey: jobEventKey(offer.JobID, "started"), OccurredAt: time.Now().UTC().Format(time.RFC3339),
					})
				}
				continue
			}
			if result, ok := runnerJobFinished(line); ok {
				return result, nil
			}
		}
		if !started && time.Now().After(deadline) {
			return "", errors.New("job did not start in the runner log")
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case err := <-runnerDone:
			if err != nil {
				return "", fmt.Errorf("runner exited: %w", err)
			}
			return "", errors.New("runner exited before reporting the job")
		case <-ticker.C:
		}
	}
}

func (r *HostRunner) reportJobEvent(ctx context.Context, jobID int64, event JobLedgerEvent) {
	if r.Client == nil || r.agentToken == "" {
		return
	}
	reportCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := r.Client.ReportJobEvent(reportCtx, r.agentToken, jobID, event); err != nil {
		r.logger().Warn("job ledger report failed", "job", jobID, "event", event.Event, "error", err)
	}
}

func jobEventKey(jobID int64, event string) string {
	return fmt.Sprintf("%d:%s", jobID, event)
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

func readRunnerLogLines(dir string, offset *int64, partial *string, current *string) []string {
	matches, err := filepath.Glob(filepath.Join(dir, "_diag", "Runner_*.log"))
	if err != nil || len(matches) == 0 {
		return nil
	}
	sort.Strings(matches)
	path := matches[len(matches)-1]
	if path != *current {
		*current = path
		*offset = 0
		*partial = ""
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil
	}
	if info.Size() < *offset {
		*offset = 0
		*partial = ""
	}
	handle, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer handle.Close()
	if _, err := handle.Seek(*offset, io.SeekStart); err != nil {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(handle, 1<<20))
	if err != nil {
		return nil
	}
	*offset += int64(len(raw))
	text := *partial + string(raw)
	parts := strings.Split(text, "\n")
	if len(parts) > 0 && !strings.HasSuffix(text, "\n") {
		*partial = parts[len(parts)-1]
		parts = parts[:len(parts)-1]
	} else {
		*partial = ""
		if len(parts) > 0 {
			parts = parts[:len(parts)-1]
		}
	}
	return parts
}

func (r *HostRunner) sendHello(ctx context.Context, conn *websocket.Conn) error {
	payload := map[string]any{
		"labels":   r.Labels,
		"max_jobs": r.maxJobs(),
		"runners":  r.slotNames(),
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
