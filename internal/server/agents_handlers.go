package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const maxAgentJSONBody = 16 << 10

var errUnsupportedMedia = errors.New("unsupported media type")

var runnerNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,63}$`)

// agentEnvelope is the WebSocket message shape. Version 1 is the only version
// this build speaks.
type agentEnvelope struct {
	Version int             `json:"v"`
	Type    string          `json:"type"`
	ID      string          `json:"id,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

type agentEnrollRequest struct {
	Token            string   `json:"token"`
	Name             string   `json:"name"`
	OS               string   `json:"os"`
	Arch             string   `json:"arch"`
	CPUModel         string   `json:"cpu_model"`
	CPUCores         int      `json:"cpu_cores"`
	MemoryTotalBytes int64    `json:"memory_total_bytes"`
	MemoryType       string   `json:"memory_type"`
	DiskType         string   `json:"disk_type"`
	DiskTotalBytes   int64    `json:"disk_total_bytes"`
	Labels           []string `json:"labels"`
	MaxJobs          int      `json:"max_jobs"`
}

type agentEnrollResponse struct {
	AgentID    int64  `json:"agent_id"`
	AgentToken string `json:"agent_token"`
}

type agentMetricsRequest struct {
	CPUPercent      float64 `json:"cpu_percent"`
	Load1           float64 `json:"load1"`
	MemoryUsedBytes int64   `json:"memory_used_bytes"`
	DiskUsedBytes   int64   `json:"disk_used_bytes"`
}

type agentJSON struct {
	ID               int64   `json:"id"`
	Name             string  `json:"name"`
	OS               string  `json:"os"`
	Arch             string  `json:"arch"`
	CPUModel         string  `json:"cpu_model"`
	CPUCores         int     `json:"cpu_cores"`
	MemoryTotalBytes int64   `json:"memory_total_bytes"`
	MemoryType       string  `json:"memory_type"`
	DiskType         string  `json:"disk_type"`
	DiskTotalBytes   int64   `json:"disk_total_bytes"`
	CPUPercent       float64 `json:"cpu_percent"`
	Load1            float64 `json:"load1"`
	MemoryUsedBytes  int64   `json:"memory_used_bytes"`
	DiskUsedBytes    int64   `json:"disk_used_bytes"`
	MemoryUsage      string  `json:"memory_usage"`
	DiskUsage        string  `json:"disk_usage"`
	MemoryPercent    float64 `json:"memory_percent"`
	DiskPercent      float64 `json:"disk_percent"`
	Tags             string  `json:"tags"`
	GroupID          *int64  `json:"group_id,omitempty"`
	GroupName        string  `json:"group_name"`
	Source           string  `json:"source"`
	Online           bool    `json:"online"`
	Busy             bool    `json:"busy"`
	Labels           string  `json:"labels"`
	MaxJobs          int     `json:"max_jobs"`
	ActiveJobs       int     `json:"active_jobs"`
	MetricsAt        string  `json:"metrics_at,omitempty"`
	LastSeenAt       string  `json:"last_seen_at,omitempty"`
	CreatedAt        string  `json:"created_at"`
}

type agentGroupJSON struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

func decodeAgentJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	if value := r.Header.Get("Content-Type"); value != "" {
		media, _, err := mime.ParseMediaType(value)
		if err != nil || media != "application/json" {
			return errUnsupportedMedia
		}
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxAgentJSONBody)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		if err == nil {
			return errors.New("unexpected trailing data")
		}
		return err
	}
	return nil
}

func writeAgentDecodeError(w http.ResponseWriter, err error) {
	var maxErr *http.MaxBytesError
	switch {
	case errors.Is(err, errUnsupportedMedia):
		writeJSONError(w, http.StatusUnsupportedMediaType, "content type must be application/json")
	case errors.As(err, &maxErr):
		writeJSONError(w, http.StatusRequestEntityTooLarge, "request body is too large")
	default:
		writeJSONError(w, http.StatusBadRequest, "invalid json body")
	}
}

// clientIP returns the address of the client. Behind trusted proxies it is the last address in X-Forwarded-For that is not a proxy: clients can send the header too, but only write entries before it.
func (s *Server) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || host == "" {
		return r.RemoteAddr
	}
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(hops) - 1; i >= 0 && s.trustedProxy(host); i-- {
		hop, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break
		}
		host = hop.Unmap().String()
	}
	return host
}

