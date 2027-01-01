package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/blob"
	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/gcp"
	"github.com/nsgo-dev/nsgo-labic/internal/githubclient"
	"github.com/nsgo-dev/nsgo-labic/internal/logging"
	"github.com/nsgo-dev/nsgo-labic/internal/mail"
	"github.com/nsgo-dev/nsgo-labic/internal/push"
	"github.com/nsgo-dev/nsgo-labic/internal/secretbox"
	"github.com/nsgo-dev/nsgo-labic/internal/server"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
	"github.com/nsgo-dev/nsgo-labic/internal/stripe"
)

// version is set when the image is built.
var version = "dev"

func main() {
	if len(os.Args) > 1 {
		var err error
		switch os.Args[1] {
		case "publish":
			err = runPublisher(os.Args[2:])
		case "check":
			err = runCheck()
		case "migrate":
			err = runMigrate(os.Args[2:])
		case "export":
			err = runExport(os.Args[2:])
		case "import":
			err = runImport(os.Args[2:])
		case "platform-agent":
			err = runPlatformAgent(os.Args[2:])
		case "platform-agents":
			err = runPlatformAgents(os.Args[2:])
		case "platform-agent-revoke":
			err = runPlatformAgentRevoke(os.Args[2:])
		case "credit":
			err = runCredit(os.Args[2:])
		case "allow":
			err = runAllow(os.Args[2:])
		case "plan":
			err = runPlan(os.Args[2:])
		case "build-credits":
			err = runBuildCredits(os.Args[2:])
		case "suspend":
			err = runSuspend(os.Args[2:])
		case "delete":
			err = runDelete(os.Args[2:])
		case "pause":
			err = runPause(os.Args[2:])
		case "resume":
			err = runResume()
		case "build-activity":
			err = runBuildActivity(os.Args[2:])
		case "cost":
			err = runCost(os.Args[2:])
		case "rotate-secrets":
			err = runRotateSecrets()
		case "build-host":
			err = runBuildHost(os.Args[2:])
		case "balance":
			err = runBalance(os.Args[2:])
		default:
			err = fmt.Errorf("unknown command %q", os.Args[1])
		}
		if err != nil {
			slog.Error("command failed", "error", err)
			os.Exit(1)
		}
		return
	}
	if err := run(); err != nil {
		slog.Error("control plane stopped", "error", err)
		os.Exit(1)
	}
}

func connectDatabase(ctx context.Context) (*store.Postgres, error) {
	dsn := os.Getenv("LABIC_DATABASE_URL")
	if dsn == "" {
		return nil, errors.New("LABIC_DATABASE_URL is required")
	}
	return store.OpenPostgres(ctx, dsn)
}

