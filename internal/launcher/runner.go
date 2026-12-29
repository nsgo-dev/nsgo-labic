package launcher

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/gcp"
)

//go:embed runner-startup.sh
var runnerStartupLinux string

//go:embed runner-startup.ps1
var runnerStartupWindows string

// RunnerRequest describes the on-demand machine of one GitHub Actions job.
type RunnerRequest struct {
	Name        string
	Zone        string
	MachineType string
	// JITConfig registers the runner and is a credential.
	JITConfig     string
	PackageURL    string
	PackageSHA256 string
	Deployment    string
}

// What a request puts between the quotes of a startup script.
var (
	jitConfig     = regexp.MustCompile(`^[A-Za-z0-9+/_=-]+$`)
	packageURL    = regexp.MustCompile(`^https://[A-Za-z0-9._~:/?&=%+-]+$`)
	packageSHA256 = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
)

// RunnerLabels mark the on-demand machines of a control plane. It deletes only machines that have both.
func RunnerLabels(deployment string) map[string]string {
	return map[string]string{"managed-by": "labic-runners", "labic-deployment": deployment}
}

// RunnerLifetime is when Compute Engine deletes a machine of the class by itself. Boot and teardown get fifteen minutes on top of the job.
func RunnerLifetime(class config.RunnerClass) time.Duration {
	return time.Duration(class.MaxMinutes+15) * time.Minute
}

// LaunchRunner creates the machine. It gets no service account and no project SSH keys, and a public address only when the class says so.
func LaunchRunner(ctx context.Context, client gcp.Client, class config.RunnerClass, req RunnerRequest) error {
	if !jitConfig.MatchString(req.JITConfig) || !packageURL.MatchString(req.PackageURL) || !packageSHA256.MatchString(req.PackageSHA256) {
		return errors.New("launcher: invalid character in the runner settings")
	}
	metadata := map[string]string{"block-project-ssh-keys": "true"}
	key, script := "startup-script", runnerStartupLinux
	if class.OS == "windows" {
		// Without the account manager, nobody can add a user through the metadata.
		metadata["disable-account-manager"] = "true"
		key, script = "windows-startup-script-ps1", runnerStartupWindows
	}
	metadata[key] = strings.NewReplacer(
		"@SUDO@", strconv.FormatBool(class.Sudo), "@INTERACTIVE@", strconv.FormatBool(class.Interactive),
		"@JIT_CONFIG@", req.JITConfig, "@PACKAGE_URL@", req.PackageURL, "@PACKAGE_SHA256@", req.PackageSHA256,
	).Replace(script)
	return create(ctx, client, class.Credentials, gcp.Spec{
		Project: class.Project, Zone: req.Zone, MachineType: req.MachineType, Image: class.Image, Name: req.Name,
		Network: class.Network, Subnet: class.Subnet, PublicAddress: class.PublicAddress, DiskGB: class.DiskGB, DiskType: class.DiskType,
		Spot: class.Spot, NestedVirtualization: class.NestedVirtualization,
		Metadata: metadata, Labels: RunnerLabels(req.Deployment),
		MaxRunSeconds: int64(RunnerLifetime(class) / time.Second),
	})
}

// create makes an instance and waits until Compute Engine accepted or refused it.
func create(ctx context.Context, client gcp.Client, credentials []byte, spec gcp.Spec) error {
	operation, err := client.CreateInstance(ctx, credentials, spec)
	if err != nil {
		return fmt.Errorf("create %s: %w", spec.Name, err)
	}
	err = client.WaitOperation(ctx, credentials, spec.Project, spec.Zone, operation)
	if ctx.Err() != nil {
		// Slow is not failed: the machine may still start and claim its work, and the control plane ends work that no machine claims.
		return nil
	}
	return err
}