func (s *Server) trustedProxy(host string) bool {
	address, err := netip.ParseAddr(host)
	return err == nil && slices.ContainsFunc(s.cfg.TrustedProxies, func(network netip.Prefix) bool {
		return network.Contains(address.Unmap())
	})
}

func setRetryAfter(w http.ResponseWriter, retry time.Duration) {
	seconds := int(math.Ceil(retry.Seconds()))
	if seconds < 1 {
		seconds = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
}

func validateAgentProfile(req agentEnrollRequest) (string, error) {
	name := strings.TrimSpace(req.Name)
	if !machineNamePattern.MatchString(name) {
		return "", errors.New("name uses letters, digits, spaces, dots, dashes and underscores, up to 40 characters")
	}
	osName := strings.ToLower(strings.TrimSpace(req.OS))
	if osName == "" || len(osName) > 32 || labelValue(osName) != osName {
		return "", errors.New("os must be a short lowercase label")
	}
	if len(req.CPUModel) > 128 || len(req.MemoryType) > 32 || len(req.DiskType) > 32 {
		return "", errors.New("profile text is too long")
	}
	if req.CPUCores < 0 || req.CPUCores > 4096 {
		return "", errors.New("cpu_cores is out of range")
	}
	if req.MemoryTotalBytes < 0 || req.DiskTotalBytes < 0 {
		return "", errors.New("memory and disk totals must not be negative")
	}
	return name, nil
}

// labelValue mirrors the store sanitizer for short profile labels.
func labelValue(value string) string {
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
	if b.Len() == 0 {
		return "unknown"
	}
	return b.String()
}

func (s *Server) handleCreateAgentToken(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	if !s.validCSRF(r) {
		s.fail(w, r, http.StatusForbidden, "The form expired. Reload the page.")
		return
	}
	raw, err := randomToken()
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "Could not create the enrollment token.")
		return
	}
	ttl := s.cfg.Agents.EnrollTTL
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	ctx, cancel := contextWithTimeout(r, 5*time.Second)
	defer cancel()
	token, err := s.store.CreateAgentEnrollToken(ctx, user.ID, hashToken(raw), s.now().Add(ttl), "user")
	if err != nil {
		slog.Error("create agent token failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not create the enrollment token.")
		return
	}
	if err := s.store.AddAudit(ctx, user.ID, "agent_token_created", fmt.Sprintf("agent-token:%d", token.ID)); err != nil {
		slog.Warn("audit agent token failed", "error", err)
	}
	command := fmt.Sprintf("curl -fsSL %s/install.sh | sh -s -- --url %s --token %s --labels labic-linux-x64 --max-jobs 1", s.cfg.BaseURL, s.cfg.BaseURL, raw)
	commandWindows := fmt.Sprintf(`powershell -NoProfile -ExecutionPolicy Bypass -Command "irm %s/install.ps1 -OutFile $env:TEMP\labic-install.ps1; & $env:TEMP\labic-install.ps1 -Url %s -Token %s -Labels labic-linux-x64 -MaxJobs 1"`, s.cfg.BaseURL, s.cfg.BaseURL, raw)
	s.render(w, r, "agent", pageData{
		Status: http.StatusOK, User: &user, ActiveNav: "agents", CSRF: s.ensureCSRF(w, r),
		operatorPages: operatorPages{EnrollPage: &enrollView{Token: raw, Command: command, WindowsCommand: commandWindows, ExpiresAt: token.ExpiresAt}},
	})
}

