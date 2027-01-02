// Command build-runner runs one hosted build and exits. The launcher starts it
// on a disposable machine.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/nsgo-dev/nsgo-labic/internal/buildrunner"
)

// version is the commit of the build machine image, which its recipe sets.
var version = "dev"

// imageCaches is where deploy/runner-image.sh puts the caches of a build machine image.
const imageCaches = "/opt/labic/cache"

func main() {
	showVersion := flag.Bool("version", false, "print the version and the protocol, and exit")
	flag.Parse()
	if *showVersion {
		fmt.Printf("%s, protocol %d\n", version, buildrunner.Protocol)
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	work, err := os.MkdirTemp("", "labic-build-")
	if err != nil {
		slog.Error("create the work directory failed", "error", err)
		os.Exit(1)
	}
	runner := &buildrunner.Runner{
		URL:         os.Getenv("LABIC_URL"),
		LaunchToken: os.Getenv("LABIC_LAUNCH_TOKEN"),
		WorkDir:     filepath.Join(work, "build"),
		Command:     "nsgo",
		Go:          "go",
		Version:     version,
	}
	if runtime.GOOS == "darwin" {
		runner.Security = "/usr/bin/security"
	}
	if info, err := os.Stat(imageCaches); err == nil && info.IsDir() {
		runner.Caches = imageCaches
	}
	err = runner.Run(ctx)
	os.RemoveAll(work)
	if err != nil {
		slog.Error("build runner stopped", "error", err)
		os.Exit(1)
	}
}
