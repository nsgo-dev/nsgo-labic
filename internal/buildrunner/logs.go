package buildrunner

import (
	"bytes"
	"context"
	"encoding/base64"
	"strings"
	"sync"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/signing"
)

const (
	logInterval = 2 * time.Second
	// heartbeat is the longest the runner stays silent, so the control plane
	// can tell a quiet build from a dead machine.
	heartbeat   = 30 * time.Second
	maxLogLine  = 2000
	maxLogQueue = 20000
)

// logWriter splits output into lines, masks secrets and queues them for upload.
type logWriter struct {
	mask *strings.Replacer

	mu      sync.Mutex
	partial []byte
	lines   []string
	dropped bool
	// diskFull is set once a line says that the disk is full.
	diskFull bool
}

func newLogWriter(secrets []Secret, credentials []signing.Credential) *logWriter {
	pairs := []string{}
	add := func(value string) {
		// Very short values would mask ordinary text.
		if value = strings.TrimSpace(value); len(value) >= 6 {
			pairs = append(pairs, value, "[masked]")
		}
	}
	for _, secret := range secrets {
		value := string(secret.Value)
		add(value)
		add(base64.StdEncoding.EncodeToString(secret.Value))
		// Output is handled by line, so a multi-line value is masked by line.
		for _, line := range strings.Split(value, "\n") {
			add(line)
		}
	}
	for _, credential := range credentials {
		for _, value := range credential.Secrets() {
			add(value)
			add(base64.StdEncoding.EncodeToString([]byte(value)))
			for _, line := range strings.Split(value, "\n") {
				add(line)
			}
		}
	}
	return &logWriter{mask: strings.NewReplacer(pairs...)}
}

func (w *logWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.partial = append(w.partial, p...)
	for {
		i := bytes.IndexByte(w.partial, '\n')
		if i < 0 {
			break
		}
		w.addLocked(string(w.partial[:i]))
		w.partial = w.partial[i+1:]
	}
	if len(w.partial) > 64<<10 {
		w.addLocked(string(w.partial))
		w.partial = nil
	}
	return len(p), nil
}

// sawDiskFull reports whether the output said that the disk is full.
func (w *logWriter) sawDiskFull() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.diskFull
}

func (w *logWriter) addLocked(line string) {
	// C programs write the message with a capital N.
	w.diskFull = w.diskFull || strings.Contains(line, "o space left on device")
	if len(w.lines) >= maxLogQueue {
		w.dropped = true
		return
	}
	// Masking comes first, so cutting a line cannot leave part of a secret.
	line = strings.ToValidUTF8(w.mask.Replace(strings.TrimRight(line, "\r")), "?")
	line = strings.ReplaceAll(line, "\x00", "")
	if len(line) > maxLogLine {
		line = strings.ToValidUTF8(line[:maxLogLine], "") + "…"
	}
	w.lines = append(w.lines, line)
}

// take removes up to one request of lines. final also takes an unfinished line.
func (w *logWriter) take(final bool) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if final && len(w.partial) > 0 {
		w.addLocked(string(w.partial))
		w.partial = nil
	}
	if w.dropped && len(w.lines) < maxLogQueue {
		w.lines = append(w.lines, "[some output was dropped]")
		w.dropped = false
	}
	size, n := 0, 0
	for n < len(w.lines) && n < MaxLogLines && size+len(w.lines[n]) < MaxLogBytes/4 {
		size += len(w.lines[n])
		n++
	}
	batch := w.lines[:n:n]
	w.lines = w.lines[n:]
	return batch
}

// putBack returns lines that were not stored to the front of the queue.
func (w *logWriter) putBack(batch []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lines = append(batch[:len(batch):len(batch)], w.lines...)
}

// stream uploads lines until ctx ends. It calls lost when the control plane no
// longer accepts the session, which means the build was cancelled or timed out.
func (w *logWriter) stream(ctx context.Context, send func([]string) error, lost func()) {
	ticker := time.NewTicker(logInterval)
	defer ticker.Stop()
	last := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			batch := w.take(false)
			if len(batch) == 0 && time.Since(last) < heartbeat {
				continue
			}
			err := send(batch)
			if isGone(err) {
				lost()
				return
			}
			if temporary(err) {
				w.putBack(batch)
				continue
			}
			last = time.Now()
		}
	}
}
