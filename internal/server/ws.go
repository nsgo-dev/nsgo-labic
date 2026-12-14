package server

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const (
	streamReadLimit    = 4096
	streamPingEvery    = 20 * time.Second
	streamPingTimeout  = 10 * time.Second
	streamWriteTimeout = 5 * time.Second
	streamJobBuffer    = 1

	streamReadyMessage = `{"type":"ready"}`
	streamJobMessage   = `{"type":"job"}`
)

// streamConn is one open agent stream. jobs has a fixed buffer, so a slow
// reader loses a notification instead of blocking the hub.
type streamConn struct {
	machineID int64
	jobs      chan struct{}
	conn      *websocket.Conn
	cancel    context.CancelFunc
}

// streamHub tracks open streams per machine and pushes job notifications.
type streamHub struct {
	mu     sync.Mutex
	conns  map[int64]map[*streamConn]struct{}
	closed bool
}

func newStreamHub() *streamHub {
	return &streamHub{conns: map[int64]map[*streamConn]struct{}{}}
}

func (h *streamHub) count(machineID int64) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.conns[machineID])
}

func (h *streamHub) add(sc *streamConn) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return false
	}
	if h.conns[sc.machineID] == nil {
		h.conns[sc.machineID] = map[*streamConn]struct{}{}
	}
	h.conns[sc.machineID][sc] = struct{}{}
	return true
}

func (h *streamHub) remove(sc *streamConn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.conns[sc.machineID], sc)
	if len(h.conns[sc.machineID]) == 0 {
		delete(h.conns, sc.machineID)
	}
}

func (h *streamHub) notify(machineID int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for sc := range h.conns[machineID] {
		select {
		case sc.jobs <- struct{}{}:
		default:
		}
	}
}

// closeAll ends every stream. The server calls it before shutdown because the
// HTTP server no longer tracks hijacked connections.
func (h *streamHub) closeAll() {
	h.mu.Lock()
	h.closed = true
	pending := make([]*streamConn, 0, len(h.conns))
	for _, conns := range h.conns {
		for sc := range conns {
			pending = append(pending, sc)
		}
	}
	h.mu.Unlock()
	for _, sc := range pending {
		sc.cancel()
		sc.conn.Close(websocket.StatusGoingAway, "control plane shutting down")
	}
}

func (s *Server) handleMachineStream(w http.ResponseWriter, r *http.Request) {
	machine, hash, ok := s.machineFromToken(w, r)
	if !ok {
		return
	}
	if s.hub.count(machine.ID) >= s.cfg.Limits.MaxStreamsPerMachine {
		writeJSONError(w, http.StatusTooManyRequests, "too many streams for this machine")
		return
	}
	ip := s.clientIP(r)
	if !s.conns.acquire(ip) {
		writeJSONError(w, http.StatusServiceUnavailable, "the control plane is at its stream limit")
		return
	}
	defer s.conns.release(ip)

	// The server write deadline would end a long-lived stream, so clear the
	// deadlines for this connection and use per-write timeouts instead.
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	_ = rc.SetReadDeadline(time.Time{})

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{})
	if err != nil {
		return
	}
	conn.SetReadLimit(streamReadLimit)

	ctx, cancel := context.WithCancel(r.Context())
	sc := &streamConn{
		machineID: machine.ID,
		jobs:      make(chan struct{}, streamJobBuffer),
		conn:      conn,
		cancel:    cancel,
	}
	if !s.hub.add(sc) {
		cancel()
		conn.Close(websocket.StatusGoingAway, "control plane shutting down")
		return
	}
	defer func() {
		s.hub.remove(sc)
		cancel()
		conn.Close(websocket.StatusNormalClosure, "")
	}()

	if _, err := s.store.TouchMachine(ctx, machine.ID, hash, s.now()); err != nil {
		slog.Warn("stream touch failed", "error", err, "machine", machine.ID)
	}
	if err := s.writeStream(ctx, conn, streamReadyMessage); err != nil {
		return
	}

	go func() {
		defer cancel()
		for {
			if _, _, err := conn.Read(ctx); err != nil {
				return
			}
		}
	}()

	ticker := time.NewTicker(streamPingEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-sc.jobs:
			if err := s.writeStream(ctx, conn, streamJobMessage); err != nil {
				return
			}
		case <-ticker.C:
			pingCtx, cancelPing := context.WithTimeout(ctx, streamPingTimeout)
			err := conn.Ping(pingCtx)
			cancelPing()
			if err != nil {
				return
			}
			if _, err := s.store.TouchMachine(ctx, machine.ID, hash, s.now()); err != nil {
				slog.Warn("stream touch failed", "error", err, "machine", machine.ID)
				return
			}
		}
	}
}

func (s *Server) writeStream(ctx context.Context, conn *websocket.Conn, message string) error {
	writeCtx, cancel := context.WithTimeout(ctx, streamWriteTimeout)
	defer cancel()
	return conn.Write(writeCtx, websocket.MessageText, []byte(message))
}

// notifyMachine tells a connected agent that a runner is waiting.
func (s *Server) notifyMachine(machineID int64) {
	s.hub.notify(machineID)
}
