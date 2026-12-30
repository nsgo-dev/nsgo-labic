// Package launcher creates and destroys the disposable machine of one build.
package launcher

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/nsgo-dev/nsgo-labic/internal/gcp"
)

// Request describes the machine of one build. The token starts that build only
// and works once.
type Request struct {
	RunnerID    string
	URL         string
	LaunchToken string
	MaxMinutes  int64
	// SendBytes is what the machine may send at full speed. Only GCP machines have this limit.
	SendBytes int64
	Place     Place
}

// Machine is one machine that a launcher found.
type Machine struct {
	Name string
	Zone string
}

// Launcher creates one machine per build.
type Launcher interface {
	// Places are where Launch may create a machine, best first.
	Places() []Place
	Launch(ctx context.Context, req Request) error
	// Destroy asks for the end of a machine, and reports whether it is gone. It is called again until it is.
	Destroy(ctx context.Context, name, zone string) (gone bool, err error)
	// List returns the machines that carry the labels of this control plane. When one place does not answer, it returns the machines of the others and an error.
	List(ctx context.Context) ([]Machine, error)
}

// labels mark the machines that one part of a control plane made. Builds and on-demand runners can share a project, and each deletes only machines with its own two labels.
func labels(managedBy, deployment string) map[string]string {
	return map[string]string{"managed-by": managedBy, "labic-deployment": deployment}
}

func buildLabels(deployment string) map[string]string { return labels("labic-builds", deployment) }

// Docker runs builds in containers on the control plane's host. Containers
// share its kernel, so this is for demonstrations and CI only.
type Docker struct {
	Image   string
	Network string
	// Deployment labels the containers of this control plane. Without it, List finds nothing, because the containers can belong to another one.
	Deployment string
}

func (d Docker) Places() []Place { return []Place{{}} }

func (d Docker) Launch(ctx context.Context, req Request) error {
	args := []string{"run", "--detach", "--rm", "--name", req.RunnerID,
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--pids-limit", "4096",
		// Docker reads both values from its own environment, which keeps the
		// token out of the process list.
		"--env", "LABIC_URL", "--env", "LABIC_LAUNCH_TOKEN"}
	for key, value := range buildLabels(d.Deployment) {
		args = append(args, "--label", key+"="+value)
	}
	if d.Network != "" {
		args = append(args, "--network", d.Network)
	}
	cmd := exec.CommandContext(ctx, "docker", append(args, d.Image)...)
	cmd.Env = append(os.Environ(), "LABIC_URL="+req.URL, "LABIC_LAUNCH_TOKEN="+req.LaunchToken)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("docker run: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (d Docker) Destroy(ctx context.Context, name, _ string) (bool, error) {
	out, err := exec.CommandContext(ctx, "docker", "rm", "--force", name).CombinedOutput()
	if err != nil && !strings.Contains(string(out), "No such container") {
		return false, fmt.Errorf("docker rm: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return true, nil
}

func (d Docker) List(ctx context.Context) ([]Machine, error) {
	if d.Deployment == "" {
		return nil, nil
	}
	args := []string{"ps", "--all", "--format", "{{.Names}}"}
	for key, value := range buildLabels(d.Deployment) {
		args = append(args, "--filter", "label="+key+"="+value)
	}
	out, err := exec.CommandContext(ctx, "docker", args...).Output()
	if err != nil {
		return nil, fmt.Errorf("docker ps: %w", err)
	}
	machines := []Machine{}
	for _, name := range strings.Fields(string(out)) {
		machines = append(machines, Machine{Name: name})
	}
	return machines, nil
}

// gcpStartup is the startup script of a machine, with places for the URL, the launch token and SendBytes.
//
//go:embed gcp-startup.sh
var gcpStartup string

// GCP creates one Compute Engine instance per build. The image must hold the
// runner at /usr/local/bin/labic-build-runner, iptables, iproute2 and a "builder" user.
// Instances get no service account and no public address, so the network needs
// Cloud NAT.
type GCP struct {
	Client      gcp.Client
	Credentials []byte
	Project     string
	// Zones are tried in this order.
	Zones       []string
	MachineType string
	Image       string
	Network     string
	Subnet      string
	DiskGB      int64
	DiskType    string
	// Deployment labels the machines of this control plane.
	Deployment string
}

func (g GCP) Places() []Place {
	places := make([]Place, 0, len(g.Zones))
	for _, zone := range g.Zones {
		places = append(places, Place{Zone: zone, MachineType: g.MachineType})
	}
	return places
}

func (g GCP) Launch(ctx context.Context, req Request) error {
	if strings.ContainsAny(req.URL+req.LaunchToken, "'\n") {
		return errors.New("launcher: invalid character in the runner settings")
	}
	script := strings.NewReplacer("@LABIC_URL@", req.URL, "@LABIC_LAUNCH_TOKEN@", req.LaunchToken, "@LABIC_SEND_BYTES@", strconv.FormatInt(req.SendBytes, 10)).Replace(gcpStartup)
	return create(ctx, g.Client, g.Credentials, gcp.Spec{
		Project: g.Project, Zone: req.Place.Zone, MachineType: req.Place.MachineType, Image: g.Image,
		Network: g.Network, Subnet: g.Subnet, DiskGB: g.DiskGB, DiskType: g.DiskType, Name: req.RunnerID,
		Metadata: map[string]string{"startup-script": script, "block-project-ssh-keys": "true"},
		Labels:   buildLabels(g.Deployment),
		// Boot and teardown, and waiting for a control plane that restarts, get thirty minutes on top of the build itself.
		MaxRunSeconds: (req.MaxMinutes + 30) * 60,
	})
}

func (g GCP) Destroy(ctx context.Context, name, zone string) (bool, error) {
	if zone == "" {
		// The machine is from a version that knew only one zone.
		zone = g.Zones[0]
	}
	if err := g.Client.DeleteInstance(ctx, g.Credentials, g.Project, zone, name); err != nil {
		return false, err
	}
	// Compute Engine only accepted the request. The machine runs until the operation is done, which can fail.
	status, err := g.Client.GetInstanceStatus(ctx, g.Credentials, g.Project, zone, name)
	return status == "NOT_FOUND", err
}

func (g GCP) List(ctx context.Context) ([]Machine, error) {
	machines, failed := []Machine{}, []error{}
	for _, zone := range g.Zones {
		instances, err := g.Client.ListInstances(ctx, g.Credentials, g.Project, zone, buildLabels(g.Deployment))
		if err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", zone, err))
		}
		for _, instance := range instances {
			machines = append(machines, Machine{Name: instance.Name, Zone: zone})
		}
	}
	return machines, errors.Join(failed...)
}
