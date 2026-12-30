package launcher

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/gcp"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

type recordingGCP struct {
	gcp.Client
	spec    gcp.Spec
	waited  string
	waitErr error
	deleted string
	status  string
	// listed are the instances of each zone. A zone without an entry does not answer.
	listed map[string][]gcp.Instance
	labels map[string]string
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

func (r *recordingGCP) GetInstanceStatus(context.Context, []byte, string, string, string) (string, error) {
	return r.status, nil
}

func (r *recordingGCP) ListInstances(_ context.Context, _ []byte, _, zone string, labels map[string]string) ([]gcp.Instance, error) {
	r.labels = labels
	instances, ok := r.listed[zone]
	if !ok {
		return nil, errors.New("no answer")
	}
	return instances, nil
}

func TestGCPLaunch(t *testing.T) {
	client := &recordingGCP{}
	l := GCP{Client: client, Project: "p", Zones: []string{"z", "y"}, MachineType: "e2-standard-4", Image: "projects/p/global/images/i",
		Network: "builds", Subnet: "machines", DiskGB: 60, DiskType: "pd-balanced", Deployment: "cloud-test"}
	if places := l.Places(); !slices.Equal(places, []Place{{"z", "e2-standard-4"}, {"y", "e2-standard-4"}}) {
		t.Fatalf("places = %v", places)
	}
	req := Request{RunnerID: "labic-build-1-aa", URL: "https://labic.test", LaunchToken: "tok", MaxMinutes: 30, Place: l.Places()[0]}
	if err := l.Launch(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if client.spec.Name != req.RunnerID || client.spec.MaxRunSeconds != 30*60+int64(store.MachineGrace/time.Second) {
		t.Fatalf("spec = %+v", client.spec)
	}
	if client.waited != "p/z/operation-1" {
		t.Fatalf("waited for %q", client.waited)
	}
	if s := client.spec; s.MachineType != "e2-standard-4" || s.PublicAddress || s.Network != "builds" || s.Subnet != "machines" || s.DiskGB != 60 || s.DiskType != "pd-balanced" {
		t.Fatalf("spec = %+v", s)
	}
	if l := client.spec.Labels; l["managed-by"] != "labic-builds" || l["labic-deployment"] != "cloud-test" {
		t.Fatalf("labels = %+v", l)
	}
	// An accepted request is not a deleted machine.
	client.status = "STOPPING"
	if gone, err := l.Destroy(context.Background(), req.RunnerID, "y"); err != nil || gone || client.deleted != "p/y/labic-build-1-aa" {
		t.Fatalf("deleted = %q, %t, %v", client.deleted, gone, err)
	}
	client.status = "NOT_FOUND"
	if gone, err := l.Destroy(context.Background(), req.RunnerID, ""); err != nil || !gone || client.deleted != "p/z/labic-build-1-aa" {
		t.Fatalf("deleted = %q, %t, %v", client.deleted, gone, err)
	}
	client.listed = map[string][]gcp.Instance{"y": {{Name: "labic-build-2-bb"}}}
	found, err := l.List(context.Background())
	if err == nil || !slices.Equal(found, []Machine{{"labic-build-2-bb", "y"}}) || !maps.Equal(client.labels, client.spec.Labels) {
		t.Fatalf("list = %v with %v, %v", found, client.labels, err)
	}
	req.URL = "https://x' ; id '"
	if err := l.Launch(context.Background(), req); err == nil {
		t.Fatal("a quote in the URL was accepted")
	}
}

func TestFirstPlace(t *testing.T) {
	places := []Place{{Zone: "a"}, {Zone: "b"}, {Zone: "c"}}
	lost := errors.New("connection reset")
	for name, tc := range map[string]struct {
		answers []error
		want    error
		tried   int
	}{
		"room in the first":           {[]error{nil}, nil, 1},
		"room in the last":            {[]error{gcp.ErrCapacity, gcp.ErrConfiguration, nil}, nil, 3},
		"a lost answer ends the list": {[]error{gcp.ErrQuota, lost}, lost, 2},
		"capacity says more":          {[]error{gcp.ErrConfiguration, gcp.ErrCapacity, gcp.ErrConfiguration}, gcp.ErrCapacity, 3},
	} {
		tried := 0
		err := FirstPlace(places, func(at Place) error {
			if at != places[tried] {
				t.Errorf("%s: try %d was %v", name, tried, at)
			}
			tried++
			return tc.answers[tried-1]
		})
		if err != tc.want || tried != tc.tried {
			t.Errorf("%s: %v after %d tries", name, err, tried)
		}
	}
	if FirstPlace(nil, nil) == nil {
		t.Error("no place counts as a machine")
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
	req := Request{URL: "https://labic.test", LaunchToken: "tok", SendBytes: 3000}
	if err := (GCP{Client: client}).Launch(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, tool := range []string{"iptables", "tc", "runuser", "pkill", "shutdown", "poweroff"} {
		code := "0"
		if tool == failing {
			code = "1"
		}
		stub := "#!/bin/sh\necho \"" + tool + " $* $LABIC_URL $LABIC_LAUNCH_TOKEN\" >>\"$CALLS\"\nexit " + code + "\n"
		if err := os.WriteFile(filepath.Join(dir, tool), []byte(stub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	route := "#!/bin/sh\necho \"default via 10.0.0.1 dev ens4 proto dhcp src 10.0.0.2 metric 100 \"\n"
	if err := os.WriteFile(filepath.Join(dir, "ip"), []byte(route), 0o755); err != nil {
		t.Fatal(err)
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
	limits := "tc qdisc replace dev ens4 root handle 1: htb default 1  \n" +
		"tc class add dev ens4 parent 1: classid 1:1 htb rate 200mbit  \n" +
		"tc class add dev ens4 parent 1: classid 1:2 htb rate 1mbit  \n" +
		"tc filter add dev ens4 parent 1: protocol ip prio 1 handle 1 fw classid 1:2  \n" +
		"iptables -t mangle -A OUTPUT ! -o lo -m quota ! --quota 3000 -j MARK --set-mark 1  \n"
	want := block + limits +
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
	if calls, err := runStartup(t, "tc"); err == nil || strings.Contains(calls, "runuser") {
		t.Fatalf("a build started without a limit on what it sends: %v\n%s", err, calls)
	}
}
