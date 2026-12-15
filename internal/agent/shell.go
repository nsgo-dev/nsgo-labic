package agent

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"
)

// ShellRunner drives the GitHub Actions runner scripts that ship with the
// actions runner package. The package itself is not downloaded here.
type ShellRunner struct {
	Dir     string
	WorkDir string
	Name    string
	Out     io.Writer
}

func scriptName(base string) string {
	if runtime.GOOS == "windows" {
		return base + ".cmd"
	}
	return base + ".sh"
}

func (r *ShellRunner) Configure(ctx context.Context, repositoryURL, registrationToken, labels string) error {
	// Keep the runner registration reusable across jobs.
	args := []string{
		"--unattended",
		"--replace",
		"--url", repositoryURL,
		"--token", registrationToken,
		"--labels", labels,
	}
	if r.Name != "" {
		args = append(args, "--name", r.Name)
	}
	if r.WorkDir != "" {
		args = append(args, "--work", r.WorkDir)
	}
	return r.runScript(ctx, scriptName("config"), args...)
}

func (r *ShellRunner) Run(ctx context.Context) error {
	return r.runScript(ctx, scriptName("run"))
}

func (r *ShellRunner) runScript(ctx context.Context, name string, args ...string) error {
	path := filepath.Join(r.Dir, name)
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("actions runner script %s is missing; run the install script or pass --runner-dir", path)
	}
	cmd := exec.Command(path, args...)
	configureProcessGroup(cmd)
	cmd.Dir = r.Dir
	cmd.Stdout = r.Out
	cmd.Stderr = r.Out
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		_ = terminateProcess(cmd.Process)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = killProcessGroup(cmd.Process)
			<-done
		}
		return ctx.Err()
	}
}