func (s *Server) handleAgentEnroll(w http.ResponseWriter, r *http.Request) {
	if ok, retry := s.enrollLimiter.allow(s.clientIP(r)); !ok {
		setRetryAfter(w, retry)
		writeJSONError(w, http.StatusTooManyRequests, "too many enrollment attempts")
		return
	}
	var req agentEnrollRequest
	if err := decodeAgentJSON(w, r, &req); err != nil {
		writeAgentDecodeError(w, err)
		return
	}
	if req.Token == "" {
		writeJSONError(w, http.StatusBadRequest, "token is required")
		return
	}
	name, err := validateAgentProfile(req)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	now := s.now()
	ctx, cancel := contextWithTimeout(r, 5*time.Second)
	defer cancel()
	token, err := s.store.ConsumeAgentEnrollToken(ctx, hashToken(req.Token), now)
	switch {
	case errors.Is(err, store.ErrExpired):
		writeJSONError(w, http.StatusGone, "enrollment token expired")
		return
	case errors.Is(err, store.ErrUsed):
		writeJSONError(w, http.StatusUnauthorized, "enrollment token was already used")
		return
	case errors.Is(err, store.ErrNotFound):
		writeJSONError(w, http.StatusUnauthorized, "enrollment token is not valid")
		return
	case err != nil:
		slog.Error("consume agent token failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not enroll the agent")
		return
	}
	raw, err := randomToken()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not enroll the agent")
		return
	}
	memoryType := strings.TrimSpace(req.MemoryType)
	if memoryType == "" {
		memoryType = "unknown"
	}
	diskType := strings.TrimSpace(req.DiskType)
	if diskType == "" {
		diskType = "unknown"
	}
	maxJobs := req.MaxJobs
	if maxJobs <= 0 {
		maxJobs = 1
	}
	if maxJobs > 64 {
		writeJSONError(w, http.StatusBadRequest, "max_jobs must be between 1 and 64")
		return
	}
	agent := store.Agent{
		UserID:           token.UserID,
		Source:           token.Source,
		CloudAccountID:   token.CloudAccountID,
		InstanceName:     token.InstanceName,
		Name:             name,
		Tags:             store.AgentTags(req.OS, req.Arch, diskType, req.MemoryTotalBytes),
		Labels:           strings.Join(normalizeDispatchLabels(req.Labels), ","),
		MaxJobs:          maxJobs,
		OS:               strings.ToLower(strings.TrimSpace(req.OS)),
		Arch:             store.NormalizeArch(req.Arch),
		CPUModel:         strings.TrimSpace(req.CPUModel),
		CPUCores:         req.CPUCores,
		MemoryTotalBytes: req.MemoryTotalBytes,
		MemoryType:       memoryType,
		DiskType:         strings.TrimSpace(diskType),
		DiskTotalBytes:   req.DiskTotalBytes,
	}
	var created store.Agent
	if token.Source == "cloud" && token.CloudAccountID != nil && token.InstanceName != "" {
		created, err = s.store.ClaimCloudAgent(ctx, *token.CloudAccountID, token.InstanceName, agent, hashToken(raw))
		if errors.Is(err, store.ErrNotFound) {
			writeJSONError(w, http.StatusConflict, "no pending cloud host matches this enrollment token")
			return
		}
	} else {
		created, err = s.store.CreateAgent(ctx, agent, hashToken(raw))
	}
	if err != nil {
		slog.Error("create agent failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not enroll the agent")
		return
	}
	if err := s.store.AddAudit(ctx, created.UserID, "agent_enrolled", fmt.Sprintf("agent:%d", created.ID)); err != nil {
		slog.Warn("audit agent enrollment failed", "error", err)
	}
	writeJSON(w, http.StatusOK, agentEnrollResponse{AgentID: created.ID, AgentToken: raw})
}