// openDatabase serves the operator commands. They never migrate, because a newer program would change the schema under a running control plane.
func openDatabase(ctx context.Context) (*store.Postgres, error) {
	db, err := connectDatabase(ctx)
	if err != nil {
		return nil, err
	}
	schema, err := db.Schema(ctx)
	if err == nil {
		err = schema.Current()
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// runMigrate applies pending migrations while no control plane runs, or lists them.
func runMigrate(args []string) error {
	flags := flag.NewFlagSet("migrate", flag.ExitOnError)
	plan := flags.Bool("plan", false, "list the pending migrations and change nothing")
	flags.Parse(args)
	ctx := context.Background()
	db, err := connectDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	if !*plan {
		lock, err := db.LockServer(ctx)
		if errors.Is(err, store.ErrServerRunning) {
			return fmt.Errorf("%w: stop it first", err)
		}
		if err != nil {
			return err
		}
		defer lock.Release()
	}
	schema, err := db.Schema(ctx)
	if err != nil {
		return err
	}
	if !*plan {
		if err := db.Migrate(ctx); err != nil {
			return err
		}
	}
	for _, name := range schema.Pending {
		fmt.Println(name)
	}
	for _, name := range schema.Unknown {
		fmt.Println(name, "(unknown to this program)")
	}
	if *plan {
		fmt.Printf("%d migrations pending\n", len(schema.Pending))
	} else {
		fmt.Printf("%d migrations applied\n", len(schema.Pending))
	}
	return nil
}

// runExport writes business data without sessions, tokens or credentials.
func runExport(args []string) error {
	flags := flag.NewFlagSet("export", flag.ExitOnError)
	out := flags.String("out", "", "output file; it moves users and repositories to another deployment and is not a backup")
	flags.Parse(args)
	if *out == "" {
		return errors.New("--out is required")
	}
	ctx := context.Background()
	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	dump, err := db.Export(ctx)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(dump, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, append(data, '\n'), 0o600); err != nil {
		return err
	}
	fmt.Printf("exported %d users, %d installations, %d repositories, %d agents, %d groups, %d cloud accounts, %d audit events\n",
		len(dump.Users), len(dump.Installations), len(dump.Repositories), len(dump.Agents), len(dump.Groups), len(dump.CloudAccounts), len(dump.Audit))
	return nil
}

func runImport(args []string) error {
	flags := flag.NewFlagSet("import", flag.ExitOnError)
	in := flags.String("in", "", "input file")
	flags.Parse(args)
	if *in == "" {
		return errors.New("--in is required")
	}
	raw, err := os.ReadFile(*in)
	if err != nil {
		return err
	}
	var dump store.Dump
	if err := json.Unmarshal(raw, &dump); err != nil {
		return err
	}
	ctx := context.Background()
	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := db.Import(ctx, dump); err != nil {
		return err
	}
	fmt.Printf("imported %d users, %d installations, %d repositories, %d agents, %d groups, %d cloud accounts, %d audit events\n",
		len(dump.Users), len(dump.Installations), len(dump.Repositories), len(dump.Agents), len(dump.Groups), len(dump.CloudAccounts), len(dump.Audit))
	return nil
}

// loadSettings reads what the control plane cannot start without.
func loadSettings() (config.Config, *rsa.PrivateKey, error) {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return cfg, nil, err
	}
	if cfg.DatabaseURL == "" {
		return cfg, nil, errors.New("LABIC_DATABASE_URL is required")
	}
	if !cfg.GitHubConfigured() {
		return cfg, nil, errors.New("LABIC_GITHUB_CLIENT_ID, LABIC_GITHUB_CLIENT_SECRET and LABIC_GITHUB_APP_SLUG are required")
	}
	if cfg.GitHub.AppID == 0 || cfg.GitHub.PrivateKeyFile == "" {
		return cfg, nil, errors.New("LABIC_GITHUB_APP_ID and LABIC_GITHUB_PRIVATE_KEY_FILE are required to create runners")
	}
	keyPEM, err := os.ReadFile(cfg.GitHub.PrivateKeyFile)
	if err != nil {
		return cfg, nil, err
	}
	key, err := githubclient.ParsePrivateKey(keyPEM)
	return cfg, key, err
}

func run() error {
	cfg, appKey, err := loadSettings()
	if err != nil {
		return err
	}
	cfg.Version = version
	if cfg.LogFormat != "" {
		slog.SetDefault(slog.New(logging.NewHandler(os.Stderr, cfg.LogFormat)))
	}
	if cfg.Builds.Enabled {
		if err := preparePackages(cfg.Builds); err != nil {
			return err
		}
		if cfg.GitHub.WebhookSecret == "" {
			slog.Warn("LABIC_GITHUB_WEBHOOK_SECRET is not set, so a push starts no build")
		}
		if cfg.Builds.Site != "" && cfg.Builds.S3.BucketURL == "" {
			slog.Warn("LABIC_BUILD_S3_BUCKET_URL is not set, so packages are kept on this computer only")
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := store.WaitForPostgres(ctx, cfg.DatabaseURL, 30*time.Second)
	if ctx.Err() != nil {
		return nil
	}
	if err != nil {
		return err
	}
	defer db.Close()
	lock, err := lockServer(ctx, db)
	if ctx.Err() != nil {
		return nil
	}
	if err != nil {
		return err
	}
	// The lock ends with the process. Without it another process can own the database, so nothing may finish here.
	go func() {
		<-lock.Lost()
		slog.Error("lost the database lock of the control plane")
		os.Exit(1)
	}()
	if err := db.Migrate(ctx); err != nil {
		return err
	}

	box, err := secretbox.New(cfg.SecretKey, cfg.OldSecretKeys...)
	if err != nil {
		return err
	}
	client := newGitHub(cfg.GitHub, appKey)
	cloud := gcp.New(cfg.GCP.ComputeBaseURL, cfg.GCP.TokenBaseURL, &http.Client{Timeout: 30 * time.Second})
	app, err := server.New(cfg, db, client, cloud, box)
	if err != nil {
		return err
	}
	if cfg.Builds.Enabled {
		// The vault still opens credentials for the requests that a shutdown waits for.
		vault, err := newBuildVault(context.WithoutCancel(ctx), cfg.Builds)
		if err != nil {
			return err
		}
		machines, err := newLauncher(cfg.Builds, cloud)
		if err != nil {
			return err
		}
		app.UseBuilds(machines, vault)
		if bucket := cfg.Builds.S3; bucket.BucketURL != "" {
			packages, err := newBucket(bucket)
			if err != nil {
				return err
			}
			app.UsePackageStore(packages)
		}
		if cfg.Builds.StripeKey != "" {
			payments, err := newStripe(cfg.Builds)
			if err != nil {
				return err
			}
			cleared, err := db.UseStripeMode(ctx, cfg.Builds.StripeLive)
			if errors.Is(err, store.ErrLiveCustomers) {
				return errors.New("this database has paying Stripe customers: set LABIC_STRIPE_LIVE=true and the live key, or use another database for tests")
			}
			if err != nil {
				return fmt.Errorf("prepare the Stripe mode: %w", err)
			}
			if cleared > 0 {
				slog.Warn("removed test purchases before live mode", "workspaces", cleared)
			}
			app.UseStripe(payments)
		}
		if cfg.Builds.Mail != (config.BuildsMail{}) {
			sender, err := newMail(cfg.Builds.Mail)
			if err != nil {
				return err
			}
			app.UseMail(sender)
		}
		if cfg.Builds.Push != (config.BuildsPush{}) {
			sender, err := newPush(cfg)
			if err != nil {
				return err
			}
			app.UsePush(sender)
		}
		go app.RunOutbox(ctx)
		go app.RunBuilds(ctx)
		if cfg.Builds.Publishing || len(cfg.Builds.Publishers) > 0 {
			go app.RunStoreReviews(ctx, db)
		}
	}
	go app.RunMaintenance(ctx, 0)
	if cfg.MetricsListen != "" {
		metrics, err := serveMetrics(cfg.MetricsListen, app.MetricsHandler())
		if err != nil {
			return fmt.Errorf("LABIC_METRICS_LISTEN: %w", err)
		}
		defer metrics.Close()
	}
	if cfg.Runners.Enabled() {
		go app.RunMachines(ctx, time.Minute)
	}

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           app.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}

	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()
	slog.Info("control plane listening", "version", version, "addr", cfg.Listen, "edition", cfg.Edition, "brand", cfg.Brand)

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		return stopServer(srv, app, cfg.Builds)
	}
}

// serveMetrics answers Prometheus on a listener of its own, which only its network protects.
func serveMetrics(address string, metrics http.Handler) (*http.Server, error) {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", metrics)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10}
	go func() {
		if err := srv.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			slog.Error("serve metrics failed", "error", err)
		}
	}()
	slog.Info("metrics listening", "addr", listener.Addr().String())
	return srv, nil
}

