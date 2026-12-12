package config

import (
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Edition selects the deployment profile. Both profiles run the same code.
type Edition string

const (
	Community Edition = "community"
	Official  Edition = "official"
)

type GitHub struct {
	ClientID     string
	ClientSecret string
	AppSlug      string
	APIBaseURL   string
	OAuthBaseURL string
}

type Config struct {
	Edition         Edition
	Brand           string
	Listen          string
	BaseURL         string
	DatabaseURL     string
	SecretKey       []byte
	SessionTTL      time.Duration
	SignupAllowlist map[string]bool
	GitHub          GitHub
}

// Load reads configuration from the environment. The same binary serves both
// editions; only the settings differ.
func Load(getenv func(string) string) (Config, error) {
	cfg := Config{
		Edition:    Community,
		Brand:      "Labic",
		BaseURL:    "http://localhost:8080",
		SessionTTL: 7 * 24 * time.Hour,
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
	if cfg.Edition == Official && len(cfg.SignupAllowlist) == 0 {
		return Config{}, fmt.Errorf("LABIC_SIGNUP_ALLOWLIST is required for the official edition")
	}

	return cfg, nil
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
