package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/blob"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/publish"
	"github.com/nsgo-dev/nsgo-labic/internal/secretbox"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

// Check CLI features before claiming a single-use release lease.
func checkPublisher(ctx context.Context, tool, target string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	required := map[string][]string{"preflight": {"-scanners", "-json"}, "-target android": {"-release-name", "-changes-not-sent-for-review", "-json"}}
	if target == "ios" {
		required = map[string][]string{"ios": {"-submit", "-json"}, "release": {"-prepare-review", "-json"}, "review": {"-whats-new", "-build"}, "status": {"-json"}}
	}
	for sub, flags := range required {
		args := append([]string{"publish"}, strings.Fields(sub)...)
		cmd := exec.CommandContext(ctx, tool, append(args, "-h")...)
		cmd.Env = []string{"LANG=en_US.UTF-8", "CI=true"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("cannot check nsgo publish %s", sub)
		}
		for _, flag := range flags {
			if !slices.Contains(strings.Fields(string(out)), flag) {
				return fmt.Errorf("nsgo publish %s requires %s support", sub, flag)
			}
		}
	}
	return nil
}

// runPublisher runs separately from the HTTP server and disposable build machines. The Apple worker needs Xcode. Remote workers use a dedicated token and never open the database.
func runPublisher(args []string) error {
	if len(args) < 1 || (args[0] != "ios" && args[0] != "android_arm64") {
		return errors.New("usage: labic-server publish ios|android_arm64")
	}
	target := args[0]
	if target == "ios" && runtime.GOOS != "darwin" {
		return errors.New("the App Store publisher requires a Mac with Xcode")
	}
	tool, err := exec.LookPath("nsgo")
	if err != nil || !filepath.IsAbs(tool) {
		return errors.New("install nsgo on a trusted absolute PATH")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := checkPublisher(ctx, tool, target); err != nil {
		return err
	}
	if len(args) > 1 {
		fs := flag.NewFlagSet("publish", flag.ContinueOnError)
		base := fs.String("url", "", "HTTPS control plane")
		app := fs.String("app", "", "authorized bundle ID or package name")
		tokenFile := fs.String("token-file", "", "publisher token file")
		once := fs.Bool("once", false, "poll once and exit")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 || *tokenFile == "" || *app == "" || *base == "" {
			return errors.New("remote publishing requires -url, -app and -token-file")
		}
		token, err := os.ReadFile(*tokenFile)
		if err != nil {
			return err
		}
		return (publish.Worker{URL: *base, App: *app, Target: target, Token: strings.TrimSpace(string(token)), Tool: tool}).Serve(ctx, *once)
	}
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	if !cfg.Builds.Enabled || !cfg.Builds.Publishing {
		return errors.New("enable builds and LABIC_STORE_PUBLISHING on the server and publisher")
	}
	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	vault, err := newBuildVault(ctx, cfg.Builds)
	if err != nil {
		return err
	}
	var packages blob.Store = blob.Dir(cfg.Builds.ArtifactDir)
	if cfg.Builds.S3.BucketURL != "" {
		packages, err = newBucket(cfg.Builds.S3)
		if err != nil {
			return err
		}
	}
	for ctx.Err() == nil {
		b, tr, err := db.ClaimPublication(ctx, target)
		if err != nil {
			return err
		}
		if b.ID == 0 {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(5 * time.Second):
				continue
			}
		}
		if err := publishBuild(ctx, db, vault, packages, tool, b, tr); err != nil {
			return err
		}
	}
	return nil
}

func publishBuild(ctx context.Context, db *store.Postgres, vault *secretbox.Vault, packages blob.Store, tool string, b store.Build, tr store.BuildTrigger) error {
	work, cancel := context.WithTimeout(ctx, 90*time.Minute)
	defer cancel()
	state := "failed"
	arts, err := db.BuildArtifacts(work, b.ID)
	if err == nil {
		state, err = publish.Submit(work, tool, vault, packages, arts, tr, b.Ref)
	}
	if err != nil {
		slog.Error("store submission needs attention", "build", b.ID, "state", state, "error", err)
	} else {
		slog.Info("submitted for review", "build", b.ID)
	}
	save, finish := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer finish()
	return db.FinishPublication(save, b.ID, state)
}
