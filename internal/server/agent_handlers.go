package server

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	maxAgentName    = 128
	maxAgentField   = 64
	maxAgentBytes   = int64(1) << 50
	maxAgentThreads = 4096
)

var agentArchPattern = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)

type machineSpecsRequest struct {
	OS           string `json:"os"`
	Arch         string `json:"arch"`
	CPUModel     string `json:"cpu_model"`
	CPUThreads   int    `json:"cpu_threads"`
	MemBytes     int64  `json:"mem_bytes"`
	MemType      string `json:"mem_type"`
	DiskBytes    int64  `json:"disk_bytes"`
	DiskType     string `json:"disk_type"`
	AgentVersion string `json:"agent_version"`
}

type machineTelemetryRequest struct {
	CPUPercent    float64 `json:"cpu_percent"`
	MemUsedBytes  int64   `json:"mem_used_bytes"`
	DiskUsedBytes int64   `json:"disk_used_bytes"`
}

// authBudget reports whether this address may attempt token authentication.
// Callers check it before touching the database.
func (s *Server) authBudget(w http.ResponseWriter, r *http.Request) bool {
	ip := s.clientIP(r)
	if s.authFailures.blocked(ip) || s.globalFailures.blocked("global") {
		writeJSONError(w, http.StatusTooManyRequests, "too many failed attempts")
		return false
	}
	return true
}

// chargeAuthFailure records a rejected token in the per-address and global
// budgets.
func (s *Server) chargeAuthFailure(r *http.Request) {
	s.authFailures.hit(s.clientIP(r))
	s.globalFailures.hit("global")
}

// decodeAgentJSON reads one bounded JSON body. It rejects a body above the
// configured limit before decoding, so an attacker cannot spend memory here.
func (s *Server) decodeAgentJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, s.cfg.Limits.AgentBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "body too large")
			return false
		}
		writeJSONError(w, http.StatusBadRequest, "invalid body")
		return false
	}
	return true
}

func validAgentString(value string, limit int) bool {
	if len(value) > limit {
		return false
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func (s *Server) rejectReport(w http.ResponseWriter, machine store.Machine, err error) {
	if errors.Is(err, store.ErrNotFound) {
		writeJSONError(w, http.StatusUnauthorized, "machine token is not valid")
		return
	}
	slog.Error("agent report failed", "error", err, "machine", machine.ID)
	writeJSONError(w, http.StatusInternalServerError, "could not store the report")
}

func (s *Server) touchMachine(r *http.Request, machineID int64, tokenHash string) {
	if _, err := s.store.TouchMachine(r.Context(), machineID, tokenHash, s.now()); err != nil {
		slog.Warn("agent touch failed", "error", err, "machine", machineID)
	}
}

func (s *Server) handleMachineSpecs(w http.ResponseWriter, r *http.Request) {
	machine, hash, ok := s.machineFromToken(w, r)
	if !ok {
		return
	}
	key := "specs:" + strconv.FormatInt(machine.ID, 10)
	if s.reports.blocked(key) {
		writeJSONError(w, http.StatusTooManyRequests, "slow down")
		return
	}
	s.reports.hit(key)

	var req machineSpecsRequest
	if !s.decodeAgentJSON(w, r, &req) {
		return
	}
	req.OS = strings.ToLower(strings.TrimSpace(req.OS))
	req.Arch = strings.ToLower(strings.TrimSpace(req.Arch))
	switch req.OS {
	case "linux", "darwin", "windows":
	default:
		writeJSONError(w, http.StatusBadRequest, "unknown operating system")
		return
	}
	if !agentArchPattern.MatchString(req.Arch) {
		writeJSONError(w, http.StatusBadRequest, "invalid architecture")
		return
	}
	if !validAgentString(req.CPUModel, maxAgentName) || !validAgentString(req.MemType, maxAgentField) ||
		!validAgentString(req.DiskType, maxAgentField) || !validAgentString(req.AgentVersion, maxAgentField) {
		writeJSONError(w, http.StatusBadRequest, "invalid inventory field")
		return
	}
	if req.CPUThreads < 0 || req.CPUThreads > maxAgentThreads {
		writeJSONError(w, http.StatusBadRequest, "invalid thread count")
		return
	}
	if req.MemBytes < 0 || req.MemBytes > maxAgentBytes || req.DiskBytes < 0 || req.DiskBytes > maxAgentBytes {
		writeJSONError(w, http.StatusBadRequest, "invalid capacity")
		return
	}

	if err := s.store.ReportMachineSpecs(r.Context(), machine.ID, store.MachineSpecs{
		OS:           req.OS,
		Arch:         req.Arch,
		CPUModel:     req.CPUModel,
		CPUThreads:   req.CPUThreads,
		MemBytes:     req.MemBytes,
		MemType:      req.MemType,
		DiskBytes:    req.DiskBytes,
		DiskType:     req.DiskType,
		AgentVersion: req.AgentVersion,
	}, s.now()); err != nil {
		s.rejectReport(w, machine, err)
		return
	}
	s.touchMachine(r, machine.ID, hash)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleMachineTelemetry(w http.ResponseWriter, r *http.Request) {
	machine, hash, ok := s.machineFromToken(w, r)
	if !ok {
		return
	}
	key := "telemetry:" + strconv.FormatInt(machine.ID, 10)
	if s.reports.blocked(key) {
		writeJSONError(w, http.StatusTooManyRequests, "slow down")
		return
	}
	s.reports.hit(key)

	var req machineTelemetryRequest
	if !s.decodeAgentJSON(w, r, &req) {
		return
	}
	if req.CPUPercent < 0 || req.CPUPercent > 100 {
		writeJSONError(w, http.StatusBadRequest, "invalid cpu percent")
		return
	}
	if req.MemUsedBytes < 0 || req.MemUsedBytes > maxAgentBytes ||
		req.DiskUsedBytes < 0 || req.DiskUsedBytes > maxAgentBytes {
		writeJSONError(w, http.StatusBadRequest, "invalid usage")
		return
	}

	if err := s.store.ReportMachineUsage(r.Context(), machine.ID, store.MachineUsage{
		CPUPercent:    req.CPUPercent,
		MemUsedBytes:  req.MemUsedBytes,
		DiskUsedBytes: req.DiskUsedBytes,
	}, s.now()); err != nil {
		s.rejectReport(w, machine, err)
		return
	}
	s.touchMachine(r, machine.ID, hash)
	w.WriteHeader(http.StatusNoContent)
}
