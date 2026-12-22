package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/gcp"
	"github.com/nsgo-dev/nsgo-labic/internal/launcher"
	"github.com/nsgo-dev/nsgo-labic/internal/plans"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func newLauncher(cfg config.Builds, cloud gcp.Client) (launcher.Launcher, error) {
	if cfg.Launcher == "docker" {
		return launcher.Docker{Image: cfg.DockerImage, Network: cfg.DockerNetwork}, nil
	}
	credentials, err := os.ReadFile(cfg.GCP.CredentialsFile)
	if err != nil {
		return nil, err
	}
	return launcher.GCP{
		Client: cloud, Credentials: credentials, Project: cfg.GCP.Project, Zone: cfg.GCP.Zone,
		MachineType: cfg.GCP.MachineType, Image: cfg.GCP.Image, Network: cfg.GCP.Network, Subnet: cfg.GCP.Subnet,
	}, nil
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
