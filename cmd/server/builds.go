package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/buildrunner"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/gcp"
	"github.com/nsgo-dev/nsgo-labic/internal/launcher"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/secretbox"
	"github.com/nsgo-dev/nsgo-labic/internal/server"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// imageProtocol finds the runner protocol in the name of an image family, which scripts/gcp-publish-image.sh puts at its end.
var imageProtocol = regexp.MustCompile(`/family/.*-p([0-9]+)$`)

// checkImageProtocol refuses a family of images for another release. Every machine from it would start, cost money and be refused its build.
func checkImageProtocol(image string) error {
	if match := imageProtocol.FindStringSubmatch(image); match != nil && match[1] != strconv.Itoa(buildrunner.Protocol) {
		return fmt.Errorf("LABIC_BUILD_GCP_IMAGE: %s holds images for protocol %s of the runner API, and this release needs protocol %d", image, match[1], buildrunner.Protocol)
	}
	return nil
}

func newLauncher(cfg config.Builds, cloud gcp.Client) (launcher.Launcher, error) {
	switch cfg.Launcher {
	case "docker":
		return launcher.Docker{Image: cfg.DockerImage, Network: cfg.DockerNetwork, Deployment: cfg.Deployment}, nil
	case "hosts":
		return nil, nil
	}
	if err := checkImageProtocol(cfg.GCP.Image); err != nil {
		return nil, err
	}
	credentials, err := os.ReadFile(cfg.GCP.CredentialsFile)
	if err != nil {
		return nil, err
	}
	return launcher.GCP{
		Client: cloud, Credentials: credentials, Project: cfg.GCP.Project, Zones: cfg.GCP.Zones,
		MachineType: cfg.GCP.MachineType, Image: cfg.GCP.Image, Network: cfg.GCP.Network, Subnet: cfg.GCP.Subnet,
		DiskGB: cfg.GCP.DiskGB, DiskType: cfg.GCP.DiskType, Deployment: cfg.Deployment,
	}, nil
}

// newBuildVault returns what encrypts the signing credentials. It makes no call to the key management service, so the control plane starts while that one is down.
func newBuildVault(ctx context.Context, cfg config.Builds) (*secretbox.Vault, error) {
	var local *secretbox.Box
	if len(cfg.SecretsKey) > 0 {
		var err error
		if local, err = secretbox.New(cfg.SecretsKey, cfg.OldSecretsKeys...); err != nil {
			return nil, err
		}
	}
	if cfg.KMSKey == "" {
		return secretbox.NewVault(local, nil), nil
	}
	wrapper, err := secretbox.NewCloudKMS(ctx)
	if err != nil {
		return nil, err
	}
	return secretbox.NewVault(local, wrapper, append([]string{cfg.KMSKey}, cfg.OldKMSKeys...)...), nil
}

// runPlan sets the NSGo Cloud plan of a workspace from the operator side.
func runPlan(args []string) error {
	flags := flag.NewFlagSet("plan", flag.ExitOnError)
	login := flags.String("login", "", "GitHub login; sets the plan of the personal workspace")
	workspaceID := flags.Int64("workspace", 0, "workspace id, for team workspaces")
	id := flags.String("plan", "", "free, starter, team or enterprise")
	flags.Parse(args)
	plan, ok := plans.Lookup(*id)
	if (*login == "") == (*workspaceID == 0) || !ok {
		return errors.New("a known --plan and either --login or --workspace are required")
	}
	ctx := context.Background()
	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	if *login != "" {
		user, err := db.UserByLogin(ctx, *login)
		if err != nil {
			return err
		}
		personal, err := db.PersonalWorkspace(ctx, user.ID)
		if err != nil {
			return err
		}
		*workspaceID = personal.ID
	}
	workspace, err := db.WorkspaceByID(ctx, *workspaceID)
	if err != nil {
		return err
	}
	if err := db.SetWorkspacePlan(ctx, workspace.ID, plan.ID); err != nil {
		return err
	}
	if err := db.AddWorkspaceEvent(ctx, store.WorkspaceEvent{
		WorkspaceID: workspace.ID, Actor: "operator", Action: "plan_changed", Subject: plan.ID, CreatedAt: time.Now(),
	}); err != nil {
		return err
	}
	fmt.Printf("%s is on the %s plan\n", workspace.Name, plan.Name)
	return nil
}

