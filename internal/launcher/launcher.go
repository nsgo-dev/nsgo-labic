// Package launcher creates and destroys the disposable machine of one build.
package launcher

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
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
}

// Launcher creates one machine per build. Destroy must succeed for a machine
// that is already gone, because it is retried.
type Launcher interface {
	Launch(ctx context.Context, req Request) error
	Destroy(ctx context.Context, runnerID string) error
}

// Docker runs builds in containers on the control plane's host. Containers
// share its kernel, so this is for demonstrations and CI only.
type Docker struct {
	Image   string
	Network string
}

func (d Docker) Launch(ctx context.Context, req Request) error {
	args := []string{"run", "--detach", "--rm", "--name", req.RunnerID,
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--pids-limit", "4096",
		// Docker reads both values from its own environment, which keeps the
		// token out of the process list.
		"--env", "LABIC_URL", "--env", "LABIC_LAUNCH_TOKEN"}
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

func (d Docker) Destroy(ctx context.Context, runnerID string) error {
	out, err := exec.CommandContext(ctx, "docker", "rm", "--force", runnerID).CombinedOutput()
	if err != nil && !strings.Contains(string(out), "No such container") {
		return fmt.Errorf("docker rm: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// gcpStartup is the startup script of a machine, with places for the URL and the launch token.
//
//go:embed gcp-startup.sh
var gcpStartup string

// GCP creates one Compute Engine instance per build. The image must hold the
// runner at /usr/local/bin/labic-build-runner, iptables and a "builder" user.
// Instances get no service account and no public address, so the network needs
// Cloud NAT.
type GCP struct {
	Client      gcp.Client
	Credentials []byte
	Project     string
	Zone        string
	MachineType string
	Image       string
	Network     string
	Subnet      string
	DiskGB      int64
	DiskType    string
	// Deployment labels the machines of this control plane.
	Deployment string
}

func (g GCP) Launch(ctx context.Context, req Request) error {
	if strings.ContainsAny(req.URL+req.LaunchToken, "'\n") {
		return errors.New("launcher: invalid character in the runner settings")
	}
	script := strings.NewReplacer("@LABIC_URL@", req.URL, "@LABIC_LAUNCH_TOKEN@", req.LaunchToken).Replace(gcpStartup)
	operation, err := g.Client.CreateInstance(ctx, g.Credentials, gcp.Spec{
		Project: g.Project, Zone: g.Zone, MachineType: g.MachineType, Image: g.Image,
		Network: g.Network, Subnet: g.Subnet, DiskGB: g.DiskGB, DiskType: g.DiskType, Name: req.RunnerID,
		Metadata: map[string]string{"startup-script": script, "block-project-ssh-keys": "true"},
		Labels:   map[string]string{"managed-by": "labic-builds", "labic-deployment": g.Deployment},
		// Boot and teardown get fifteen minutes on top of the build itself.
		MaxRunSeconds: (req.MaxMinutes + 15) * 60,
	})
	if err != nil {
		return err
	}
	err = g.Client.WaitOperation(ctx, g.Credentials, g.Project, g.Zone, operation)
	if ctx.Err() != nil {
		// Slow is not failed: the machine may still start and claim its build, and the control plane ends a build that no machine claims.
		return nil
	}
	return err
}

func (g GCP) Destroy(ctx context.Context, runnerID string) error {
	return g.Client.DeleteInstance(ctx, g.Credentials, g.Project, g.Zone, runnerID)
}