func (s *Server) handleAgentMetrics(w http.ResponseWriter, r *http.Request) {
	token := bearerToken(r)
	if token == "" {
		writeJSONError(w, http.StatusUnauthorized, "agent token is required")
		return
	}
	tokenHash := hashToken(token)
	if ok, retry := s.metricsLimiter.allow(tokenHash); !ok {
		setRetryAfter(w, retry)
		writeJSONError(w, http.StatusTooManyRequests, "too many metric samples")
		return
	}
	agent, _, ok := s.agentFromToken(w, r)
	if !ok {
		return
	}
	var req agentMetricsRequest
	if err := decodeAgentJSON(w, r, &req); err != nil {
		writeAgentDecodeError(w, err)
		return
	}
	if math.IsNaN(req.CPUPercent) || math.IsInf(req.CPUPercent, 0) ||
		math.IsNaN(req.Load1) || math.IsInf(req.Load1, 0) {
		writeJSONError(w, http.StatusBadRequest, "metrics must be finite numbers")
		return
	}
	if req.CPUPercent < 0 || req.CPUPercent > 100 {
		writeJSONError(w, http.StatusBadRequest, "cpu_percent is out of range")
		return
	}
	if req.Load1 < 0 || req.Load1 > 100000 {
		writeJSONError(w, http.StatusBadRequest, "load1 is out of range")
		return
	}
	if req.MemoryUsedBytes < 0 || req.DiskUsedBytes < 0 {
		writeJSONError(w, http.StatusBadRequest, "used bytes must not be negative")
		return
	}
	if agent.MemoryTotalBytes > 0 && req.MemoryUsedBytes > agent.MemoryTotalBytes {
		writeJSONError(w, http.StatusBadRequest, "memory_used_bytes exceeds the reported total")
		return
	}
	if agent.DiskTotalBytes > 0 && req.DiskUsedBytes > agent.DiskTotalBytes {
		writeJSONError(w, http.StatusBadRequest, "disk_used_bytes exceeds the reported total")
		return
	}
	ctx, cancel := contextWithTimeout(r, 5*time.Second)
	defer cancel()
	err := s.store.RecordAgentMetrics(ctx, agent.ID, store.AgentMetrics{
		CPUPercent:      req.CPUPercent,
		Load1:           req.Load1,
		MemoryUsedBytes: req.MemoryUsedBytes,
		DiskUsedBytes:   req.DiskUsedBytes,
		SampledAt:       s.now(),
	}, s.now())
	if errors.Is(err, store.ErrNotFound) {
		writeJSONError(w, http.StatusUnauthorized, "agent token is not valid")
		return
	}
	if err != nil {
		slog.Error("record agent metrics failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not record metrics")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRevokeAgent(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	if !s.validCSRF(r) {
		s.fail(w, r, http.StatusForbidden, "The form expired. Reload the page.")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, "Unknown agent.")
		return
	}
	ctx, cancel := contextWithTimeout(r, 5*time.Second)
	defer cancel()
	agent, err := s.store.RevokeAgent(ctx, user.ID, id, s.now())
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, http.StatusNotFound, "That agent is already revoked.")
		return
	}
	if err != nil {
		slog.Error("revoke agent failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not revoke the agent.")
		return
	}
	if err := s.store.AddAudit(ctx, user.ID, "agent_revoked", fmt.Sprintf("agent:%d", agent.ID)); err != nil {
		slog.Warn("audit agent revoke failed", "error", err)
	}
	failedIDs, err := s.store.FailAgentJobs(ctx, agent.ID, s.now())
	if err != nil {
		slog.Warn("fail agent jobs failed", "error", err)
	}
	for _, jobID := range failedIDs {
		if _, err := s.store.AddJobLedger(ctx, store.JobLedgerEntry{
			JobID:      jobID,
			AgentID:    agent.ID,
			Event:      "failed",
			Message:    "agent revoked",
			EventKey:   fmt.Sprintf("%d:failed", jobID),
			OccurredAt: s.now(),
		}); err != nil {
			slog.Warn("record aborted job ledger failed", "job", jobID, "error", err)
		}
		if job, err := s.store.JobRecord(ctx, jobID); err == nil {
			s.settleJobBilling(ctx, job)
		}
	}
	if len(failedIDs) > 0 {
		if err := s.store.AddAudit(ctx, user.ID, "jobs_aborted", fmt.Sprintf("agent:%d", agent.ID)); err != nil {
			slog.Warn("audit aborted jobs failed", "error", err)
		}
	}
	if agent.Source == "cloud" && agent.CloudAccountID != nil && agent.InstanceName != "" {
		if err := s.deleteCloudAgentInstance(ctx, user.ID, agent); err != nil {
			slog.Warn("delete cloud instance failed", "error", err, "agent", agent.ID)
			_ = s.store.SetAgentCleanupFailed(ctx, agent.ID, true)
			_ = s.store.AddAudit(ctx, user.ID, "cloud_cleanup_failed", fmt.Sprintf("agent:%d", agent.ID))
		} else {
			_ = s.store.SetAgentCleanupFailed(ctx, agent.ID, false)
		}
	}
	if rows, err := s.store.AgentRunnersByAgent(r.Context(), agent.ID); err != nil {
		slog.Warn("load agent runners failed", "error", err)
	} else {
		rmCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		for _, row := range rows {
			if row.Repository == "" || row.RemovalState == "removed" {
				continue
			}
			if err := s.unregisterRunner(rmCtx, agent, row, "revoke"); err != nil {
				slog.Warn("unregister runner failed", "error", err, "runner", row.RunnerName)
			}
		}
		cancel()
	}
	s.clearAgentAllocations(agent.ID)
	go s.scheduleForAgent(agent)
	go s.agents.disconnect(agent.ID, "agent revoked")
	http.Redirect(w, r, "/agents", http.StatusFound)
}