// runBuildCredits gives a workspace prepaid build credits, for example after a
// fault, or takes them back with a negative number.
func runBuildCredits(args []string) error {
	flags := flag.NewFlagSet("build-credits", flag.ExitOnError)
	workspaceID := flags.Int64("workspace", 0, "workspace id")
	credits := flags.Int64("credits", 0, "credits to add; a negative number takes them back")
	reason := flags.String("reason", "", "text the customer sees")
	flags.Parse(args)
	if *workspaceID == 0 || *credits == 0 || *reason == "" {
		return errors.New("--workspace, --credits and --reason are required")
	}
	ctx := context.Background()
	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	now := time.Now()
	if _, err := db.SetBuildCredits(ctx, store.CreditEntry{
		WorkspaceID: *workspaceID, Key: fmt.Sprintf("operator:%d:%d", *workspaceID, now.UnixNano()), Credits: *credits, Description: *reason, CreatedAt: now,
	}); err != nil {
		return err
	}
	if err := db.AddWorkspaceEvent(ctx, store.WorkspaceEvent{
		WorkspaceID: *workspaceID, Actor: "operator", Action: "credits_changed", Subject: fmt.Sprintf("%+d %s", *credits, *reason), CreatedAt: now,
	}); err != nil {
		return err
	}
	usage, err := db.BuildUsage(ctx, *workspaceID, store.MonthStart(now))
	if err != nil {
		return err
	}
	fmt.Printf("workspace %d has %d prepaid credits\n", *workspaceID, usage.Balance)
	return nil
}

// runSuspend stops the builds of a workspace, or allows them again.
func runSuspend(args []string) error {
	flags := flag.NewFlagSet("suspend", flag.ExitOnError)
	workspaceID := flags.Int64("workspace", 0, "workspace id")
	reason := flags.String("reason", "", "text the customer sees")
	lift := flags.Bool("lift", false, "allow builds again")
	flags.Parse(args)
	if *workspaceID == 0 || (*reason == "") != *lift {
		return errors.New("--workspace and either --reason or --lift are required")
	}
	ctx := context.Background()
	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := db.SuspendWorkspace(ctx, *workspaceID, *reason); err != nil {
		return err
	}
	action, result := "workspace_suspended", "is suspended; open builds end within a minute"
	if *lift {
		action, result = "workspace_resumed", "may build again"
	}
	if err := db.AddWorkspaceEvent(ctx, store.WorkspaceEvent{
		WorkspaceID: *workspaceID, Actor: "operator", Action: action, Subject: *reason, CreatedAt: time.Now(),
	}); err != nil {
		return err
	}
	fmt.Printf("workspace %d %s\n", *workspaceID, result)
	return nil
}

// runPause keeps the queued builds of everyone waiting. Open builds go on.
func runPause(args []string) error {
	flags := flag.NewFlagSet("pause", flag.ExitOnError)
	reason := flags.String("reason", "", "text the customers see")
	flags.Parse(args)
	if *reason == "" {
		return errors.New("--reason is required")
	}
	ctx := context.Background()
	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := db.SetBuildPause(ctx, *reason, time.Now()); err != nil {
		return err
	}
	fmt.Println("builds are paused: new ones wait in the queue, and those with a machine go on")
	return nil
}

// runResume starts the queued builds again.
func runResume() error {
	ctx := context.Background()
	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	pause, err := db.BuildPause(ctx)
	if err != nil {
		return err
	}
	if pause.Reason == "" {
		return errors.New("builds are not paused")
	}
	if err := db.SetBuildPause(ctx, "", time.Now()); err != nil {
		return err
	}
	fmt.Println("queued builds start within a minute")
	return nil
}

