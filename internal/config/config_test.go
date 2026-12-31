package config

import (
	"strings"
	"testing"
	"time"
)

func env(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func valid(values map[string]string) map[string]string {
	if values == nil {
		values = map[string]string{}
	}
	values["LABIC_SECRET_KEY"] = strings.Repeat("k", 32)
	return values
}

func TestDefaults(t *testing.T) {
	cfg, err := Load(env(valid(nil)))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Edition != Community {
		t.Fatalf("edition = %q", cfg.Edition)
	}
	if cfg.Brand != "Labic" {
		t.Fatalf("brand = %q", cfg.Brand)
	}
	if cfg.Listen != ":8080" {
		t.Fatalf("listen = %q", cfg.Listen)
	}
	if cfg.SessionTTL != 7*24*time.Hour {
		t.Fatalf("session ttl = %v", cfg.SessionTTL)
	}
	if !cfg.AllowSignup("anyone") {
		t.Fatal("community edition should allow any login")
	}
}

func TestOldKeys(t *testing.T) {
	one, two := strings.Repeat("1", 32), strings.Repeat("2", 32)
	cfg, err := Load(env(valid(map[string]string{
		"LABIC_SECRET_OLD_KEYS":            one + " " + two,
		"LABIC_GITHUB_WEBHOOK_SECRET":      strings.Repeat("w", 16),
		"LABIC_GITHUB_WEBHOOK_OLD_SECRETS": strings.Repeat("v", 16),
	})))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.OldSecretKeys) != 2 || string(cfg.OldSecretKeys[0]) != one || string(cfg.OldSecretKeys[1]) != two {
		t.Fatalf("%d old keys", len(cfg.OldSecretKeys))
	}
	if len(cfg.GitHub.OldWebhookSecrets) != 1 || cfg.GitHub.OldWebhookSecrets[0] != strings.Repeat("v", 16) {
		t.Fatalf("%d old webhook secrets", len(cfg.GitHub.OldWebhookSecrets))
	}
}

func TestOfficialEditionNeedsAllowlist(t *testing.T) {
	_, err := Load(env(valid(map[string]string{"LABIC_EDITION": "official"})))
	if err == nil {
		t.Fatal("official edition without an allowlist must fail")
	}

	cfg, err := Load(env(valid(map[string]string{
		"LABIC_EDITION":          "official",
		"LABIC_SIGNUP_ALLOWLIST": "Alice, bob",
	})))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !cfg.AllowSignup("alice") || cfg.AllowSignup("carol") {
		t.Fatal("allowlist must match case-insensitively")
	}
}

