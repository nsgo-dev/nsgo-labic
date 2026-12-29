package launcher

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/gcp"
)

type recordingGCP struct {
	gcp.Client
	spec    gcp.Spec
	waited  string
	waitErr error
	deleted string
}

func (r *recordingGCP) CreateInstance(_ context.Context, _ []byte, spec gcp.Spec) (string, error) {
	r.spec = spec
	return "operation-1", nil
}

func (r *recordingGCP) WaitOperation(_ context.Context, _ []byte, project, zone, operation string) error {
	r.waited = project + "/" + zone + "/" + operation
	return r.waitErr
}

func (r *recordingGCP) DeleteInstance(_ context.Context, _ []byte, project, zone, name string) error {
	r.deleted = project + "/" + zone + "/" + name
	return nil
}

func TestGCPLaunch(t *testing.T) {
	client := &recordingGCP{}
	l := GCP{Client: client, Project: "p", Zone: "z", MachineType: "e2-standard-4", Image: "projects/p/global/images/i",
		Network: "builds", Subnet: "machines", DiskGB: 60, DiskType: "pd-balanced", Deployment: "cloud-test"}
	req := Request{RunnerID: "labic-build-1-aa", URL: "https://labic.test", LaunchToken: "tok", MaxMinutes: 30}
	if err := l.Launch(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if client.spec.Name != req.RunnerID || client.spec.MaxRunSeconds != 45*60 {
		t.Fatalf("spec = %+v", client.spec)
	}
	if client.waited != "p/z/operation-1" {
		t.Fatalf("waited for %q", client.waited)
	}
	if s := client.spec; s.PublicAddress || s.Network != "builds" || s.Subnet != "machines" || s.DiskGB != 60 || s.DiskType != "pd-balanced" {
		t.Fatalf("spec = %+v", s)
	}
	if l := client.spec.Labels; l["managed-by"] != "labic-builds" || l["labic-deployment"] != "cloud-test" {
		t.Fatalf("labels = %+v", l)
	}
	if err := l.Destroy(context.Background(), req.RunnerID); err != nil || client.deleted != "p/z/labic-build-1-aa" {
		t.Fatalf("deleted = %q, %v", client.deleted, err)
	}
	req.URL = "https://x' ; id '"
	if err := l.Launch(context.Background(), req); err == nil {
		t.Fatal("a quote in the URL was accepted")
	}
}

func TestGCPLaunchReportsTheOperation(t *testing.T) {
	client := &recordingGCP{waitErr: gcp.ErrCapacity}
	l := GCP{Client: client}
	if err := l.Launch(context.Background(), Request{}); !errors.Is(err, gcp.ErrCapacity) {
		t.Fatalf("launch = %v", err)
	}
	// The machine may still start when only the time to wait is over.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	client.waitErr = ctx.Err()
	if err := l.Launch(ctx, Request{}); err != nil {
		t.Fatalf("launch with an unfinished operation = %v", err)
	}
}

// runStartup runs the startup script of a launch with stand-ins for the machine's tools, and returns the tools it called.
func runStartup(t *testing.T, failing string) (string, error) {
	t.Helper()
	client := &recordingGCP{}
	req := Request{URL: "https://labic.test", LaunchToken: "tok"}
	if err := (GCP{Client: client}).Launch(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, tool := range []string{"iptables", "runuser", "pkill", "shutdown", "poweroff"} {
		code := "0"
		if tool == failing {
			code = "1"
		}
		stub := "#!/bin/sh\necho \"" + tool + " $* $LABIC_URL $LABIC_LAUNCH_TOKEN\" >>\"$CALLS\"\nexit " + code + "\n"
		if err := os.WriteFile(filepath.Join(dir, tool), []byte(stub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	calls := filepath.Join(dir, "calls")
	cmd := exec.Command("/bin/sh", "-c", client.spec.Metadata["startup-script"])
	cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "CALLS=" + calls}
	runErr := cmd.Run()
	log, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	return string(log), runErr
}

func TestGCPStartupScript(t *testing.T) {
	block := "iptables -I OUTPUT -d 169.254.169.254 -p tcp ! --dport 53 -m owner ! --uid-owner 0 -j REJECT  \n"
	want := block +
		"runuser -u builder --preserve-environment -- /usr/local/bin/labic-build-runner https://labic.test tok\n" +
		"pkill -KILL -u builder https://labic.test tok\n"
	// The machine is cleaned up, and never shut down, whatever the runner answers.
	for _, failing := range []string{"", "runuser"} {
		if calls, err := runStartup(t, failing); err != nil || calls != want {
			t.Fatalf("with failing %q: %v\n%s", failing, err, calls)
		}
	}
	if calls, err := runStartup(t, "iptables"); err == nil || calls != block {
		t.Fatalf("a build started with the metadata server open: %v\n%s", err, calls)
	}
}