// runBuildActivity lists the workspaces that build the most.
func runBuildActivity(args []string) error {
	flags := flag.NewFlagSet("build-activity", flag.ExitOnError)
	days := flags.Int("days", 7, "how many days to look back")
	limit := flags.Int("limit", 20, "how many workspaces to list")
	flags.Parse(args)
	ctx := context.Background()
	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	rows, err := db.BuildActivitySince(ctx, time.Now().AddDate(0, 0, -*days), *limit)
	if err != nil {
		return err
	}
	fmt.Println("workspace\tname\tplan\tbuilds\tfailed\tminutes\tcredits\tsuspended")
	for _, a := range rows {
		fmt.Printf("%d\t%s\t%s\t%d\t%d\t%d\t%d\t%s\n", a.WorkspaceID, a.Name, a.Plan, a.Builds, a.Failed, a.Minutes, a.Credits, a.Suspended)
	}
	return nil
}

// runBuildHost adds, lists and revokes the platform's build hosts.
func runBuildHost(args []string) error {
	flags := flag.NewFlagSet("build-host", flag.ExitOnError)
	add := flags.String("add", "", "name of a new host; prints its token once")
	system := flags.String("os", store.OSMacOS, "system of the new host: macos or linux")
	revoke := flags.Int64("revoke", 0, "id of a host to revoke")
	flags.Parse(args)
	ctx := context.Background()
	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	switch {
	case *add != "":
		if *system != store.OSMacOS && *system != store.OSLinux {
			return errors.New("--os must be macos or linux")
		}
		token, hash, err := server.NewBuildHostToken()
		if err != nil {
			return err
		}
		host, err := db.CreateBuildHost(ctx, store.BuildHost{Name: *add, OS: *system}, hash, time.Now())
		if err != nil {
			return err
		}
		fmt.Printf("host %d added; its token is shown only now:\n%s\n", host.ID, token)
	case *revoke != 0:
		host, err := db.RevokeBuildHost(ctx, 0, *revoke, time.Now())
		if err != nil {
			return err
		}
		fmt.Printf("host %d (%s) revoked; its open builds end within minutes\n", host.ID, host.Name)
	default:
		hosts, err := db.BuildHosts(ctx, 0)
		if err != nil {
			return err
		}
		for _, host := range hosts {
			seen := "never"
			if host.LastSeenAt != nil {
				seen = host.LastSeenAt.UTC().Format(time.RFC3339)
			}
			fmt.Printf("%d\t%s\t%s\t%d slots\tlast seen %s\n", host.ID, host.Name, host.OS, host.Slots, seen)
		}
	}
	return nil
}

// runRotateSecrets encrypts everything that the keys of the configuration protect with the current ones. After it succeeds, the old keys can be removed from the configuration.
func runRotateSecrets() error {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	ctx := context.Background()
	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	box, err := secretbox.New(cfg.SecretKey, cfg.OldSecretKeys...)
	if err != nil {
		return err
	}
	values, unreadable, err := server.RotateSealedValues(ctx, db, box)
	if err != nil {
		return fmt.Errorf("after %d GitHub authorizations and cloud accounts, and the others are unchanged: %w", values, err)
	}
	fmt.Printf("%d GitHub authorizations and cloud accounts are encrypted with the current key\n", values)
	if unreadable > 0 {
		fmt.Printf("%d open with none of the keys: these people have to sign in or save their cloud account again\n", unreadable)
	}
	if !cfg.Builds.Enabled {
		return nil
	}
	vault, err := newBuildVault(ctx, cfg.Builds)
	if err != nil {
		return err
	}
	count, err := server.RotateBuildSecrets(ctx, db, vault)
	if err != nil {
		return fmt.Errorf("after %d credentials, and the others are unchanged: %w", count, err)
	}
	fmt.Printf("%d signing credentials are encrypted with the current key\n", count)
	return nil
}
