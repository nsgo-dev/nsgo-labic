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

type agentConn struct {
	id   int64
	ws   *websocket.Conn
	send chan []byte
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

// disconnect tells one agent why the platform closed the stream.
func (h *agentHub) disconnect(id int64, reason string) {
	h.mu.Lock()
	conn := h.conns[id]
	h.mu.Unlock()
	if conn == nil {
		return
	}
	h.remove(id, conn)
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
		s.clearAgentAllocations(agent.ID)
		go s.scheduleForAgent(agent)
	}()
	go s.scheduleForAgent(agent)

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
		case "agent.hello":
			var hello struct {
				Labels  []string `json:"labels"`
				MaxJobs int      `json:"max_jobs"`
				Runners []struct {
					Name       string   `json:"name"`
					Repository string   `json:"repository"`
					Labels     []string `json:"labels"`
					State      string   `json:"state"`
				} `json:"runners"`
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
			running := map[string]int{}
			for _, runner := range hello.Runners {
				if !runnerNamePattern.MatchString(runner.Name) {
					continue
				}
				runnerLabels := normalizeDispatchLabels(runner.Labels)
				if err := s.store.UpsertAgentRunner(opCtx, conn.id, runner.Name, runner.Repository,
					strings.Join(runnerLabels, ","), runner.State); err != nil {
					slog.Warn("record agent runner failed", "agent", conn.id, "error", err)
				}
				if runner.State == "running" {
					running[poolKey(runner.Repository, runnerLabels)]++
				}
			}
			s.jobMu.Lock()
			s.allocations[conn.id] = running
			delete(s.capacityDeclined, conn.id)
			s.jobMu.Unlock()
			cancel()
			go s.scheduleForAgent(agent)
		case "capacity.accepted":
			var ack capacityAckPayload
			if err := json.Unmarshal(envelope.Payload, &ack); err != nil {
				slog.Debug("agent stream ignored bad capacity accept", "agent", conn.id, "error", err)
				continue
			}
			s.handleCapacityAccepted(conn.id, agent.UserID, ack)
		case "capacity.rejected":
			var ack capacityAckPayload
			if err := json.Unmarshal(envelope.Payload, &ack); err != nil {
				slog.Debug("agent stream ignored bad capacity reject", "agent", conn.id, "error", err)
				continue
			}
			s.handleCapacityRejected(conn.id, agent.UserID, ack)
		default:
			slog.Debug("agent stream ignored message", "agent", conn.id, "type", envelope.Type)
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
