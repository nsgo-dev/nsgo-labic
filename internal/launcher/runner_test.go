package launcher

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/gcp"
)

func runnerClass() config.RunnerClass {
	return config.RunnerClass{
		Label: "labic-linux", OS: "linux", Arch: "x64", Project: "p", Image: "projects/images/global/images/family/ci",
		DiskGB: 100, DiskType: "pd-balanced", Spot: true, NestedVirtualization: true, Network: "runners", Subnet: "runners", Sudo: true, MaxMinutes: 60,
	}
}

func runnerRequest() RunnerRequest {
	return RunnerRequest{
		Name: "labic-job-1", Zone: "us-central1-a", MachineType: "n2-standard-8", JITConfig: "eyJhIjoiYiJ9Cg==",
		PackageURL: "https://github.test/actions-runner.tar.gz", PackageSHA256: strings.Repeat("ab", 32), Deployment: "cloud-test",
	}
}

func TestLaunchRunner(t *testing.T) {
	client := &recordingGCP{}
	if err := LaunchRunner(context.Background(), client, runnerClass(), runnerRequest()); err != nil {
		t.Fatal(err)
	}
	s := client.spec
	if s.Project != "p" || s.Zone != "us-central1-a" || s.MachineType != "n2-standard-8" || s.Image != runnerClass().Image || !s.Spot || !s.NestedVirtualization || s.PublicAddress || s.Network != "runners" || s.Subnet != "runners" || s.DiskGB != 100 || s.DiskType != "pd-balanced" {
		t.Fatalf("spec = %+v", s)
	}
	if s.MaxRunSeconds != 75*60 {
		t.Fatalf("the machine lives %d seconds", s.MaxRunSeconds)
	}
	if s.Labels["managed-by"] != "labic-runners" || s.Labels["labic-deployment"] != "cloud-test" {
		t.Fatalf("labels = %+v", s.Labels)
	}
	if s.Metadata["block-project-ssh-keys"] != "true" || !strings.Contains(s.Metadata["startup-script"], runnerRequest().JITConfig) {
		t.Fatalf("metadata = %+v", s.Metadata)
	}
	if client.waited != "p/us-central1-a/operation-1" {
		t.Fatalf("waited for %q", client.waited)
	}
	client.waitErr = gcp.ErrCapacity
	if err := LaunchRunner(context.Background(), client, runnerClass(), runnerRequest()); !errors.Is(err, gcp.ErrCapacity) {
		t.Fatalf("a full zone = %v", err)
	}
}

func TestOnlyAClassGivesAPublicAddress(t *testing.T) {
	client, class := &recordingGCP{}, runnerClass()
	for _, public := range []bool{false, true} {
		class.PublicAddress = public
		if err := LaunchRunner(context.Background(), client, class, runnerRequest()); err != nil {
			t.Fatal(err)
		}
		if s := client.spec; s.PublicAddress != public || s.Network != class.Network || s.Subnet != class.Subnet {
			t.Fatalf("public address %v: spec = %+v", public, s)
		}
	}
}

func TestLaunchWindowsRunner(t *testing.T) {
	client := &recordingGCP{}
	class := runnerClass()
	class.OS, class.NestedVirtualization, class.Interactive = "windows", false, true
	if err := LaunchRunner(context.Background(), client, class, runnerRequest()); err != nil {
		t.Fatal(err)
	}
	script := client.spec.Metadata["windows-startup-script-ps1"]
	if client.spec.Metadata["startup-script"] != "" || client.spec.Metadata["disable-account-manager"] != "true" {
		t.Fatalf("metadata = %+v", client.spec.Metadata)
	}
	if !client.spec.Display {
		t.Error("the desktop has no virtual display")
	}
	for _, want := range []string{"$sudo = 'true' -eq 'true'", "$interactive = 'true' -eq 'true'", "'" + runnerRequest().JITConfig + "'", "169.254.169.254"} {
		if !strings.Contains(script, want) {
			t.Errorf("the script lacks %s", want)
		}
	}
	if strings.Contains(script, "@SUDO@") || strings.Contains(script, "@JIT_CONFIG@") || strings.Contains(script, "Stop-Computer") {
		t.Fatal(script)
	}
}

