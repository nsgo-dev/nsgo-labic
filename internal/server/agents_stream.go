package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

const (
	agentStreamReadLimit  = 64 << 10
	agentStreamQueue      = 8
	agentStreamWriteWait  = 5 * time.Second
	agentAssignAckTimeout = 10 * time.Second
)

// agentHub tracks live agent streams. A stream is the only presence signal:
// an agent is online while its connection stays registered.
type agentHub struct {
	mu    sync.Mutex
	slots chan struct{}
	conns map[int64]*agentConn
}

type dispatchAck struct {
	runnerID int64
	accepted bool
}

type agentConn struct {
	id   int64
	ws   *websocket.Conn
	send chan []byte
	wake chan struct{}
	ack  chan dispatchAck
	done chan struct{}
	once sync.Once

	// slot is read and written under hub.mu. A replacement connection inherits
	// the slot of the connection it replaces.
	slot bool
}

func newAgentHub(max int) *agentHub {
	if max <= 0 {
		max = 1
	}
	return &agentHub{
		slots: make(chan struct{}, max),
		conns: map[int64]*agentConn{},
	}
}

// prepare frees the way for one accepted connection. It returns false when the
// global limit is reached and no connection can be replaced.
func (h *agentHub) prepare(id int64) bool {
	h.mu.Lock()
	if old := h.conns[id]; old != nil {
		delete(h.conns, id)
		old.slot = false
		h.mu.Unlock()
		old.closeNow()
		return true
	}
	select {
	case h.slots <- struct{}{}:
		h.mu.Unlock()
		return true
	default:
		h.mu.Unlock()
		return false
	}
}

func (h *agentHub) releaseSlot() {
	select {
	case <-h.slots:
	default:
	}
}

func (h *agentHub) register(id int64, c *websocket.Conn) *agentConn {
	conn := &agentConn{
		id:   id,
		ws:   c,
		send: make(chan []byte, agentStreamQueue),
		wake: make(chan struct{}, 1),
		ack:  make(chan dispatchAck, 4),
		done: make(chan struct{}),
		slot: true,
	}
	h.mu.Lock()
	h.conns[id] = conn
	h.mu.Unlock()
	return conn
}

func (h *agentHub) remove(id int64, conn *agentConn) {
	h.mu.Lock()
	if h.conns[id] == conn {
		delete(h.conns, id)
	}
	release := conn.slot
	conn.slot = false
	h.mu.Unlock()
	if release {
		h.releaseSlot()
	}
	conn.once.Do(func() { close(conn.done) })
}

func (c *agentConn) closeNow() {
	if c.ws != nil {
		c.ws.CloseNow()
	}
}

func (h *agentHub) online(id int64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.conns[id]
	return ok
}

func (h *agentHub) onlineIDs() map[int64]bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make(map[int64]bool, len(h.conns))
	for id := range h.conns {
		out[id] = true
	}
	return out
}

// wake asks an agent connection to look for pending work again.
func (h *agentHub) wake(id int64) {
	h.mu.Lock()
	conn := h.conns[id]
	h.mu.Unlock()
	if conn == nil {
		return
	}
	select {
	case conn.wake <- struct{}{}:
	default:
	}
}

func (h *agentHub) deliverAck(id int64, ack dispatchAck) {
	h.mu.Lock()
	conn := h.conns[id]
	h.mu.Unlock()
	if conn == nil {
		return
	}
	select {
	case conn.ack <- ack:
	default:
	}
}

// disconnect tells one agent why the platform closed the stream.
func (h *agentHub) disconnect(id int64, reason string) {
	h.mu.Lock()
	conn := h.conns[id]
	h.mu.Unlock()
	if conn == nil {
		return
	}
	body, err := json.Marshal(agentEnvelope{
		Version: 1,
		Type:    "server.disconnect",
		Payload: json.RawMessage(fmt.Sprintf(`{"reason":%q}`, reason)),
	})
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), agentStreamWriteWait)
		_ = conn.ws.Write(ctx, websocket.MessageText, body)
		cancel()
	}
	_ = conn.ws.Close(websocket.StatusPolicyViolation, reason)
}