// stopServer ends the open requests, some of which never end by themselves. Packages of builds get more time, because a build machine would have to send them again.
func stopServer(srv *http.Server, app *server.Server, builds config.Builds) error {
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if builds.Enabled {
		app.StopLaunches()
	}
	err := srv.Shutdown(shutdown)
	if builds.Enabled {
		drain, cancel := context.WithTimeout(context.Background(), builds.DrainTimeout)
		defer cancel()
		if !app.WaitIdle(drain) {
			slog.Warn("stopped before every package was stored; build machines send them again", "waited", builds.DrainTimeout)
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		slog.Warn("ended open requests to stop in time")
		return srv.Close()
	}
	return err
}

// lockServer waits until no other control plane uses the database.
func lockServer(ctx context.Context, db *store.Postgres) (*store.ServerLock, error) {
	for waiting := 0; ; waiting++ {
		lock, err := db.LockServer(ctx)
		if !errors.Is(err, store.ErrServerRunning) {
			return lock, err
		}
		if waiting%30 == 0 {
			slog.Warn("waiting for another control plane to stop")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// preparePackages creates the package directory and proves that it is writable, because it is first needed at the end of a customer's build.
func preparePackages(cfg config.Builds) error {
	if err := os.MkdirAll(cfg.ArtifactDir, 0o700); err != nil {
		return fmt.Errorf("LABIC_BUILD_ARTIFACT_DIR: %w", err)
	}
	probe, err := os.CreateTemp(cfg.ArtifactDir, "probe-*")
	if err != nil {
		return fmt.Errorf("LABIC_BUILD_ARTIFACT_DIR: %w", err)
	}
	return errors.Join(probe.Close(), os.Remove(probe.Name()))
}

func newGitHub(cfg config.GitHub, key *rsa.PrivateKey) *githubclient.HTTPClient {
	return githubclient.New(cfg.AppID, cfg.ClientID, cfg.ClientSecret, cfg.AppSlug, cfg.APIBaseURL, cfg.OAuthBaseURL, key,
		&http.Client{Timeout: 15 * time.Second})
}

// newBucket sets no timeout: large packages take minutes, so only the request's context ends them.
func newBucket(cfg config.BuildsS3) (*blob.S3, error) {
	return blob.NewS3(cfg.BucketURL, cfg.Region, cfg.KeyID, cfg.SecretKey, &http.Client{})
}

func newStripe(cfg config.Builds) (*stripe.Client, error) {
	return stripe.New(stripe.Options{
		Key: cfg.StripeKey, WebhookSecret: cfg.StripeWebhookSecret, Live: cfg.StripeLive, Tax: cfg.StripeTax, Portal: cfg.StripePortal,
	}, &http.Client{Timeout: 15 * time.Second})
}

func randomAgentToken() (string, string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", err
	}
	raw := base64.RawURLEncoding.EncodeToString(buf)
	sum := sha256.Sum256([]byte(raw))
	return raw, hex.EncodeToString(sum[:]), nil
}

// runCredit grants credits to an account from the operator side.
func runCredit(args []string) error {
	flags := flag.NewFlagSet("credit", flag.ExitOnError)
	login := flags.String("login", "", "GitHub login")
	credits := flags.Int64("credits", 0, "credits to add")
	reason := flags.String("reason", "operator grant", "ledger reason")
	flags.Parse(args)
	if *login == "" || *credits <= 0 {
		return errors.New("--login and a positive --credits are required")
	}
	ctx := context.Background()
	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	user, err := db.UserByLogin(ctx, *login)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("user %q has not signed in yet", *login)
	}
	if err != nil {
		return err
	}
	if err := db.AddCredits(ctx, user.ID, *credits, "", 0, 0, *reason); err != nil {
		return err
	}
	if err := db.AddAudit(ctx, user.ID, "credits_granted", *reason); err != nil {
		return err
	}
	balance, err := db.Balance(ctx, user.ID)
	if err != nil {
		return err
	}
	fmt.Printf("%s has %d credits\n", user.Login, balance)
	return nil
}

func runBalance(args []string) error {
	flags := flag.NewFlagSet("balance", flag.ExitOnError)
	login := flags.String("login", "", "GitHub login")
	flags.Parse(args)
	if *login == "" {
		return errors.New("--login is required")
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
	balance, err := db.Balance(ctx, user.ID)
	if err != nil {
		return err
	}
	entries, err := db.Ledger(ctx, user.ID, 10)
	if err != nil {
		return err
	}
	fmt.Printf("%s: %d credits\n", user.Login, balance)
	for _, entry := range entries {
		fmt.Printf("  %s  %+d  %s  %s\n", entry.CreatedAt.UTC().Format("2006-01-02 15:04"), entry.DeltaCredits, entry.Reason, entry.OS)
	}
	return nil
}

// runPlatformAgent creates a platform-sourced enrollment token owned by the
// operator and prints the install command for the host.
func runPlatformAgent(args []string) error {
	flags := flag.NewFlagSet("platform-agent", flag.ExitOnError)
	login := flags.String("login", "", "operator login that owns the platform agents")
	labels := flags.String("labels", "", "comma separated runner labels")
	maxJobs := flags.Int("max-jobs", 1, "concurrent runner jobs")
	ttl := flags.Duration("ttl", 24*time.Hour, "enrollment token lifetime")
	flags.Parse(args)
	if *login == "" {
		return errors.New("--login is required")
	}
	if *maxJobs < 1 || *maxJobs > 64 {
		return errors.New("--max-jobs must be between 1 and 64")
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
	raw, hash, err := randomAgentToken()
	if err != nil {
		return err
	}
	token, err := db.CreateAgentEnrollToken(ctx, user.ID, hash, time.Now().Add(*ttl), "platform")
	if err != nil {
		return err
	}
	base := os.Getenv("LABIC_BASE_URL")
	if base == "" {
		base = "http://localhost:8080"
	}
	base = strings.TrimRight(base, "/")
	fmt.Printf("platform enrollment token %d created for %s (expires %s)\n", token.ID, user.Login, token.ExpiresAt.UTC().Format(time.RFC3339))
	command := fmt.Sprintf("curl -fsSL %s/install.sh | sh -s -- --url %s --token %s", base, base, raw)
	if *labels != "" {
		command += " --labels " + *labels
	}
	if *maxJobs != 1 {
		command += fmt.Sprintf(" --max-jobs %d", *maxJobs)
	}
	fmt.Println("run on the host:")
	fmt.Println("  " + command)
	return nil
}

func runPlatformAgents(args []string) error {
	ctx := context.Background()
	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	agents, err := db.PlatformAgents(ctx)
	if err != nil {
		return err
	}
	for _, agent := range agents {
		lastSeen := "never"
		if agent.LastSeenAt != nil {
			lastSeen = agent.LastSeenAt.UTC().Format("2006-01-02 15:04")
		}
		fmt.Printf("%d\t%s\towner=%d\tlabels=%s\tmax_jobs=%d\tlast_seen=%s\n",
			agent.ID, agent.Name, agent.UserID, agent.Labels, agent.MaxJobs, lastSeen)
	}
	return nil
}

func runPlatformAgentRevoke(args []string) error {
	flags := flag.NewFlagSet("platform-agent-revoke", flag.ExitOnError)
	id := flags.Int64("id", 0, "platform agent id")
	flags.Parse(args)
	if *id <= 0 {
		return errors.New("--id is required")
	}
	ctx := context.Background()
	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	agents, err := db.PlatformAgents(ctx)
	if err != nil {
		return err
	}
	for _, agent := range agents {
		if agent.ID == *id {
			if _, err := db.RevokeAgent(ctx, agent.UserID, agent.ID, time.Now()); err != nil {
				return err
			}
			fmt.Printf("platform agent %d revoked\n", agent.ID)
			return nil
		}
	}
	return fmt.Errorf("platform agent %d not found", *id)
}

func newPush(cfg config.Config) (*push.Sender, error) {
	p := cfg.Builds.Push
	return push.New(push.Options{
		APNs:       push.APNs{Key: p.APNsKey, KeyID: p.APNsKeyID, TeamID: p.APNsTeamID, Topic: p.APNsTopic},
		WebPushKey: p.WebPushKey, Contact: cfg.BaseURL,
	})
}

func newMail(cfg config.BuildsMail) (*mail.SMTP, error) {
	return mail.New(mail.Options{Address: cfg.Address, Username: cfg.Username, Password: cfg.Password, From: cfg.From})
}
