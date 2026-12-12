package main

import (
	"context"
	"crypto/rsa"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/secretbox"
	"github.com/nsgo-dev/nsgo-labic/internal/server"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

func main() {
	if err := run(); err != nil {
		slog.Error("control plane stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	if cfg.DatabaseURL == "" {
		return errors.New("LABIC_DATABASE_URL is required")
	}
	if !cfg.GitHubConfigured() {
		return errors.New("LABIC_GITHUB_CLIENT_ID, LABIC_GITHUB_CLIENT_SECRET and LABIC_GITHUB_APP_SLUG are required")
	}
	if cfg.GitHub.AppID == 0 || cfg.GitHub.PrivateKeyFile == "" {
		return errors.New("LABIC_GITHUB_APP_ID and LABIC_GITHUB_PRIVATE_KEY_FILE are required to create runners")
	}
	keyPEM, err := os.ReadFile(cfg.GitHub.PrivateKeyFile)
	if err != nil {
		return err
	}
	var appKey *rsa.PrivateKey
	appKey, err = githubclient.ParsePrivateKey(keyPEM)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := store.OpenPostgres(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := db.Migrate(ctx); err != nil {
		return err
	}

	box, err := secretbox.New(cfg.SecretKey)
	if err != nil {
		return err
	}
	client := githubclient.New(
		cfg.GitHub.AppID,
		cfg.GitHub.ClientID,
		cfg.GitHub.ClientSecret,
		cfg.GitHub.AppSlug,
		cfg.GitHub.APIBaseURL,
		cfg.GitHub.OAuthBaseURL,
		appKey,
		&http.Client{Timeout: 15 * time.Second},
	)
	app, err := server.New(cfg, db, client, box)
	if err != nil {
		return err
	}

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           app.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()
	slog.Info("control plane listening", "addr", cfg.Listen, "edition", cfg.Edition, "brand", cfg.Brand)

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(shutdown)
	}
}
