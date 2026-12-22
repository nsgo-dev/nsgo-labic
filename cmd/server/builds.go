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

// runPlan sets the NSGo Cloud plan of an account from the operator side.
func runPlan(args []string) error {
	flags := flag.NewFlagSet("plan", flag.ExitOnError)
	login := flags.String("login", "", "GitHub login")
	id := flags.String("plan", "", "free, starter, team or enterprise")
	flags.Parse(args)
	plan, ok := plans.Lookup(*id)
	if *login == "" || !ok {
		return errors.New("--login and a known --plan are required")
	}
	ctx := context.Background()
	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	user, err := db.UserByLogin(ctx, *login)
	if err != nil {
		return err
	}
	if err := db.SetAccountPlan(ctx, user.ID, plan.ID, time.Now()); err != nil {
		return err
	}
	if err := db.AddAudit(ctx, user.ID, "plan_changed", plan.ID+" by operator"); err != nil {
		return err
	}
	fmt.Printf("%s is on the %s plan\n", user.Login, plan.Name)
	return nil
}
