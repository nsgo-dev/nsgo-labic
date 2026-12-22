// Command build-host runs disposable machines for NSGo Cloud builds. It asks the
// control plane for work and needs no open port. See docs/build-hosts.md.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/buildhost"
)

// version is set by the release build.
var version = "dev"

// maxMacVMs is the number of macOS virtual machines Apple's license allows on
// one Mac.
const maxMacVMs = 2

func main() {
	if err := run(); err != nil {
		slog.Error("build host stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	control := flag.String("url", "", "address of the control plane")
	tokenFile := flag.String("token-file", "", "file that holds the host token")
	slots := flag.Int("slots", 1, "machines at one time")
	driver := flag.String("driver", "", "tart, docker or process (no isolation)")
	image := flag.String("image", "", "tart or docker image that holds the build runner")
	runArgs := flag.String("run-args", "", "extra arguments for tart run or docker run, separated by spaces")
	runner := flag.String("runner", "labic-build-runner", "build runner executable for the process driver")
	flag.Parse()

	host, err := newHost(*control, *tokenFile, *slots, *driver, *image, strings.Fields(*runArgs), *runner)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	slog.Info("build host started", "driver", *driver, "slots", *slots, "version", version)
	return host.Serve(ctx)
}

func newHost(control, tokenFile string, slots int, driver, image string, runArgs []string, runner string) (*buildhost.Host, error) {
	parsed, err := url.Parse(control)
	if err != nil || parsed.Host == "" {
		return nil, errors.New("-url must be the address of the control plane")
	}
	local := parsed.Hostname() == "localhost" || parsed.Hostname() == "127.0.0.1"
	if parsed.Scheme != "https" && !(parsed.Scheme == "http" && local) {
		return nil, errors.New("-url must use https")
	}
	if tokenFile == "" {
		return nil, errors.New("-token-file is required")
	}
	token, err := os.ReadFile(tokenFile)
	if err != nil {
		return nil, err
	}
	if len(strings.TrimSpace(string(token))) == 0 {
		return nil, fmt.Errorf("%s is empty", tokenFile)
	}
	if slots < 1 {
		return nil, errors.New("-slots must be at least 1")
	}
	host := &buildhost.Host{
		URL: control, Token: strings.TrimSpace(string(token)), Version: version, Slots: slots,
		Interval: 5 * time.Second, HTTP: &http.Client{},
	}
	if image == "" && driver != "process" {
		return nil, errors.New("-image is required")
	}
	switch driver {
	case "tart":
		if slots > maxMacVMs {
			return nil, fmt.Errorf("a Mac may run at most %d macOS virtual machines", maxMacVMs)
		}
		host.Driver = buildhost.Tart{Command: "tart", Image: image, RunArgs: runArgs, Poll: 2 * time.Second}
	case "docker":
		host.Driver = buildhost.Docker{Command: "docker", Image: image, RunArgs: runArgs}
	case "process":
		host.Driver = buildhost.Process{Runner: runner}
	default:
		return nil, errors.New("-driver must be tart, docker or process")
	}
	return host, nil
}
