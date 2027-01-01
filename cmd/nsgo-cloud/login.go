package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

const server = "https://cloud.nsgo.dev"
const service = "dev.nsgo.cloud.cli"

func client(token string) *cloudapi.Client {
	return cloudapi.New(server, cloudapi.Options{Name: "cli/1.0.0", Token: token, Timeout: 35 * time.Second})
}

func session(ctx context.Context) (*cloudapi.Client, cloudapi.Me, error) {
	token := os.Getenv("NSGO_CLOUD_TOKEN")
	if token == "" {
		stored, err := keyring.Get(service, server)
		if err != nil && !errors.Is(err, keyring.ErrNotFound) {
			return nil, cloudapi.Me{}, err
		}
		token = stored
	}
	if token != "" {
		c := client(token)
		me, err := c.Me(ctx)
		var refusal *cloudapi.Error
		if !errors.As(err, &refusal) || refusal.Code != cloudapi.CodeUnauthenticated || os.Getenv("NSGO_CLOUD_TOKEN") != "" {
			return c, me, err
		}
	}
	token, err := login(ctx)
	if err != nil {
		return nil, cloudapi.Me{}, err
	}
	c := client(token)
	if err := keyring.Set(service, server, token); err != nil {
		_ = c.RevokeToken(ctx, cloudapi.CurrentToken)
		return nil, cloudapi.Me{}, fmt.Errorf("could not save authorization: %w", err)
	}
	me, err := c.Me(ctx)
	return c, me, err
}

func login(ctx context.Context) (string, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer listener.Close()
	auth := cloudapi.NewAuthorization(cloudapi.ClientCLI, "NSGo Cloud CLI", []cloudapi.Scope{cloudapi.ScopeRead, cloudapi.ScopeBuild, cloudapi.ScopeRelease})
	redirect := "http://" + listener.Addr().String()
	address := auth.URL(server, redirect)
	type result struct {
		request cloudapi.TokenRequest
		err     error
	}
	done := make(chan result, 1)
	callback := http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if r.Method != "GET" || r.Host != listener.Addr().String() || r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		req, err := auth.Exchange(redirect + r.URL.RequestURI())
		if errors.Is(err, cloudapi.ErrCallback) {
			http.Error(w, "Invalid callback", 400)
			return
		}
		_, _ = io.WriteString(w, "Return to NSGo Cloud. You can close this tab.")
		select {
		case done <- result{req, err}:
		default:
		}
	})}
	go callback.Serve(listener)
	defer callback.Close()
	openConsent(ctx, address)
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(5 * time.Minute):
		return "", errors.New("authorization expired")
	case got := <-done:
		if got.err != nil {
			return "", got.err
		}
		t, err := client("").ExchangeCode(ctx, got.request)
		if err != nil {
			return "", err
		}
		return t.Token, nil
	}
}

func openConsent(ctx context.Context, address string) {
	cmd := "xdg-open"
	if runtime.GOOS == "darwin" {
		cmd = "/usr/bin/open"
	}
	if err := exec.CommandContext(ctx, cmd, address).Run(); err != nil {
		fmt.Fprintln(os.Stderr, "Authorize NSGo Cloud in your browser:", address)
	}
}