func TestRejectsBadSettings(t *testing.T) {
	cases := map[string]map[string]string{
		"short secret":             {"LABIC_SECRET_KEY": "short"},
		"short old secret":         {"LABIC_SECRET_OLD_KEYS": strings.Repeat("o", 32) + " short"},
		"short old webhook secret": {"LABIC_GITHUB_WEBHOOK_SECRET": strings.Repeat("w", 16), "LABIC_GITHUB_WEBHOOK_OLD_SECRETS": "short"},
		"old webhook secret alone": {"LABIC_GITHUB_WEBHOOK_OLD_SECRETS": strings.Repeat("w", 16)},
		"unknown edition":          {"LABIC_EDITION": "private"},
		"bad base url":             {"LABIC_BASE_URL": "localhost:8080"},
		"bad session ttl":          {"LABIC_SESSION_TTL": "-1h"},
		"empty brand":              {"LABIC_BRAND": "   "},
	}
	for name, values := range cases {
		t.Run(name, func(t *testing.T) {
			v := map[string]string{}
			for key, value := range valid(nil) {
				v[key] = value
			}
			for key, value := range values {
				v[key] = value
			}
			if _, err := Load(env(v)); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestBrandAndURLNormalization(t *testing.T) {
	cfg, err := Load(env(valid(map[string]string{
		"LABIC_BRAND":    "Acme CI",
		"LABIC_BASE_URL": "https://ci.example.org/",
	})))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Brand != "Acme CI" {
		t.Fatalf("brand = %q", cfg.Brand)
	}
	if cfg.BaseURL != "https://ci.example.org" {
		t.Fatalf("base url = %q", cfg.BaseURL)
	}
}

func TestWebhookSecret(t *testing.T) {
	cfg, err := Load(env(valid(nil)))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.GitHub.WebhookSecret != "" {
		t.Fatalf("webhook secret = %q", cfg.GitHub.WebhookSecret)
	}
	cfg, err = Load(env(valid(map[string]string{
		"LABIC_GITHUB_WEBHOOK_SECRET": "0123456789abcdef",
	})))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.GitHub.WebhookSecret != "0123456789abcdef" {
		t.Fatalf("webhook secret = %q", cfg.GitHub.WebhookSecret)
	}
	if _, err := Load(env(valid(map[string]string{
		"LABIC_GITHUB_WEBHOOK_SECRET": "short",
	}))); err == nil {
		t.Fatal("short webhook secret accepted")
	}
}

func TestAgentLimits(t *testing.T) {
	cfg, err := Load(env(valid(nil)))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Agents != DefaultAgentLimits() {
		t.Fatalf("agent limits = %+v", cfg.Agents)
	}

	cfg, err = Load(env(valid(map[string]string{
		"LABIC_AGENT_ENROLL_TTL":         "2h",
		"LABIC_AGENT_ENROLL_PER_MINUTE":  "5",
		"LABIC_AGENT_METRICS_PER_MINUTE": "3",
		"LABIC_AGENT_MAX_STREAMS":        "7",
		"LABIC_AGENT_PING_INTERVAL":      "30s",
		"LABIC_AGENT_PONG_TIMEOUT":       "10s",
	})))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	want := AgentLimits{
		EnrollTTL:        2 * time.Hour,
		EnrollPerMinute:  5,
		MetricsPerMinute: 3,
		MaxStreams:       7,
		PingInterval:     30 * time.Second,
		PongTimeout:      10 * time.Second,
	}
	if cfg.Agents != want {
		t.Fatalf("agent limits = %+v, want %+v", cfg.Agents, want)
	}
}

func TestAgentLimitsRejectBadValues(t *testing.T) {
	cases := map[string]map[string]string{
		"zero ttl":         {"LABIC_AGENT_ENROLL_TTL": "0s"},
		"bad ttl":          {"LABIC_AGENT_ENROLL_TTL": "soon"},
		"zero enroll rate": {"LABIC_AGENT_ENROLL_PER_MINUTE": "0"},
		"bad stream limit": {"LABIC_AGENT_MAX_STREAMS": "-1"},
		"pong not shorter": {"LABIC_AGENT_PING_INTERVAL": "10s", "LABIC_AGENT_PONG_TIMEOUT": "10s"},
	}
	for name, values := range cases {
		t.Run(name, func(t *testing.T) {
			v := valid(nil)
			for key, value := range values {
				v[key] = value
			}
			if _, err := Load(env(v)); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestCloudToggle(t *testing.T) {
	cfg, err := Load(env(valid(nil)))
	if err != nil || cfg.CloudEnabled {
		t.Fatalf("cloud should default off: %v %v", cfg.CloudEnabled, err)
	}
	cfg, err = Load(env(valid(map[string]string{"LABIC_CLOUD_ENABLED": "true"})))
	if err != nil || !cfg.CloudEnabled {
		t.Fatalf("cloud toggle = %v %v", cfg.CloudEnabled, err)
	}
}

func TestAgentDistDir(t *testing.T) {
	cfg, err := Load(env(valid(map[string]string{"LABIC_AGENT_DIST_DIR": " /srv/labic/dist "})))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.AgentDistDir != "/srv/labic/dist" {
		t.Fatalf("dist dir = %q", cfg.AgentDistDir)
	}
}

func TestWebhookRetention(t *testing.T) {
	cfg, err := Load(env(valid(nil)))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.WebhookRetention != 30*24*time.Hour {
		t.Fatalf("retention = %v", cfg.WebhookRetention)
	}
	cfg, err = Load(env(valid(map[string]string{"LABIC_WEBHOOK_RETENTION": "48h"})))
	if err != nil || cfg.WebhookRetention != 48*time.Hour {
		t.Fatalf("retention override = %v err = %v", cfg.WebhookRetention, err)
	}
	for _, value := range []string{"0s", "-1h", "soon"} {
		if _, err := Load(env(valid(map[string]string{"LABIC_WEBHOOK_RETENTION": value}))); err == nil {
			t.Fatalf("retention %q was accepted", value)
		}
	}
}

func TestStaleJobAfter(t *testing.T) {
	cfg, err := Load(env(valid(nil)))
	if err != nil || cfg.StaleJobAfter != 2*time.Hour {
		t.Fatalf("default stale after = %v err = %v", cfg.StaleJobAfter, err)
	}
	cfg, err = Load(env(valid(map[string]string{"LABIC_JOB_STALE_AFTER": "90m"})))
	if err != nil || cfg.StaleJobAfter != 90*time.Minute {
		t.Fatalf("stale after override = %v err = %v", cfg.StaleJobAfter, err)
	}
	for _, value := range []string{"0s", "-5m", "never"} {
		if _, err := Load(env(valid(map[string]string{"LABIC_JOB_STALE_AFTER": value}))); err == nil {
			t.Fatalf("stale after %q was accepted", value)
		}
	}
}

func TestCloudHostTimeout(t *testing.T) {
	cfg, err := Load(env(valid(nil)))
	if err != nil || cfg.CloudHostTimeout != 10*time.Minute {
		t.Fatalf("default cloud host timeout = %v err = %v", cfg.CloudHostTimeout, err)
	}
	cfg, err = Load(env(valid(map[string]string{"LABIC_CLOUD_HOST_TIMEOUT": "3m"})))
	if err != nil || cfg.CloudHostTimeout != 3*time.Minute {
		t.Fatalf("timeout override = %v err = %v", cfg.CloudHostTimeout, err)
	}
	for _, value := range []string{"0s", "-1m", "soon"} {
		if _, err := Load(env(valid(map[string]string{"LABIC_CLOUD_HOST_TIMEOUT": value}))); err == nil {
			t.Fatalf("timeout %q was accepted", value)
		}
	}
}

func TestTrustedProxies(t *testing.T) {
	cfg, err := Load(env(valid(map[string]string{"LABIC_TRUSTED_PROXIES": "10.42.3.0/16, fd00::/8"})))
	if err != nil || len(cfg.TrustedProxies) != 2 || cfg.TrustedProxies[0].String() != "10.42.0.0/16" {
		t.Fatalf("proxies = %v, %v", cfg.TrustedProxies, err)
	}
	for _, value := range []string{"10.42.0.1", "proxy", "0.0.0.0/0", "::/0"} {
		if _, err := Load(env(valid(map[string]string{"LABIC_TRUSTED_PROXIES": value}))); err == nil {
			t.Errorf("%q was accepted", value)
		}
	}
}

func TestOperationSettings(t *testing.T) {
	for name, tc := range map[string]struct {
		set  map[string]string
		fail string
	}{
		"none":                {map[string]string{}, ""},
		"both":                {map[string]string{"LABIC_LOG_FORMAT": "json", "LABIC_METRICS_LISTEN": ":9090"}, ""},
		"a loopback listener": {map[string]string{"LABIC_LOG_FORMAT": "text", "LABIC_METRICS_LISTEN": "127.0.0.1:9090"}, ""},
		"an unknown format":   {map[string]string{"LABIC_LOG_FORMAT": "xml"}, "LABIC_LOG_FORMAT"},
		"the public port":     {map[string]string{"LABIC_METRICS_LISTEN": ":8080"}, "LABIC_METRICS_LISTEN"},
		"another public port": {map[string]string{"LABIC_LISTEN": "0.0.0.0:80", "LABIC_METRICS_LISTEN": "127.0.0.1:80"}, "LABIC_METRICS_LISTEN"},
		"an address, no port": {map[string]string{"LABIC_METRICS_LISTEN": "9090"}, "LABIC_METRICS_LISTEN"},
	} {
		cfg, err := Load(env(valid(tc.set)))
		if tc.fail != "" {
			if err == nil || !strings.Contains(err.Error(), tc.fail) {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if err != nil || cfg.LogFormat != tc.set["LABIC_LOG_FORMAT"] || cfg.MetricsListen != tc.set["LABIC_METRICS_LISTEN"] {
			t.Errorf("%s: format %q, metrics %q, %v", name, cfg.LogFormat, cfg.MetricsListen, err)
		}
	}
}
