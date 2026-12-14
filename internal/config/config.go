package config

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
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

// Limits caps the resources an unauthenticated or hostile client can take
// from the agent API and the WebSocket stream.
type Limits struct {
	MaxStreams                  int
	MaxStreamsPerMachine        int
	MaxStreamsPerIP             int
	AuthFailuresPerMinute       int
	GlobalAuthFailuresPerMinute int
	TelemetryMinInterval        time.Duration
	AgentBodyBytes              int64
	TrustForwardedFor           bool
}

func defaultLimits() Limits {
	return Limits{
		MaxStreams:                  2000,
		MaxStreamsPerMachine:        2,
		MaxStreamsPerIP:             20,
		AuthFailuresPerMinute:       10,
		GlobalAuthFailuresPerMinute: 1000,
		TelemetryMinInterval:        5 * time.Second,
		AgentBodyBytes:              8192,
	}
}

// WithDefaults fills zero limits with the safe defaults, so callers that build
// a Config by hand keep the protection.
func (l Limits) WithDefaults() Limits {
	defaults := defaultLimits()
	if l.MaxStreams <= 0 {
		l.MaxStreams = defaults.MaxStreams
	}
	if l.MaxStreamsPerMachine <= 0 {
		l.MaxStreamsPerMachine = defaults.MaxStreamsPerMachine
	}
	if l.MaxStreamsPerIP <= 0 {
		l.MaxStreamsPerIP = defaults.MaxStreamsPerIP
	}
	if l.AuthFailuresPerMinute <= 0 {
		l.AuthFailuresPerMinute = defaults.AuthFailuresPerMinute
	}
	if l.GlobalAuthFailuresPerMinute <= 0 {
		l.GlobalAuthFailuresPerMinute = defaults.GlobalAuthFailuresPerMinute
	}
	if l.TelemetryMinInterval <= 0 {
		l.TelemetryMinInterval = defaults.TelemetryMinInterval
	}
	if l.AgentBodyBytes <= 0 {
		l.AgentBodyBytes = defaults.AgentBodyBytes
	}
	return l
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
}

type Config struct {
	Edition         Edition
	Brand           string
	Listen          string
	BaseURL         string
	DatabaseURL     string
	SecretKey       []byte
	SessionTTL      time.Duration
	RunnerTokenTTL  time.Duration
	AgentTokenTTL   time.Duration
	RunnerMaxActive int
	SignupAllowlist map[string]bool
	GitHub          GitHub
	GCP             GCP
	Billing         Billing
	CloudEnabled    bool
	Limits          Limits
}

// Load reads configuration from the environment. The same binary serves both
// editions; only the settings differ.
func Load(getenv func(string) string) (Config, error) {
	cfg := Config{
		Edition:    Community,
		Brand:      "Labic",
		Listen:     ":8080",
		BaseURL:    "http://localhost:8080",
		SessionTTL: 7 * 24 * time.Hour,
		Limits:     defaultLimits(),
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

	if value := getenv("LABIC_BASE_URL"); value != "" {
		cfg.BaseURL = strings.TrimRight(value, "/")
	}
	parsed, err := url.Parse(cfg.BaseURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return Config{}, fmt.Errorf("LABIC_BASE_URL must be an absolute http or https URL")
	}

	cfg.DatabaseURL = getenv("LABIC_DATABASE_URL")

	secret := getenv("LABIC_SECRET_KEY")
	if len(secret) < 32 {
		return Config{}, fmt.Errorf("LABIC_SECRET_KEY must be at least 32 characters")
	}
	cfg.SecretKey = []byte(secret)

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

	if value := getenv("LABIC_RUNNER_TOKEN_TTL"); value != "" {
		ttl, err := time.ParseDuration(value)
		if err != nil || ttl <= 0 {
			return Config{}, fmt.Errorf("LABIC_RUNNER_TOKEN_TTL must be a positive duration")
		}
		cfg.RunnerTokenTTL = ttl
	}
	if value := getenv("LABIC_AGENT_TOKEN_TTL"); value != "" {
		ttl, err := time.ParseDuration(value)
		if err != nil || ttl <= 0 {
			return Config{}, fmt.Errorf("LABIC_AGENT_TOKEN_TTL must be a positive duration")
		}
		cfg.AgentTokenTTL = ttl
	}
	if value := getenv("LABIC_RUNNER_MAX_ACTIVE"); value != "" {
		limit, err := strconv.Atoi(value)
		if err != nil || limit <= 0 {
			return Config{}, fmt.Errorf("LABIC_RUNNER_MAX_ACTIVE must be a positive integer")
		}
		cfg.RunnerMaxActive = limit
	}

	limits := defaultLimits()
	for name, target := range map[string]*int{
		"LABIC_WS_MAX_CONNECTIONS":              &limits.MaxStreams,
		"LABIC_WS_MAX_PER_MACHINE":              &limits.MaxStreamsPerMachine,
		"LABIC_WS_MAX_PER_IP":                   &limits.MaxStreamsPerIP,
		"LABIC_AUTH_FAILURES_PER_MINUTE":        &limits.AuthFailuresPerMinute,
		"LABIC_AUTH_FAILURES_GLOBAL_PER_MINUTE": &limits.GlobalAuthFailuresPerMinute,
	} {
		if value := getenv(name); value != "" {
			parsed, err := strconv.Atoi(value)
			if err != nil || parsed <= 0 {
				return Config{}, fmt.Errorf("%s must be a positive integer", name)
			}
			*target = parsed
		}
	}
	if value := getenv("LABIC_TELEMETRY_MIN_INTERVAL"); value != "" {
		interval, err := time.ParseDuration(value)
		if err != nil || interval <= 0 {
			return Config{}, fmt.Errorf("LABIC_TELEMETRY_MIN_INTERVAL must be a positive duration")
		}
		limits.TelemetryMinInterval = interval
	}
	if value := getenv("LABIC_AGENT_MAX_BODY_BYTES"); value != "" {
		size, err := strconv.ParseInt(value, 10, 64)
		if err != nil || size < 512 || size > 1<<20 {
			return Config{}, fmt.Errorf("LABIC_AGENT_MAX_BODY_BYTES must be between 512 and 1048576")
		}
		limits.AgentBodyBytes = size
	}
	limits.TrustForwardedFor = getenv("LABIC_TRUST_FORWARDED_FOR") == "true" ||
		getenv("LABIC_TRUST_FORWARDED_FOR") == "1"
	cfg.Limits = limits

	if cfg.Edition == Official && len(cfg.SignupAllowlist) == 0 {
		return Config{}, fmt.Errorf("LABIC_SIGNUP_ALLOWLIST is required for the official edition")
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
