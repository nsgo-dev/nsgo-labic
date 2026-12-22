package buildhost

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type fakeDriver struct {
	started chan string
	// failures is how often destroying a machine fails first.
	failures *atomic.Int32
}

func (f fakeDriver) Run(ctx context.Context, m Machine) error {
	f.started <- m.ID
	<-ctx.Done()
	return ctx.Err()
}

func (f fakeDriver) Destroy(context.Context, string) error {
	if f.failures.Add(-1) >= 0 {
		return errors.New("the disk is busy")
	}
	return nil
}

func (fakeDriver) Clean(context.Context) error { return nil }

func TestHostStartsAndStopsMachines(t *testing.T) {
	requests := make(chan SyncRequest)
	answers := make(chan SyncResponse)
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != SyncPath || r.Header.Get("Authorization") != "Bearer token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req SyncRequest
		json.NewDecoder(r.Body).Decode(&req)
		requests <- req
		answer, ok := <-answers
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		json.NewEncoder(w).Encode(answer)
	}))
	defer control.Close()
	driver := fakeDriver{started: make(chan string, 1), failures: &atomic.Int32{}}
	driver.failures.Store(1)
	host := &Host{URL: control.URL, Token: "token", Slots: 1, Interval: time.Millisecond, Driver: driver, HTTP: control.Client()}
	served := make(chan error, 1)
	go func() { served <- host.Serve(t.Context()) }()

	const id = "labic-build-1-aa"
	if req := <-requests; req.Slots != 1 || len(req.Running) != 0 {
		t.Fatalf("first report = %+v", req)
	}
	answers <- SyncResponse{Launch: []Machine{{ID: id, MaxMinutes: 1}, {ID: "someone-elses-vm", MaxMinutes: 1}}}
	if got := <-driver.started; got != id {
		t.Fatalf("started %q", got)
	}
	if req := <-requests; !slices.Equal(req.Running, []string{id}) {
		t.Fatalf("report = %+v", req)
	}
	answers <- SyncResponse{Stop: []string{id}}
	for {
		req := <-requests
		if len(req.Running) == 0 {
			if !slices.Equal(req.Ended, []string{id}) {
				t.Fatalf("report = %+v", req)
			}
			if driver.failures.Load() >= 0 {
				t.Fatal("a machine that still exists was reported as ended")
			}
			break
		}
		answers <- SyncResponse{}
	}
	close(answers)
	if err := <-served; !errors.Is(err, ErrRevoked) {
		t.Fatalf("a revoked host ended with %v", err)
	}
}

// script writes an executable that logs its arguments and environment.
func script(t *testing.T, body string) (command, log string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	dir := t.TempDir()
	command, log = filepath.Join(dir, "tool"), filepath.Join(dir, "log")
	if err := os.WriteFile(command, []byte("#!/bin/sh\nlog='"+log+"'\necho \"$*\" >>\"$log\"\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return command, log
}

func readLog(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

var machine = Machine{ID: "labic-build-7-ab", URL: "https://cloud.test", LaunchToken: "launch-secret", MaxMinutes: 1}

func TestTartDestroysTheMachine(t *testing.T) {
	command, log := script(t, `case "$1" in
run) exec sleep 60 ;;
list) printf 'build-image\nlabic-build-7-ab\n' ;;
exec) grep -q '^run' "$log" || exit 1; if [ "$2" = -i ]; then cat >"$log.stdin"; exit "$(cat "$log.exit" 2>/dev/null || echo 0)"; fi ;;
esac`)
	tart := Tart{Command: command, Image: "build-image", RunArgs: []string{"--net-softnet"}, Poll: time.Millisecond}
	if err := tart.Run(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	calls := readLog(t, log)
	for _, want := range []string{"clone build-image labic-build-7-ab", "run --no-graphics --net-softnet labic-build-7-ab", "delete labic-build-7-ab"} {
		if !strings.Contains(calls, want+"\n") {
			t.Errorf("%q is missing in:\n%s", want, calls)
		}
	}
	if strings.Contains(calls, machine.LaunchToken) {
		t.Error("the process list shows the token")
	}
	if strings.Contains(calls, "delete build-image") {
		t.Error("the image was deleted")
	}
	if input := readLog(t, log+".stdin"); !strings.Contains(input, "LABIC_LAUNCH_TOKEN='launch-secret'") || !strings.Contains(input, "LABIC_URL='https://cloud.test'") {
		t.Errorf("input = %q", input)
	}

	// A failed runner is reported and the machine is still destroyed.
	if err := os.WriteFile(log+".exit", []byte("3"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := tart.Run(t.Context(), machine); err == nil {
		t.Fatal("a failed runner was not reported")
	}
	if n := strings.Count(readLog(t, log), "delete labic-build-7-ab\n"); n != 2 {
		t.Fatalf("deleted %d times", n)
	}
}

func TestDockerRunAndClean(t *testing.T) {
	command, log := script(t, `case "$1" in
run) echo "$LABIC_URL $LABIC_LAUNCH_TOKEN" >"$log.env" ;;
ps) printf 'labic-build-3-cc\nmy-labic-build-db\n' ;;
esac`)
	docker := Docker{Command: command, Image: "runner"}
	if err := docker.Run(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	if err := docker.Clean(t.Context()); err != nil {
		t.Fatal(err)
	}
	calls := readLog(t, log)
	if strings.Contains(calls, machine.LaunchToken) || readLog(t, log+".env") != "https://cloud.test launch-secret\n" {
		t.Fatalf("the token is not passed through the environment:\n%s", calls)
	}
	if !strings.Contains(calls, "rm --force labic-build-7-ab\n") || !strings.Contains(calls, "rm --force labic-build-3-cc\n") {
		t.Fatalf("containers were not removed:\n%s", calls)
	}
	if strings.Contains(calls, "my-labic-build-db") {
		t.Fatal("another container was removed")
	}
}

func TestProcessReportsFailure(t *testing.T) {
	command, _ := script(t, `[ "$LABIC_LAUNCH_TOKEN" = launch-secret ] && echo broken && exit 4`)
	if err := (Process{Runner: command}).Run(t.Context(), machine); err == nil || !strings.Contains(err.Error(), "broken") {
		t.Fatalf("err = %v", err)
	}
}
