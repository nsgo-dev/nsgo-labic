package buildrunner

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	logInterval = 2 * time.Second
	// heartbeat is the longest the runner stays silent, so the control plane
	// can tell a quiet build from a dead machine.
	heartbeat   = 30 * time.Second
	maxLogLine  = 2000
	maxLogQueue = 20000
)

// chunkSize is how much of an unfinished line is kept before a part of it becomes a line of its own.
const chunkSize = 64 << 10

// logWriter splits output into lines, masks secrets and queues them for upload.
type logWriter struct {
	mask *masker

	mu sync.Mutex
	// partial is the output since the last line or chunk. Its first covered bytes belong to a secret that the chunk before has masked.
	partial []byte
	covered int
	lines   []string
	dropped bool
	// diskFull is set once a line says that the disk is full.
	diskFull bool
}

// newLogWriter hides everything secret that the runner has: what is in spec, and its own tokens.
func newLogWriter(spec Spec, tokens ...string) *logWriter {
	secrets := append([]string{spec.SourceToken}, tokens...)
	for _, secret := range spec.Secrets {
		secrets = append(secrets, string(secret.Value))
	}
	for _, credential := range spec.Signing {
		secrets = append(secrets, credential.Secrets()...)
	}
	return &logWriter{mask: newMasker(secrets)}
}

// shortSecrets names the values that are too short for the log to hide them.
func shortSecrets(spec Spec) []string {
	var names []string
	short := func(value string) bool { return value != "" && len(strings.TrimSpace(value)) < MinSecret }
	for _, secret := range spec.Secrets {
		if short(string(secret.Value)) {
			names = append(names, secret.Name)
		}
	}
	for _, credential := range spec.Signing {
		if slices.ContainsFunc(credential.Secrets(), short) {
			names = append(names, "a password of "+credential.Kind)
		}
	}
	return names
}

func (w *logWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	written := len(p)
	// A zero byte inside a secret would keep it from being found.
	p = bytes.ReplaceAll(p, []byte{0}, nil)
	for {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			break
		}
		w.partial = append(w.partial, p[:i]...)
		w.addLocked(len(w.partial))
		p = p[i+1:]
	}
	w.partial = append(w.partial, p...)
	// A secret that starts in a chunk has to be seen to its end.
	for len(w.partial) > chunkSize+w.mask.longest {
		w.addLocked(chunkSize)
	}
	return written, nil
}

// sawDiskFull reports whether the output said that the disk is full.
func (w *logWriter) sawDiskFull() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.diskFull
}

// addLocked makes a line of the first size bytes of the output that waits.
func (w *logWriter) addLocked(size int) {
	// Masking comes first, so cutting a line cannot leave part of a secret.
	line, covered := w.mask.mask(w.partial, size, w.covered)
	w.partial, w.covered = append(w.partial[:0], w.partial[size:]...), covered
	// C programs write the message with a capital N.
	w.diskFull = w.diskFull || strings.Contains(line, "o space left on device")
	if len(w.lines) >= maxLogQueue {
		w.dropped = true
		return
	}
	line = strings.ToValidUTF8(strings.TrimRight(line, "\r"), "?")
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
		w.addLocked(len(w.partial))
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