func TestLaunchRunnerRefusesQuotes(t *testing.T) {
	for name, change := range map[string]func(*RunnerRequest){
		"configuration": func(r *RunnerRequest) { r.JITConfig = "a'; id; '" },
		"empty":         func(r *RunnerRequest) { r.JITConfig = "" },
		"url":           func(r *RunnerRequest) { r.PackageURL = "https://x.test/' ; id '" },
		"http":          func(r *RunnerRequest) { r.PackageURL = "http://x.test/runner" },
		"checksum":      func(r *RunnerRequest) { r.PackageSHA256 = "" },
	} {
		client, req := &recordingGCP{}, runnerRequest()
		change(&req)
		if err := LaunchRunner(context.Background(), client, runnerClass(), req); err == nil || client.spec.Name != "" {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// runRunnerStartup runs the Linux startup script with stand-ins for the machine's tools, in a directory of its own, and returns the tools it called.
func runRunnerStartup(t *testing.T, sudo, installed bool, failing string) (string, error) {
	t.Helper()
	client, class := &recordingGCP{}, runnerClass()
	class.Sudo = sudo
	if err := LaunchRunner(context.Background(), client, class, runnerRequest()); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	home := filepath.Join(dir, "actions-runner")
	if installed {
		if err := os.Mkdir(home, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, "run.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, tool := range []string{"iptables", "id", "useradd", "usermod", "getent", "chown", "curl", "sha256sum", "tar", "ldconfig", "loginctl", "timeout", "runuser", "pkill", "shutdown", "poweroff"} {
		script := "#!/bin/sh\necho \"" + tool + " $* [$ACTIONS_RUNNER_INPUT_JITCONFIG]\" >>\"$CALLS\"\n"
		switch tool {
		case failing:
			script += "exit 1\n"
		case "id":
			script += "echo 1001\n"
		case "ldconfig":
			script += "echo libicuuc.so\n"
		}
		if err := os.WriteFile(filepath.Join(dir, tool), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	calls := filepath.Join(dir, "calls")
	cmd := exec.Command("/bin/sh", "-c", strings.NewReplacer("/opt/actions-runner", home, "/etc/sudoers.d", dir).Replace(client.spec.Metadata["startup-script"]))
	cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "CALLS=" + calls, "HOME=" + dir}
	runErr := cmd.Run()
	log, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(log), dir, "DIR"), runErr
}

func TestRunnerStartupScript(t *testing.T) {
	block := "iptables -I OUTPUT -d 169.254.169.254 -p tcp ! --dport 53 -m owner ! --uid-owner 0 -j REJECT []\n"
	run := "runuser --login runner --whitelist-environment=XDG_RUNTIME_DIR,ACTIONS_RUNNER_INPUT_JITCONFIG --command=DIR/actions-runner/run.sh [" + runnerRequest().JITConfig + "]\n"

	// The machine kills what the job left, and never shuts down, whatever the runner answers.
	for _, failing := range []string{"", "runuser", "loginctl"} {
		calls, err := runRunnerStartup(t, false, true, failing)
		if err != nil || !strings.HasPrefix(calls, block) || !strings.Contains(calls, run+"pkill -KILL -u runner") || strings.Contains(calls, "shutdown") || strings.Contains(calls, "poweroff") {
			t.Fatalf("with failing %q: %v\n%s", failing, err, calls)
		}
		if strings.Contains(calls, "curl") || strings.Contains(calls, "usermod") {
			t.Fatalf("an image with the runner, without sudo:\n%s", calls)
		}
	}
	// Only the runner gets the configuration, and through its environment rather than the arguments that every process can read.
	calls, _ := runRunnerStartup(t, true, true, "")
	if strings.Count(calls, runnerRequest().JITConfig) != 2 || !strings.Contains(calls, "usermod -aG docker runner") {
		t.Fatalf("with sudo:\n%s", calls)
	}
	calls, err := runRunnerStartup(t, false, false, "")
	if err != nil || !strings.Contains(calls, runnerRequest().PackageURL) || !strings.Contains(calls, "sha256sum -c -") || !strings.Contains(calls, run) {
		t.Fatalf("an image without the runner: %v\n%s", err, calls)
	}
	// No job starts with the metadata server open, or with a package that is not GitHub's.
	for _, failing := range []string{"iptables", "sha256sum", "curl"} {
		if calls, err := runRunnerStartup(t, false, false, failing); err == nil || strings.Contains(calls, "runuser") {
			t.Fatalf("with failing %s: %v\n%s", failing, err, calls)
		}
	}
}