// enqueue delivers one message or closes a consumer that stopped reading.
func (h *agentHub) enqueue(id int64, body []byte) bool {
	h.mu.Lock()
	conn := h.conns[id]
	h.mu.Unlock()
	if conn == nil {
		return false
	}
	select {
	case conn.send <- body:
		return true
	case <-conn.done:
		return false
	default:
		conn.closeNow()
		return false
	}
}

func (s *Server) agentFromToken(w http.ResponseWriter, r *http.Request) (store.Agent, string, bool) {
	token := bearerToken(r)
	if token == "" {
		writeJSONError(w, http.StatusUnauthorized, "agent token is required")
		return store.Agent{}, "", false
	}
	hash := hashToken(token)
	ctx, cancel := contextWithTimeout(r, 5*time.Second)
	defer cancel()
	agent, err := s.store.AgentByTokenHash(ctx, hash)
	if errors.Is(err, store.ErrNotFound) {
		writeJSONError(w, http.StatusUnauthorized, "agent token is not valid")
		return store.Agent{}, "", false
	}
	if err != nil {
		slog.Error("load agent failed", "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not load the agent")
		return store.Agent{}, "", false
	}
	return agent, hash, true
}

func (s *Server) handleAgentStream(w http.ResponseWriter, r *http.Request) {
	agent, _, ok := s.agentFromToken(w, r)
	if !ok {
		return
	}
	if !s.agents.prepare(agent.ID) {
		w.Header().Set("Retry-After", "5")
		writeJSONError(w, http.StatusServiceUnavailable, "agent stream limit reached")
		return
	}
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		s.agents.releaseSlot()
		return
	}
	c.SetReadLimit(agentStreamReadLimit)
	conn := s.agents.register(agent.ID, c)
	defer func() {
		s.agents.remove(agent.ID, conn)
		c.CloseNow()
		if userID := s.clearAgentOffers(agent.ID); userID != 0 {
			go s.scheduleUserJobs(userID)
		}
	}()
	go s.scheduleUserJobs(agent.UserID)

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				slog.Error("agent stream writer panic", "agent", agent.ID, "panic", recovered)
				c.CloseNow()
			}
		}()
		s.writeAgentStream(ctx, conn)
		c.CloseNow()
	}()
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				slog.Error("agent dispatch panic", "agent", agent.ID, "panic", recovered)
				c.CloseNow()
			}
		}()
		s.dispatchLoop(ctx, agent, conn)
	}()

	readErr := s.readAgentStream(ctx, conn, agent)
	cancel()
	if readErr != nil && ctx.Err() == nil {
		slog.Debug("agent stream closed", "agent", agent.ID, "error", readErr)
	}
}

func (s *Server) writeAgentStream(ctx context.Context, conn *agentConn) {
	interval := s.cfg.Agents.PingInterval
	if interval <= 0 {
		interval = config.DefaultAgentLimits().PingInterval
	}
	timeout := s.cfg.Agents.PongTimeout
	if timeout <= 0 {
		timeout = config.DefaultAgentLimits().PongTimeout
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case body := <-conn.send:
			writeCtx, cancel := context.WithTimeout(ctx, agentStreamWriteWait)
			err := conn.ws.Write(writeCtx, websocket.MessageText, body)
			cancel()
			if err != nil {
				return
			}
		case <-ticker.C:
			pingCtx, cancel := context.WithTimeout(ctx, timeout)
			err := conn.ws.Ping(pingCtx)
			cancel()
			if err != nil {
				return
			}
		}
	}
}

