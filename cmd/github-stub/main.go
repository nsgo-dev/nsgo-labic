// Command github-stub serves internal/githubstub for scripts/cloud-dev.sh, which gives it an address of the local network.
package main

import (
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/githubstub"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:0", "private address to serve")
	app := flag.String("app", "", "address of the control plane")
	dir := flag.String("dir", "", "directory of the app that the repository acme/app holds")
	flag.Parse()
	if err := run(*listen, *app, *dir); err != nil {
		slog.Error("github stub stopped", "error", err)
		os.Exit(1)
	}
}

func run(listen, app, dir string) error {
	address, err := net.ResolveTCPAddr("tcp", listen)
	if err != nil {
		return err
	}
	// Whoever reaches it is signed in as somebody.
	if !address.IP.IsLoopback() && !address.IP.IsPrivate() {
		return fmt.Errorf("%s is not a private address", listen)
	}
	if _, err := os.Stat(filepath.Join(dir, "nsgo.yaml")); err != nil {
		return err
	}
	stub, err := githubstub.New(app, []githubstub.Repository{{ID: 101, Name: "app", Source: githubstub.Source{Dir: dir}}})
	if err != nil {
		return err
	}
	defer stub.Close()
	return (&http.Server{Addr: listen, Handler: stub, ReadHeaderTimeout: 10 * time.Second}).ListenAndServe()
}