func (s *Server) handleCreateAgentGroup(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	if !s.validCSRF(r) {
		s.fail(w, r, http.StatusForbidden, "The form expired. Reload the page.")
		return
	}
	name := strings.TrimSpace(r.PostFormValue("name"))
	if !machineNamePattern.MatchString(name) {
		s.refuseGroup(w, r, user, "group", cloudapi.CodeInvalidField, "name", "Group names use letters, digits, spaces, dots, dashes and underscores, up to 40 characters.")
		return
	}
	ctx, cancel := contextWithTimeout(r, 5*time.Second)
	defer cancel()
	group, err := s.store.CreateAgentGroup(ctx, user.ID, name)
	if errors.Is(err, store.ErrConflict) {
		s.refuseGroup(w, r, user, "group", cloudapi.CodeAlreadyExists, "name", "That group already exists.")
		return
	}
	if err != nil {
		slog.Error("create agent group failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not create the group.")
		return
	}
	if err := s.store.AddAudit(ctx, user.ID, "agent_group_created", fmt.Sprintf("agent-group:%d", group.ID)); err != nil {
		slog.Warn("audit agent group failed", "error", err)
	}
	http.Redirect(w, r, "/groups", http.StatusFound)
}

func (s *Server) handleAssignAgentGroup(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	if !s.validCSRF(r) {
		s.fail(w, r, http.StatusForbidden, "The form expired. Reload the page.")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, "Unknown agent.")
		return
	}
	var groupID *int64
	if value := strings.TrimSpace(r.PostFormValue("group_id")); value != "" {
		parsed, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			s.fail(w, r, http.StatusBadRequest, "Choose a valid group.")
			return
		}
		groupID = &parsed
	}
	ctx, cancel := contextWithTimeout(r, 5*time.Second)
	defer cancel()
	agent, err := s.store.AssignAgentGroup(ctx, user.ID, id, groupID)
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, http.StatusNotFound, "That agent or group is not available.")
		return
	}
	if err != nil {
		slog.Error("assign agent group failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not assign the group.")
		return
	}
	if err := s.store.AddAudit(ctx, user.ID, "agent_group_assigned", fmt.Sprintf("agent:%d", agent.ID)); err != nil {
		slog.Warn("audit agent group assignment failed", "error", err)
	}
	http.Redirect(w, r, "/agents", http.StatusFound)
}

func (s *Server) handleAgentsAPI(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(r)
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "sign in required")
		return
	}
	ctx, cancel := contextWithTimeout(r, 5*time.Second)
	defer cancel()
	page := parsePage(r, "page")
	agents, total, err := s.store.AgentsPageByUser(ctx, user.ID, listPageSize, (page-1)*listPageSize)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not load agents")
		return
	}
	pages := pageCount(total, listPageSize)
	clamped := clampPage(page, pages)
	if clamped != page {
		agents, total, err = s.store.AgentsPageByUser(ctx, user.ID, listPageSize, (clamped-1)*listPageSize)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "could not load agents")
			return
		}
	}
	groups, err := s.store.AgentGroupsByUser(ctx, user.ID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not load agent groups")
		return
	}
	jobs, err := s.store.ActiveJobsByUser(ctx, user.ID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not load jobs")
		return
	}
	online := s.agents.onlineIDs()
	active := activeAgentJobs(jobs)
	out := make([]agentJSON, 0, len(agents))
	for _, agent := range agents {
		out = append(out, agentToJSON(agent, online[agent.ID], active[agent.ID]))
	}
	groupOut := make([]agentGroupJSON, 0, len(groups))
	for _, group := range groups {
		groupOut = append(groupOut, agentGroupJSON{ID: group.ID, Name: group.Name})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"agents": out, "groups": groupOut,
		"page": clamped, "pages": pages, "per_page": listPageSize, "total": total,
	})
}

func activeAgentJobs(jobs []store.Job) map[int64]int {
	active := map[int64]int{}
	for _, job := range jobs {
		if job.AgentID == nil {
			continue
		}
		if job.State == store.JobAccepted || job.State == store.JobRunning {
			active[*job.AgentID]++
		}
	}
	return active
}

func busyAgentIDs(jobs []store.Job) map[int64]bool {
	busy := map[int64]bool{}
	for id, count := range activeAgentJobs(jobs) {
		busy[id] = count > 0
	}
	return busy
}

