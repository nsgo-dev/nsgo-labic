package agent

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestReadRunnerLogEntriesTracksOffsetsAndRotation(t *testing.T) {
	dir := t.TempDir()
	diag := filepath.Join(dir, "_diag")
	if err := os.MkdirAll(diag, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(diag, "Runner_01.log")
	if err := os.WriteFile(logPath, []byte("line1\npart"), 0o644); err != nil {
		t.Fatal(err)
	}
	var cursor runnerLogCursor
	entries := readRunnerLogEntries(dir, &cursor)
	if len(entries) != 1 || entries[0].Text != "line1" || entries[0].Offset != 0 || entries[0].File != "Runner_01.log" {
		t.Fatalf("first entries = %+v", entries)
	}
	appendText := func(path, text string) {
		handle, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		defer handle.Close()
		handle.WriteString(text)
	}
	appendText(logPath, "ial\nline2\n")
	entries = readRunnerLogEntries(dir, &cursor)
	if len(entries) != 2 || entries[0].Text != "partial" || entries[0].Offset != 6 ||
		entries[1].Text != "line2" || entries[1].Offset != 14 {
		t.Fatalf("second entries = %+v", entries)
	}
	// A new runner log file resets the offset for the new file.
	newPath := filepath.Join(diag, "Runner_02.log")
	if err := os.WriteFile(newPath, []byte("fresh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	entries = readRunnerLogEntries(dir, &cursor)
	if len(entries) != 1 || entries[0].Text != "fresh" || entries[0].Offset != 0 || entries[0].File != "Runner_02.log" {
		t.Fatalf("rotated entries = %+v", entries)
	}
}

func TestRunnerLogRedactionAndTruncation(t *testing.T) {
	line := "token=supersecret ghp_" + strings.Repeat("b", 30) + " Bearer abcdefghijklmnop"
	redacted := redactRunnerLogLine(line)
	for _, secret := range []string{"supersecret", "ghp_", "abcdefghijklmnop"} {
		if strings.Contains(redacted, secret) {
			t.Fatalf("secret %q remains in %q", secret, redacted)
		}
	}
	if !strings.Contains(redacted, "[redacted]") {
		t.Fatalf("redacted line = %q", redacted)
	}
	long := strings.Repeat("x", 900)
	if got := truncateRunnerLogLine(long); len(got) > runnerLogLineMax+len("…") {
		t.Fatalf("long line length = %d", len(got))
	}
}

func TestWatchSlotStreamsLogsAndRetriesSameBatch(t *testing.T) {
	var mu sync.Mutex
	var attempts int
	received := []RunnerLogBatch{}
	done := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/agents/runners/logs" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer agent-token" {
			http.Error(w, "bad token", http.StatusUnauthorized)
			return
		}
		var batch RunnerLogBatch
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		mu.Lock()
		attempts++
		first := attempts == 1
		if !first {
			received = append(received, batch)
			select {
			case <-done:
			default:
				close(done)
			}
		}
		mu.Unlock()
		if first {
			http.Error(w, "try again", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer ts.Close()

	dir := t.TempDir()
	diag := filepath.Join(dir, "_diag")
	if err := os.MkdirAll(diag, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(diag, "Runner_01.log")
	secretLine := "hello token=supersecret ghp_" + strings.Repeat("c", 30)
	if err := os.WriteFile(logPath, []byte(secretLine+"\nsecond\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	host := &HostRunner{
		Client:     &HostClient{BaseURL: ts.URL},
		agentToken: "agent-token",
		JobPoll:    10 * time.Millisecond,
		Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	slot := &runnerSlot{Name: "labic-1-1", Dir: dir}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go host.watchSlot(ctx, slot, runnerLogCursor{})

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("logs were not delivered")
	}
	// Give the retry loop a moment to make sure the batch is not sent twice.
	time.Sleep(50 * time.Millisecond)
	cancel()

	mu.Lock()
	defer mu.Unlock()
	if attempts < 2 {
		t.Fatalf("attempts = %d", attempts)
	}
	if len(received) != 1 {
		t.Fatalf("successful batches = %+v", received)
	}
	batch := received[0]
	if batch.RunnerName != "labic-1-1" || batch.LogFile != "Runner_01.log" || batch.StartOffset != 0 {
		t.Fatalf("batch = %+v", batch)
	}
	if len(batch.Lines) != 2 || batch.Lines[1] != "second" || !strings.HasPrefix(batch.Lines[0], "hello ") {
		t.Fatalf("batch lines = %+v", batch.Lines)
	}
	if strings.Contains(batch.Lines[0], "supersecret") || strings.Contains(batch.Lines[0], "ghp_") {
		t.Fatalf("secret leaked in batch: %q", batch.Lines[0])
	}
}

func TestWatchSlotStreamsNewLinesIncrementally(t *testing.T) {
	var mu sync.Mutex
	received := []RunnerLogBatch{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var batch RunnerLogBatch
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		mu.Lock()
		received = append(received, batch)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer ts.Close()

	dir := t.TempDir()
	diag := filepath.Join(dir, "_diag")
	if err := os.MkdirAll(diag, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(diag, "Runner_01.log")
	if err := os.WriteFile(logPath, []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	host := &HostRunner{Client: &HostClient{BaseURL: ts.URL}, agentToken: "agent-token", JobPoll: 10 * time.Millisecond,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	slot := &runnerSlot{Name: "labic-1-2", Dir: dir}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go host.watchSlot(ctx, slot, runnerLogCursor{})

	deadline := time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		n := len(received)
		mu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("first line was not sent")
		}
		time.Sleep(10 * time.Millisecond)
	}
	handle, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	handle.WriteString("two\n")
	handle.Close()
	for {
		mu.Lock()
		count := 0
		for _, batch := range received {
			count += len(batch.Lines)
		}
		mu.Unlock()
		if count >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("second line was not sent")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	mu.Lock()
	defer mu.Unlock()
	seen := map[string]bool{}
	for _, batch := range received {
		for _, line := range batch.Lines {
			if seen[line] {
				t.Fatalf("duplicate line %q", line)
			}
			seen[line] = true
		}
	}
	if !seen["one"] || !seen["two"] {
		t.Fatalf("lines = %+v", seen)
	}
}
