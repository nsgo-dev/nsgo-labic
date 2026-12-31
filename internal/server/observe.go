package server

import (
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/logging"
)

// databaseGrace is how long the database may be away before the process counts as unready. A single process has no other that could take its requests, so a short failure is better answered here than by a proxy without a server.
const databaseGrace = 2 * time.Minute

// readiness is when the database answered last.
type readiness struct {
	mu       sync.Mutex
	answered time.Time
}

// handleReady says whether requests should come here: after the database answered once, until the process stops, and not while the database is away for long.
func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := contextWithTimeout(r, 2*time.Second)
	defer cancel()
	err := s.store.Ping(ctx)
	now := s.now()
	s.ready.mu.Lock()
	if err == nil {
		s.ready.answered = now
	}
	away := now.Sub(s.ready.answered)
	s.ready.mu.Unlock()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	switch {
	case s.stopping.Load():
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte("stopping"))
	case err == nil:
		w.Write([]byte("ok"))
	case away > databaseGrace:
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte("database unavailable"))
	default:
		w.Write([]byte("ok, but the database does not answer"))
	}
}

// requestIDHeader tells the caller which lines of the log are about its request.
const requestIDHeader = "X-Request-Id"

// observe logs and counts requests when the operator asked for either.
func (s *Server) observe(next http.Handler) http.Handler {
	if s.cfg.LogFormat == "" && s.cfg.MetricsListen == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := newRequestID()
		if s.cfg.LogFormat != "" {
			w.Header().Set(requestIDHeader, id)
			r = r.WithContext(logging.WithRequest(r.Context(), id))
		}
		answer := &observedWriter{ResponseWriter: w}
		start := time.Now()
		finished := false
		// net/http handles the panic of a handler after this.
		defer func() {
			took := time.Since(start)
			status := answer.status
			switch {
			case status == 0 && finished:
				status = http.StatusOK
			case status == 0:
				status = http.StatusInternalServerError
			}
			part := requestPart(r.Pattern)
			s.metrics.requests.WithLabelValues(part, strconv.Itoa(status)).Inc()
			s.metrics.latency.WithLabelValues(part).Observe(took.Seconds())
			level := slog.LevelInfo
			if part == "static" || part == "health" {
				level = slog.LevelDebug
			}
			// The pattern and not the address, which can name what it is about and sign it.
			slog.Log(r.Context(), level, "request", "method", r.Method, "route", r.Pattern, "status", status, "seconds", took.Seconds())
		}()
		next.ServeHTTP(answer, r)
		finished = true
	})
}

func newRequestID() string {
	id := make([]byte, 8)
	rand.Read(id) // It never fails.
	return hex.EncodeToString(id)
}

// observedWriter remembers the status of an answer.
type observedWriter struct {
	http.ResponseWriter
	status int
}

func (w *observedWriter) WriteHeader(status int) {
	// An early answer such as 103 is not the last one. 101 is.
	if w.status == 0 && (status >= 200 || status == http.StatusSwitchingProtocols) {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *observedWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(data)
}

// Unwrap lets http.ResponseController and WebSockets reach the connection.
func (w *observedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