func agentToJSON(agent store.Agent, online bool, activeJobs int) agentJSON {
	row := agentJSON{
		ID:               agent.ID,
		Name:             agent.Name,
		OS:               agent.OS,
		Arch:             agent.Arch,
		CPUModel:         agent.CPUModel,
		CPUCores:         agent.CPUCores,
		MemoryTotalBytes: agent.MemoryTotalBytes,
		MemoryType:       agent.MemoryType,
		DiskType:         agent.DiskType,
		DiskTotalBytes:   agent.DiskTotalBytes,
		CPUPercent:       agent.CPUPercent,
		Load1:            agent.Load1,
		MemoryUsedBytes:  agent.MemoryUsedBytes,
		DiskUsedBytes:    agent.DiskUsedBytes,
		MemoryUsage:      agent.MemoryUsage(),
		DiskUsage:        agent.DiskUsage(),
		MemoryPercent:    agent.MemoryPercent(),
		DiskPercent:      agent.DiskPercent(),
		Tags:             agent.Tags,
		GroupID:          agent.GroupID,
		GroupName:        agent.GroupName,
		Source:           agent.Source,
		Online:           online,
		Busy:             activeJobs > 0,
		Labels:           agent.Labels,
		MaxJobs:          agent.MaxJobs,
		ActiveJobs:       activeJobs,
		CreatedAt:        agent.CreatedAt.UTC().Format(time.RFC3339),
	}
	if agent.MetricsAt != nil {
		row.MetricsAt = agent.MetricsAt.UTC().Format(time.RFC3339)
	}
	if agent.LastSeenAt != nil {
		row.LastSeenAt = agent.LastSeenAt.UTC().Format(time.RFC3339)
	}
	return row
}

func (s *Server) handleSetPoolGroup(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	if !s.validCSRF(r) {
		s.fail(w, r, http.StatusForbidden, "The form expired. Reload the page.")
		return
	}
	repository := strings.TrimSpace(r.PostFormValue("repository"))
	repos, err := s.store.RepositoriesByUser(r.Context(), user.ID)
	if err != nil {
		slog.Error("load repositories failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not load your repositories.")
		return
	}
	known := false
	for _, repo := range repos {
		if repo.FullName == repository {
			known = true
			break
		}
	}
	if !known {
		s.refuseGroup(w, r, user, "pool", cloudapi.CodeInvalidField, "repository", "Choose one of your repositories.")
		return
	}
	labels := normalizeDispatchLabels(strings.Split(r.PostFormValue("labels"), ","))
	if len(labels) == 0 || len(labels) > 8 {
		s.refuseGroup(w, r, user, "pool", cloudapi.CodeInvalidField, "labels", "Enter 1 to 8 labels of letters, digits and dashes, with commas between them.")
		return
	}
	for _, label := range labels {
		if !labelPattern.MatchString(label) {
			s.refuseGroup(w, r, user, "pool", cloudapi.CodeInvalidField, "labels", "Enter 1 to 8 labels of letters, digits and dashes, with commas between them.")
			return
		}
	}
	groupID, err := strconv.ParseInt(strings.TrimSpace(r.PostFormValue("group_id")), 10, 64)
	if err != nil || groupID <= 0 {
		s.refuseGroup(w, r, user, "pool", cloudapi.CodeInvalidField, "group_id", "Choose a group.")
		return
	}
	labelsText := canonicalLabels(labels)
	group, err := s.store.SetPoolGroup(r.Context(), user.ID, repository, labelsText, groupID)
	if errors.Is(err, store.ErrNotFound) {
		s.refuseGroup(w, r, user, "pool", cloudapi.CodeInvalidField, "group_id", "Choose a group.")
		return
	}
	if err != nil {
		slog.Error("set pool group failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not target the pool.")
		return
	}
	if err := s.store.AddAudit(r.Context(), user.ID, "pool_group_set", group.Repository+"|"+group.Labels); err != nil {
		slog.Warn("audit pool group failed", "error", err)
	}
	http.Redirect(w, r, "/groups#pools", http.StatusFound)
}

func (s *Server) handleDeletePoolGroup(w http.ResponseWriter, r *http.Request) {
	user, ok := s.currentUser(r)
	if !ok {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	if !s.validCSRF(r) {
		s.fail(w, r, http.StatusForbidden, "The form expired. Reload the page.")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		s.fail(w, r, http.StatusBadRequest, "Unknown pool target.")
		return
	}
	if err := s.store.DeletePoolGroup(r.Context(), user.ID, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.fail(w, r, http.StatusNotFound, "That pool target does not exist.")
			return
		}
		slog.Error("delete pool group failed", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "Could not remove the pool target.")
		return
	}
	if err := s.store.AddAudit(r.Context(), user.ID, "pool_group_deleted", fmt.Sprintf("pool-group:%d", id)); err != nil {
		slog.Warn("audit pool group delete failed", "error", err)
	}
	http.Redirect(w, r, "/groups#pools", http.StatusFound)
}
