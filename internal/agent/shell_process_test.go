//go:build !windows

package agent

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestShellRunnerConfigureKeepsRegistrationReusable(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$(dirname \"$0\")/args\"\n"
	if err := os.WriteFile(filepath.Join(dir, "config.sh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	runner := &ShellRunner{Dir: dir}
	if err := runner.Configure(context.Background(), "https://github.com/acme/one", "token", "self-hosted,labic-macos-arm64"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "args"))
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSpace(string(raw)), "\n")
	joined := strings.Join(args, " ")
	if strings.Contains(joined, "--ephemeral") {
		t.Fatalf("configure args include --ephemeral: %s", joined)
	}
	for _, want := range []string{"--unattended", "--replace", "--url", "https://github.com/acme/one", "--token", "token"} {
		found := false
		for _, arg := range args {
			if arg == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("configure args missing %q: %s", want, joined)
		}
	}
}

func TestShellRunnerStopKillsProcessGroup(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\nsleep 30 &\nchild=$!\nprintf '%s\\n' \"$child\" > \"$(dirname \"$0\")/child.pid\"\nwait \"$child\"\n"
	if err := os.WriteFile(filepath.Join(dir, "run.sh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- (&ShellRunner{Dir: dir}).Run(ctx) }()
	pidPath := filepath.Join(dir, "child.pid")
	deadline := time.Now().Add(3 * time.Second)
	var child int
	for {
		raw, err := os.ReadFile(pidPath)
		if err == nil && strings.TrimSpace(string(raw)) != "" {
			child, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("runner script did not start its child")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if child <= 0 {
		cancel()
		t.Fatalf("invalid child pid %d", child)
	}
	defer syscall.Kill(child, syscall.SIGKILL)
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("runtime error expected after cancellation")
		}
	case <-time.After(4 * time.Second):
		t.Fatal("runner script did not stop after cancellation")
	}
	deadline = time.Now().Add(2 * time.Second)
	for {
		if err := syscall.Kill(child, 0); err == syscall.ESRCH {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("child process %d is still alive", child)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
