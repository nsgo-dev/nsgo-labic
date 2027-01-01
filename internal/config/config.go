package config

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/logging"
)

// Edition selects the deployment profile. Both profiles run the same code.
type Edition string

const (
	Community Edition = "community"
	Official  Edition = "official"
)

type Billing struct {
	CreditsPerMinute map[string]int64
}

type GCP struct {
	ComputeBaseURL       string
	TokenBaseURL         string
	AgentBootstrapURL    string
	AgentBootstrapSHA256 string
}

type GitHub struct {
	AppID          int64
	ClientID       string
	ClientSecret   string
	AppSlug        string
	PrivateKeyFile string
	APIBaseURL     string
	OAuthBaseURL   string
	WebhookSecret  string
	// OldWebhookSecrets are still accepted while GitHub changes to WebhookSecret.
	OldWebhookSecrets []string
}

// AgentLimits bounds the resources one agent can consume. The values also
// shield the platform from a hostile agent binary.
type AgentLimits struct {
	EnrollTTL        time.Duration
	EnrollPerMinute  int
	MetricsPerMinute int
	MaxStreams       int
	PingInterval     time.Duration
	PongTimeout      time.Duration
}

// DefaultAgentLimits returns the limits used when the environment sets none.
func DefaultAgentLimits() AgentLimits {
	return AgentLimits{
		EnrollTTL:        24 * time.Hour,
		EnrollPerMinute:  10,
		MetricsPerMinute: 4,
		MaxStreams:       1000,
		PingInterval:     20 * time.Second,
		PongTimeout:      15 * time.Second,
	}
}

type Config struct {
	// Version is the program's, which the API tells its clients. It does not come from the environment.
	Version string
	Edition Edition
	Brand   string
	Listen  string
	// MetricsListen is the address for Prometheus. Nothing listens there when it is empty.
	MetricsListen string
	// LogFormat is "json" or "text" for logs without secrets that name the request and the build. When it is empty, the log looks as it always did.
	LogFormat        string
	BaseURL          string
	DatabaseURL      string
	SecretKey        []byte
	OldSecretKeys    [][]byte // Nothing new is protected with them.
	SessionTTL       time.Duration
	RunnerMaxActive  int
	SignupAllowlist  map[string]bool
	TrustedProxies   []netip.Prefix // peers whose X-Forwarded-For names the client
	GitHub           GitHub
	GCP              GCP
	Billing          Billing
	CloudEnabled     bool
	Agents           AgentLimits
	AgentDistDir     string
	WebhookRetention time.Duration
	StaleJobAfter    time.Duration
	CloudHostTimeout time.Duration
	Builds           Builds
	Runners          Runners
	Support          Support
	// JobsEnabled serves GitHub Actions jobs. Without it, the server only builds packages: the pages and routes of runners and agents are missing.
	JobsEnabled bool
}