func (s *Server) readAgentStream(ctx context.Context, conn *agentConn, agent store.Agent) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("agent stream reader panic: %v", recovered)
		}
	}()
	for {
		typ, body, err := conn.ws.Read(ctx)
		if err != nil {
			return err
		}
		if typ != websocket.MessageText {
			continue
		}
		var envelope agentEnvelope
		if err := json.Unmarshal(body, &envelope); err != nil {
			slog.Debug("agent stream ignored malformed message", "agent", conn.id, "error", err)
			continue
		}
		switch envelope.Type {
		case "ping":
			// The server sends WebSocket control pings; this text form is
			// accepted for agents that cannot send control frames.
			reply := agentEnvelope{Version: 1, Type: "pong", ID: envelope.ID}
			body, _ := json.Marshal(reply)
			if !s.agents.enqueue(conn.id, body) {
				return nil
			}
		case "runner.accepted", "runner.rejected":
			var ack struct {
				RunnerID int64  `json:"runner_id"`
				Reason   string `json:"reason"`
			}
			if err := json.Unmarshal(envelope.Payload, &ack); err != nil || ack.RunnerID <= 0 {
				slog.Debug("agent stream ignored bad runner ack", "agent", conn.id, "error", err)
				continue
			}
			accepted := envelope.Type == "runner.accepted"
			if !accepted {
				slog.Info("agent rejected runner assignment", "agent", conn.id, "runner", ack.RunnerID, "reason", ack.Reason)
			}
			s.agents.deliverAck(conn.id, dispatchAck{runnerID: ack.RunnerID, accepted: accepted})
		case "agent.hello":
			var hello struct {
				Labels  []string `json:"labels"`
				MaxJobs int      `json:"max_jobs"`
				Runners []string `json:"runners"`
			}
			if err := json.Unmarshal(envelope.Payload, &hello); err != nil {
				slog.Debug("agent stream ignored bad hello", "agent", conn.id, "error", err)
				continue
			}
			if hello.MaxJobs <= 0 {
				hello.MaxJobs = 1
			}
			if hello.MaxJobs > 64 {
				hello.MaxJobs = 64
			}
			opCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			labels := agent.Labels
			if len(hello.Labels) > 0 {
				labels = strings.Join(normalizeDispatchLabels(hello.Labels), ",")
			} else if current, err := s.store.AgentByID(opCtx, agent.UserID, conn.id); err == nil {
				labels = current.Labels
			}
			if err := s.store.UpdateAgentCapabilities(opCtx, conn.id, labels, hello.MaxJobs); err != nil {
				slog.Warn("update agent capabilities failed", "agent", conn.id, "error", err)
			}
			for _, runnerName := range hello.Runners {
				if !runnerNamePattern.MatchString(runnerName) {
					continue
				}
				if err := s.store.UpsertAgentRunner(opCtx, conn.id, runnerName); err != nil {
					slog.Warn("record agent runner failed", "agent", conn.id, "error", err)
				}
			}
			cancel()
			go s.scheduleUserJobs(agent.UserID)
		case "job.accepted":
			var ack struct {
				JobID int64 `json:"job_id"`
			}
			if err := json.Unmarshal(envelope.Payload, &ack); err != nil || ack.JobID <= 0 {
				slog.Debug("agent stream ignored bad job accept", "agent", conn.id, "error", err)
				continue
			}
			replyType := "job.withdrawn"
			payload := map[string]any{"job_id": ack.JobID, "reason": "job is no longer available"}
			if s.acceptJobOffer(conn.id, ack.JobID) {
				replyType = "job.confirmed"
				payload = map[string]any{"job_id": ack.JobID}
			} else {
				slog.Debug("agent accepted a stale job offer", "agent", conn.id, "job", ack.JobID)
			}
			raw, _ := json.Marshal(payload)
			body, _ := json.Marshal(agentEnvelope{Version: 1, Type: replyType, ID: envelope.ID, Payload: raw})
			if !s.agents.enqueue(conn.id, body) {
				return nil
			}
		case "job.rejected":
			var ack struct {
				JobID  int64  `json:"job_id"`
				Reason string `json:"reason"`
			}
			if err := json.Unmarshal(envelope.Payload, &ack); err != nil || ack.JobID <= 0 {
				slog.Debug("agent stream ignored bad job reject", "agent", conn.id, "error", err)
				continue
			}
			s.rejectJobOffer(conn.id, ack.JobID, ack.Reason, agent.UserID)
		default:
			slog.Debug("agent stream ignored message", "agent", conn.id, "type", envelope.Type)
		}
	}
}

