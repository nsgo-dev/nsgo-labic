package buildrunner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"time"
)

const (
	nsgoModule = "github.com/nsgo-dev/nsgo"
	nsgoTool   = nsgoModule + "/cmd/nsgo"
)

// goMod is what "go mod edit -json" prints, as far as it decides which nsgo
// builds the app.
type goMod struct {
	Module  struct{ Path string }
	Require []struct{ Path, Version string }
	Replace []struct {
		Old, New struct{ Path, Version string }
	}
	Tool []struct{ Path string }
}

// chooseNSGo returns the version of nsgo to run in place of the machine's own,
// or an empty string to run that one. An app that declares nsgo as a tool gets
// the machine's: nsgo itself hands over to the version in go.mod.
func chooseNSGo(mod goMod, installed string) (string, error) {
	at := slices.IndexFunc(mod.Require, func(r struct{ Path, Version string }) bool { return r.Path == nsgoModule })
	if at < 0 || slices.ContainsFunc(mod.Tool, func(t struct{ Path string }) bool { return t.Path == nsgoTool }) {
		return "", nil
	}
	required := mod.Require[at].Version
	for _, r := range mod.Replace {
		if r.Old.Path == nsgoModule && (r.Old.Version == "" || r.Old.Version == required) {
			return "", fmt.Errorf("go.mod replaces %s, so the build needs nsgo as a tool of the app: run \"go get -tool %s@%s\" and commit go.mod and go.sum", nsgoModule, nsgoTool, required)
		}
	}
	if required == installed {
		return "", nil
	}
	return required, nil
}

// appNSGo returns the command that runs the nsgo of the app in dir, and writes
// its version to the log.
func (r *Runner) appNSGo(ctx context.Context, dir string, env []string, logs io.Writer) ([]string, error) {
	output := func(env []string, name string, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Dir, cmd.Env = dir, env
		killTree(cmd)
		cmd.WaitDelay = 10 * time.Second
		out, err := cmd.Output()
		if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exit.Stderr)))
		}
		return string(out), err
	}
	// A workspace has no go.mod of its own that could be read here.
	raw, err := output(append(slices.Clone(env), "GOWORK=off"), r.Go, "mod", "edit", "-json")
	if err != nil {
		return nil, fmt.Errorf("read the app's go.mod: %w", err)
	}
	var mod goMod
	if err := json.Unmarshal([]byte(raw), &mod); err != nil {
		return nil, fmt.Errorf("read the app's go.mod: %w", err)
	}
	version, err := output(append(slices.Clone(env), "NSGO_NO_DELEGATE=1"), r.Command, "version")
	if err != nil {
		return nil, fmt.Errorf("nsgo version failed: %w", err)
	}
	// The line is "nsgo v0.8.0", with a note after it when go.mod pins another version.
	installed, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimSpace(version), "nsgo "), " ")
	command := []string{r.Command}
	if mod.Module.Path == nsgoModule {
		// The examples in NSGo's own repository are built with the nsgo of the same commit. nsgo does not hand over to it there.
		fmt.Fprintln(logs, "This is NSGo's own repository, so the nsgo of this commit is compiled first")
		command = []string{r.Go, "run", nsgoTool}
		return command, r.nsgo(ctx, command, dir, env, logs, "version")
	}
	required, err := chooseNSGo(mod, installed)
	if err != nil {
		return nil, err
	}
	if required != "" {
		fmt.Fprintf(logs, "go.mod requires NSGo %s and this machine has %s, so that version of nsgo is compiled first\n", required, installed)
		command = []string{r.Go, "run", nsgoTool + "@" + required}
	}
	return command, r.nsgo(ctx, command, dir, env, logs, "version")
}