// Load reads configuration from the environment. The same binary serves both
// editions; only the settings differ.
func Load(getenv func(string) string) (Config, error) {
	cfg := Config{
		Edition:          Community,
		Brand:            "Labic",
		Listen:           ":8080",
		BaseURL:          "http://localhost:8080",
		SessionTTL:       7 * 24 * time.Hour,
		Agents:           DefaultAgentLimits(),
		WebhookRetention: 30 * 24 * time.Hour,
		StaleJobAfter:    2 * time.Hour,
		CloudHostTimeout: 10 * time.Minute,
		GitHub: GitHub{
			APIBaseURL:   "https://api.github.com",
			OAuthBaseURL: "https://github.com/login/oauth",
		},
	}

	if value := getenv("LABIC_EDITION"); value != "" {
		cfg.Edition = Edition(value)
	}
	switch cfg.Edition {
	case Community, Official:
	default:
		return Config{}, fmt.Errorf("LABIC_EDITION must be community or official, got %q", cfg.Edition)
	}

	if value := getenv("LABIC_BRAND"); value != "" {
		cfg.Brand = value
	}
	cfg.Brand = strings.TrimSpace(cfg.Brand)
	if cfg.Brand == "" {
		return Config{}, fmt.Errorf("LABIC_BRAND must not be empty")
	}

	if value := getenv("LABIC_LISTEN"); value != "" {
		cfg.Listen = value
	}
	cfg.MetricsListen = getenv("LABIC_METRICS_LISTEN")
	if cfg.MetricsListen != "" && portOf(cfg.MetricsListen) == "" {
		return Config{}, fmt.Errorf("LABIC_METRICS_LISTEN must be an address with a port, such as :9090")
	}
	if cfg.MetricsListen != "" && portOf(cfg.MetricsListen) == portOf(cfg.Listen) {
		return Config{}, fmt.Errorf("LABIC_METRICS_LISTEN must not use the port of LABIC_LISTEN, which the public reaches")
	}
	switch cfg.LogFormat = getenv("LABIC_LOG_FORMAT"); cfg.LogFormat {
	case "", logging.JSON, logging.Text:
	default:
		return Config{}, fmt.Errorf("LABIC_LOG_FORMAT must be json or text, got %q", cfg.LogFormat)
	}

	if value := getenv("LABIC_BASE_URL"); value != "" {
		cfg.BaseURL = strings.TrimRight(value, "/")
	}
	parsed, err := url.Parse(cfg.BaseURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return Config{}, fmt.Errorf("LABIC_BASE_URL must be an absolute http or https URL")
	}

	for _, value := range strings.Split(getenv("LABIC_TRUSTED_PROXIES"), ",") {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		network, err := netip.ParsePrefix(value)
		// Trusting everyone would let clients choose their address.
		if err != nil || network.Bits() == 0 {
			return Config{}, fmt.Errorf("LABIC_TRUSTED_PROXIES must be networks such as 10.42.0.0/16, separated by commas")
		}
		cfg.TrustedProxies = append(cfg.TrustedProxies, network.Masked())
	}

	cfg.DatabaseURL = getenv("LABIC_DATABASE_URL")

	secret := getenv("LABIC_SECRET_KEY")
	if len(secret) < 32 {
		return Config{}, fmt.Errorf("LABIC_SECRET_KEY must be at least 32 characters")
	}
	cfg.SecretKey = []byte(secret)
	for _, key := range strings.Fields(getenv("LABIC_SECRET_OLD_KEYS")) {
		if len(key) < 32 {
			return Config{}, fmt.Errorf("LABIC_SECRET_OLD_KEYS must hold keys of at least 32 characters, separated by spaces")
		}
		cfg.OldSecretKeys = append(cfg.OldSecretKeys, []byte(key))
	}

	if value := getenv("LABIC_SESSION_TTL"); value != "" {
		ttl, err := time.ParseDuration(value)
		if err != nil || ttl <= 0 {
			return Config{}, fmt.Errorf("LABIC_SESSION_TTL must be a positive duration")
		}
		cfg.SessionTTL = ttl
	}

	if value := getenv("LABIC_GITHUB_APP_ID"); value != "" {
		appID, err := strconv.ParseInt(value, 10, 64)
		if err != nil || appID <= 0 {
			return Config{}, fmt.Errorf("LABIC_GITHUB_APP_ID must be a positive integer")
		}
		cfg.GitHub.AppID = appID
	}
	cfg.GitHub.PrivateKeyFile = getenv("LABIC_GITHUB_PRIVATE_KEY_FILE")
	cfg.GitHub.ClientID = getenv("LABIC_GITHUB_CLIENT_ID")
	cfg.GitHub.ClientSecret = getenv("LABIC_GITHUB_CLIENT_SECRET")
	cfg.GitHub.AppSlug = getenv("LABIC_GITHUB_APP_SLUG")
	cfg.GitHub.WebhookSecret = getenv("LABIC_GITHUB_WEBHOOK_SECRET")
	if value := getenv("LABIC_CLOUD_HOST_TIMEOUT"); value != "" {
		timeout, err := time.ParseDuration(value)
		if err != nil || timeout <= 0 {
			return Config{}, fmt.Errorf("LABIC_CLOUD_HOST_TIMEOUT must be a positive duration")
		}
		cfg.CloudHostTimeout = timeout
	}
	if value := getenv("LABIC_JOB_STALE_AFTER"); value != "" {
		stale, err := time.ParseDuration(value)
		if err != nil || stale <= 0 {
			return Config{}, fmt.Errorf("LABIC_JOB_STALE_AFTER must be a positive duration")
		}
		cfg.StaleJobAfter = stale
	}
	if value := getenv("LABIC_WEBHOOK_RETENTION"); value != "" {
		retention, err := time.ParseDuration(value)
		if err != nil || retention <= 0 {
			return Config{}, fmt.Errorf("LABIC_WEBHOOK_RETENTION must be a positive duration")
		}
		cfg.WebhookRetention = retention
	}
	if cfg.GitHub.WebhookSecret != "" && len(cfg.GitHub.WebhookSecret) < 16 {
		return Config{}, fmt.Errorf("LABIC_GITHUB_WEBHOOK_SECRET must be at least 16 characters")
	}
	cfg.GitHub.OldWebhookSecrets = strings.Fields(getenv("LABIC_GITHUB_WEBHOOK_OLD_SECRETS"))
	if len(cfg.GitHub.OldWebhookSecrets) > 0 && cfg.GitHub.WebhookSecret == "" {
		return Config{}, fmt.Errorf("LABIC_GITHUB_WEBHOOK_OLD_SECRETS needs LABIC_GITHUB_WEBHOOK_SECRET")
	}
	if slices.ContainsFunc(cfg.GitHub.OldWebhookSecrets, func(secret string) bool { return len(secret) < 16 }) {
		return Config{}, fmt.Errorf("LABIC_GITHUB_WEBHOOK_OLD_SECRETS must hold secrets of at least 16 characters, separated by spaces")
	}
	if value := getenv("LABIC_GITHUB_API_BASE_URL"); value != "" {
		cfg.GitHub.APIBaseURL = strings.TrimRight(value, "/")
	}
	if value := getenv("LABIC_GITHUB_OAUTH_BASE_URL"); value != "" {
		cfg.GitHub.OAuthBaseURL = strings.TrimRight(value, "/")
	}

	allowlist := getenv("LABIC_SIGNUP_ALLOWLIST")
	for _, login := range strings.Split(allowlist, ",") {
		login = strings.TrimSpace(strings.ToLower(login))
		if login == "" {
			continue
		}
		if cfg.SignupAllowlist == nil {
			cfg.SignupAllowlist = map[string]bool{}
		}
		cfg.SignupAllowlist[login] = true
	}
	cfg.CloudEnabled = getenv("LABIC_CLOUD_ENABLED") == "true" || getenv("LABIC_CLOUD_ENABLED") == "1"

	cfg.Billing.CreditsPerMinute = map[string]int64{
		"linux":   1,
		"windows": 2,
		"macos":   6,
	}
	for os, name := range map[string]string{
		"linux":   "LABIC_CREDITS_PER_MINUTE_LINUX",
		"windows": "LABIC_CREDITS_PER_MINUTE_WINDOWS",
		"macos":   "LABIC_CREDITS_PER_MINUTE_MACOS",
	} {
		if value := getenv(name); value != "" {
			rate, err := strconv.ParseInt(value, 10, 64)
			if err != nil || rate <= 0 {
				return Config{}, fmt.Errorf("%s must be a positive integer", name)
			}
			cfg.Billing.CreditsPerMinute[os] = rate
		}
	}

	cfg.AgentDistDir = strings.TrimSpace(getenv("LABIC_AGENT_DIST_DIR"))

	cfg.GCP.ComputeBaseURL = getenv("LABIC_GCP_ENDPOINT")
	cfg.GCP.TokenBaseURL = getenv("LABIC_GCP_TOKEN_URL")
	cfg.GCP.AgentBootstrapURL = getenv("LABIC_AGENT_BOOTSTRAP_URL")
	cfg.GCP.AgentBootstrapSHA256 = strings.ToLower(strings.TrimSpace(getenv("LABIC_AGENT_BOOTSTRAP_SHA256")))
	if cfg.GCP.AgentBootstrapURL != "" {
		bootstrap, err := url.Parse(cfg.GCP.AgentBootstrapURL)
		if err != nil || bootstrap.Scheme != "https" {
			return Config{}, fmt.Errorf("LABIC_AGENT_BOOTSTRAP_URL must be an https URL")
		}
		if len(cfg.GCP.AgentBootstrapSHA256) != 64 {
			return Config{}, fmt.Errorf("LABIC_AGENT_BOOTSTRAP_SHA256 must be a 64 character hex digest")
		}
	}

	if value := getenv("LABIC_RUNNER_MAX_ACTIVE"); value != "" {
		limit, err := strconv.Atoi(value)
		if err != nil || limit <= 0 {
			return Config{}, fmt.Errorf("LABIC_RUNNER_MAX_ACTIVE must be a positive integer")
		}
		cfg.RunnerMaxActive = limit
	}

	if value := getenv("LABIC_AGENT_ENROLL_TTL"); value != "" {
		ttl, err := time.ParseDuration(value)
		if err != nil || ttl <= 0 {
			return Config{}, fmt.Errorf("LABIC_AGENT_ENROLL_TTL must be a positive duration")
		}
		cfg.Agents.EnrollTTL = ttl
	}
	if value := getenv("LABIC_AGENT_ENROLL_PER_MINUTE"); value != "" {
		limit, err := strconv.Atoi(value)
		if err != nil || limit <= 0 {
			return Config{}, fmt.Errorf("LABIC_AGENT_ENROLL_PER_MINUTE must be a positive integer")
		}
		cfg.Agents.EnrollPerMinute = limit
	}
	if value := getenv("LABIC_AGENT_METRICS_PER_MINUTE"); value != "" {
		limit, err := strconv.Atoi(value)
		if err != nil || limit <= 0 {
			return Config{}, fmt.Errorf("LABIC_AGENT_METRICS_PER_MINUTE must be a positive integer")
		}
		cfg.Agents.MetricsPerMinute = limit
	}
	if value := getenv("LABIC_AGENT_MAX_STREAMS"); value != "" {
		limit, err := strconv.Atoi(value)
		if err != nil || limit <= 0 {
			return Config{}, fmt.Errorf("LABIC_AGENT_MAX_STREAMS must be a positive integer")
		}
		cfg.Agents.MaxStreams = limit
	}
	if value := getenv("LABIC_AGENT_PING_INTERVAL"); value != "" {
		interval, err := time.ParseDuration(value)
		if err != nil || interval <= 0 {
			return Config{}, fmt.Errorf("LABIC_AGENT_PING_INTERVAL must be a positive duration")
		}
		cfg.Agents.PingInterval = interval
	}
	if value := getenv("LABIC_AGENT_PONG_TIMEOUT"); value != "" {
		timeout, err := time.ParseDuration(value)
		if err != nil || timeout <= 0 {
			return Config{}, fmt.Errorf("LABIC_AGENT_PONG_TIMEOUT must be a positive duration")
		}
		cfg.Agents.PongTimeout = timeout
	}
	// A silent peer must drop before the next ping, so the timeout stays
	// shorter than the interval.
	if cfg.Agents.PongTimeout >= cfg.Agents.PingInterval {
		return Config{}, fmt.Errorf("LABIC_AGENT_PONG_TIMEOUT must be shorter than LABIC_AGENT_PING_INTERVAL")
	}

	if cfg.Edition == Official && len(cfg.SignupAllowlist) == 0 {
		return Config{}, fmt.Errorf("LABIC_SIGNUP_ALLOWLIST is required for the official edition")
	}

	cfg.Support, err = loadSupport(getenv, cfg.BaseURL)
	if err != nil {
		return Config{}, err
	}
	cfg.Builds, err = loadBuilds(getenv, cfg)
	if err != nil {
		return Config{}, err
	}
	cfg.Runners, err = loadRunners(getenv, cfg)
	if err != nil {
		return Config{}, err
	}
	switch value := getenv("LABIC_JOBS_ENABLED"); value {
	case "", "true", "1":
		cfg.JobsEnabled = true
	case "false", "0":
		if !cfg.Builds.Enabled || cfg.Runners.Enabled() || cfg.CloudEnabled {
			return Config{}, fmt.Errorf("LABIC_JOBS_ENABLED=false needs LABIC_BUILDS_ENABLED=true, and neither LABIC_RUNNERS_FILE nor LABIC_CLOUD_ENABLED")
		}
	default:
		return Config{}, fmt.Errorf("LABIC_JOBS_ENABLED must be true or false, got %q", value)
	}
	return cfg, nil
}

// RateForOS returns the credits charged per minute for an operating system.
func (c Config) RateForOS(os string) (int64, bool) {
	rate, ok := c.Billing.CreditsPerMinute[os]
	return rate, ok
}

// AllowSignup reports whether a GitHub login may create an account. The
// community edition is open; the official edition is allowlisted.
func (c Config) AllowSignup(login string) bool {
	if c.Edition == Community {
		return true
	}
	return c.SignupAllowlist[strings.ToLower(login)]
}

// GitHubConfigured reports whether the OAuth application settings are present.
func (c Config) GitHubConfigured() bool {
	return c.GitHub.ClientID != "" && c.GitHub.ClientSecret != "" && c.GitHub.AppSlug != ""
}

// portOf returns the port of a listen address, on whichever interface, or an empty text.
func portOf(address string) string {
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		return ""
	}
	return port
}
