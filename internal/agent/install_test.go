package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHostEnrollTokenErrorsAreActionable(t *testing.T) {
	cases := []struct {
		status int
		want   string
	}{
		{http.StatusUnauthorized, "generate a new token"},
		{http.StatusGone, "generate a new token"},
		{http.StatusInternalServerError, "platform returned 500"},
	}
	for _, tc := range cases {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			w.Write([]byte(`{"error":"token was already used"}`))
		}))
		client := &HostClient{BaseURL: ts.URL}
		_, err := client.Enroll(context.Background(), "secret-enrollment-token", HostProfile{Name: "box", OS: "linux", Arch: "amd64"})
		ts.Close()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("status %d error = %v", tc.status, err)
		}
		if strings.Contains(err.Error(), "secret-enrollment-token") {
			t.Fatalf("status %d error leaks the token: %v", tc.status, err)
		}
	}
}

func TestRunnerReadyRequiresActionsRunnerScripts(t *testing.T) {
	dir := t.TempDir()
	host := &HostRunner{RunnerDir: dir, MaxJobs: 1}
	if ok, reason := host.runnerReady(); ok || !strings.Contains(reason, "actions runner") {
		t.Fatalf("empty dir ready = %v reason = %q", ok, reason)
	}
	for _, name := range []string{"config.sh", "run.sh"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if ok, reason := host.runnerReady(); !ok {
		t.Fatalf("installed runner not ready: %q", reason)
	}
	if ok, _ := (&HostRunner{}).runnerReady(); ok {
		t.Fatal("a host without a runner directory is ready")
	}
	custom := &HostRunner{RunnerDir: t.TempDir(), Runner: &fakeRunner{}}
	if ok, _ := custom.runnerReady(); !ok {
		t.Fatal("a custom runner was rejected")
	}
	monitorOnly := &HostRunner{RunnerDir: "", Runner: &fakeRunner{}}
	if ok, _ := monitorOnly.runnerReady(); ok {
		t.Fatal("monitor-only host accepted runner jobs")
	}
}

func TestShellRunnerReportsMissingRunner(t *testing.T) {
	runner := &ShellRunner{Dir: t.TempDir()}
	err := runner.Configure(context.Background(), "https://github.com/acme/one", "registration-secret", "self-hosted")
	if err == nil || !strings.Contains(err.Error(), "actions runner") || !strings.Contains(err.Error(), "install script") {
		t.Fatalf("configure error = %v", err)
	}
	if strings.Contains(err.Error(), "registration-secret") {
		t.Fatalf("configure error leaks the registration token: %v", err)
	}
}

type fakeRunner struct{}

func (f *fakeRunner) Configure(context.Context, string, string, string) error { return nil }
func (f *fakeRunner) Run(context.Context) error                               { return nil }