func (s *Server) dispatchLoop(ctx context.Context, agent store.Agent, conn *agentConn) {
	for {
		if err := s.dispatchNext(ctx, agent, conn); err != nil && ctx.Err() == nil {
			slog.Warn("dispatch runner failed", "agent", agent.ID, "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-conn.wake:
		}
	}
}

// dispatchNext assigns one pending runner to an idle agent and waits for its
// acknowledgement. A missing acknowledgement releases the runner to pending.
func (s *Server) dispatchNext(ctx context.Context, agent store.Agent, conn *agentConn) error {
	opCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	busy, err := s.store.ActiveAgentRunner(opCtx, agent.ID)
	cancel()
	if err != nil {
		return err
	}
	if busy {
		return nil
	}
	rawAgentToken, err := randomToken()
	if err != nil {
		return err
	}
	tokenHash := hashToken(rawAgentToken)
	claimCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	runner, claimed, err := s.store.ClaimAgentRunner(claimCtx, agent.ID, tokenHash, s.now())
	cancel()
	if err != nil {
		return err
	}
	if !claimed {
		return nil
	}
	release := func(reason string) {
		releaseCtx, releaseCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer releaseCancel()
		if err := s.store.ReleaseAgentRunner(releaseCtx, runner.ID, tokenHash, s.now()); err != nil {
			slog.Warn("release runner failed", "runner", runner.ID, "reason", reason, "error", err)
		}
	}
	owner, name, ok := strings.Cut(runner.RepositoryFullName, "/")
	if !ok {
		release("malformed repository")
		return errors.New("repository name is malformed")
	}
	githubCtx, githubCancel := context.WithTimeout(ctx, 10*time.Second)
	registrationToken, err := s.github.RegistrationToken(githubCtx, runner.InstallationGitHubID, owner, name)
	githubCancel()
	if err != nil {
		release("registration token failed")
		return fmt.Errorf("registration token: %w", err)
	}
	payload, err := json.Marshal(enrollResponse{
		RunnerID:          runner.ID,
		AgentToken:        rawAgentToken,
		RegistrationToken: registrationToken,
		Repository:        runner.RepositoryFullName,
		RepositoryURL:     "https://github.com/" + runner.RepositoryFullName,
		Label:             runner.Label,
		ExpiresAt:         runner.ExpiresAt.UTC().Format(time.RFC3339),
	})
	if err != nil {
		release("encode failed")
		return err
	}
	body, err := json.Marshal(agentEnvelope{
		Version: 1,
		Type:    "runner.assign",
		ID:      fmt.Sprintf("runner:%d", runner.ID),
		Payload: payload,
	})
	if err != nil {
		release("encode failed")
		return err
	}
	if !s.agents.enqueue(agent.ID, body) {
		release("stream unavailable")
		return errors.New("agent stream unavailable")
	}

	timeout := s.assignAckTimeout
	if timeout <= 0 {
		timeout = agentAssignAckTimeout
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			release("stream closed")
			s.agents.wake(agent.ID)
			return ctx.Err()
		case result := <-conn.ack:
			if result.runnerID != runner.ID {
				continue
			}
			if !result.accepted {
				release("agent rejected")
				return nil
			}
			auditCtx, auditCancel := context.WithTimeout(context.Background(), 5*time.Second)
			if err := s.store.AddAudit(auditCtx, runner.UserID, "runner_dispatched", subjectFor(runner.ID)); err != nil {
				slog.Warn("audit dispatch failed", "error", err)
			}
			auditCancel()
			return nil
		case <-timer.C:
			release("assignment timeout")
			return nil
		}
	}
}

func bearerToken(r *http.Request) string {
	token := r.Header.Get("Authorization")
	if len(token) < 8 || token[:7] != "Bearer " {
		return ""
	}
	return token[7:]
}
