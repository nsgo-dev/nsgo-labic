package buildhost

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// cleanupTime bounds destroying one machine.
const cleanupTime = 2 * time.Minute

func output(ctx context.Context, stdin, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.WaitDelay = 10 * time.Second
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		if len(text) > 500 {
			text = text[len(text)-500:]
		}
		return text, fmt.Errorf("%s %s: %w: %s", filepath.Base(name), args[0], err, text)
	}
	return text, nil
}

// removeListed runs remove for each machine in a list of names.
func removeListed(list string, remove func(id string) error) error {
	var errs []error
	for _, name := range strings.Fields(list) {
		if machineIDPattern.MatchString(name) {
			errs = append(errs, remove(name))
		}
	}
	return errors.Join(errs...)
}

// Tart runs each build in a new macOS or Linux virtual machine on an Apple
// silicon Mac, cloned from an image that holds the runner.
type Tart struct {
	// Command is the tart executable.
	Command string
	Image   string
	// RunArgs are added to "tart run", for example --net-softnet.
	RunArgs []string
	// Poll is the wait between checks that the machine has booted.
	Poll time.Duration
}

func (t Tart) Run(ctx context.Context, m Machine) (err error) {
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTime)
		defer cancel()
		err = errors.Join(err, t.Destroy(cleanup, m.ID))
	}()
	if _, err := output(ctx, "", t.Command, "clone", t.Image, m.ID); err != nil {
		return err
	}
	// The virtual machine lives as long as this command.
	power, off := context.WithCancel(ctx)
	defer off()
	vm := exec.CommandContext(power, t.Command, append(append([]string{"run", "--no-graphics"}, t.RunArgs...), m.ID)...)
	if err := vm.Start(); err != nil {
		return fmt.Errorf("tart run: %w", err)
	}
	stopped := make(chan error, 1)
	go func() { stopped <- vm.Wait() }()
	defer func() {
		off()
		<-stopped
	}()

	boot, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	for {
		if _, err := output(boot, "", t.Command, "exec", m.ID, "/usr/bin/true"); err == nil {
			break
		}
		select {
		case err := <-stopped:
			stopped <- err
			return fmt.Errorf("the virtual machine stopped while booting: %w", errors.Join(err, errors.New("tart run ended")))
		case <-boot.Done():
			return errors.New("the virtual machine did not boot in time")
		case <-time.After(t.Poll):
		}
	}
	// The token goes through standard input, so no process list shows it.
	script := "export LABIC_URL=" + quote(m.URL) + " LABIC_LAUNCH_TOKEN=" + quote(m.LaunchToken) + "\nexec /usr/local/bin/labic-build-runner\n"
	_, err = output(ctx, script, t.Command, "exec", "-i", m.ID, "/bin/zsh", "-l", "-s")
	return err
}

func quote(value string) string { return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'" }

func (t Tart) Destroy(ctx context.Context, id string) error {
	list, err := output(ctx, "", t.Command, "list", "--source", "local", "--quiet")
	if err != nil {
		return err
	}
	return removeListed(list, func(name string) error {
		if name != id {
			return nil
		}
		// Stopping fails when the machine is off, which is fine.
		_, _ = output(ctx, "", t.Command, "stop", "--timeout", "5", id)
		_, err := output(ctx, "", t.Command, "delete", id)
		return err
	})
}

func (t Tart) Clean(ctx context.Context) error {
	list, err := output(ctx, "", t.Command, "list", "--source", "local", "--quiet")
	if err != nil {
		return err
	}
	return removeListed(list, func(name string) error { return t.Destroy(ctx, name) })
}

// Docker runs each build in a new container. Containers share the host's
// kernel, so one host must serve one customer only.
type Docker struct {
	Command string
	Image   string
	RunArgs []string
}

func (d Docker) Run(ctx context.Context, m Machine) (err error) {
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTime)
		defer cancel()
		err = errors.Join(err, d.Destroy(cleanup, m.ID))
	}()
	args := append([]string{"run", "--rm", "--name", m.ID, "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--pids-limit", "4096", "--env", "LABIC_URL", "--env", "LABIC_LAUNCH_TOKEN"}, d.RunArgs...)
	cmd := exec.CommandContext(ctx, d.Command, append(args, d.Image)...)
	// Docker reads the values from its own environment, so no process list
	// shows the token.
	cmd.Env = append(os.Environ(), "LABIC_URL="+m.URL, "LABIC_LAUNCH_TOKEN="+m.LaunchToken)
	cmd.WaitDelay = 10 * time.Second
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("docker run: %w: %s", err, strings.TrimSpace(string(out[max(0, len(out)-500):])))
	}
	return nil
}

func (d Docker) Destroy(ctx context.Context, id string) error {
	out, err := output(ctx, "", d.Command, "rm", "--force", id)
	if err != nil && strings.Contains(out, "No such container") {
		return nil
	}
	return err
}

func (d Docker) Clean(ctx context.Context) error {
	list, err := output(ctx, "", d.Command, "ps", "--all", "--filter", "name="+machinePrefix, "--format", "{{.Names}}")
	if err != nil {
		return err
	}
	return removeListed(list, func(name string) error { return d.Destroy(ctx, name) })
}

// Process runs the runner directly on the host. Nothing isolates builds from
// the host or from each other, so it is only for hosts that build code their
// owner trusts, and for machines that are disposable themselves, such as CI.
type Process struct {
	// Runner is the labic-build-runner executable.
	Runner string
}

func (p Process) Run(ctx context.Context, m Machine) error {
	cmd := exec.CommandContext(ctx, p.Runner)
	cmd.Env = append(os.Environ(), "LABIC_URL="+m.URL, "LABIC_LAUNCH_TOKEN="+m.LaunchToken)
	// The runner deletes its workspace when it is interrupted.
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = time.Minute
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("build runner: %w: %s", err, strings.TrimSpace(string(out[max(0, len(out)-500):])))
	}
	return nil
}

// Destroy has nothing to do: Run waits for the runner, which deletes its files.
func (Process) Destroy(context.Context, string) error { return nil }

func (Process) Clean(context.Context) error { return nil }
