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
		"short secret":    {"LABIC_SECRET_KEY": "short"},
		"unknown edition": {"LABIC_EDITION": "private"},
		"bad base url":    {"LABIC_BASE_URL": "localhost:8080"},
		"bad session ttl": {"LABIC_SESSION_TTL": "-1h"},
		"empty brand":     {"LABIC_BRAND": "   "},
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

func TestLimitsDefaultsAndOverrides(t *testing.T) {
	cfg, err := Load(env(valid(nil)))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Limits.MaxStreams != 2000 || cfg.Limits.MaxStreamsPerMachine != 2 ||
		cfg.Limits.MaxStreamsPerIP != 20 || cfg.Limits.AuthFailuresPerMinute != 10 ||
		cfg.Limits.GlobalAuthFailuresPerMinute != 1000 ||
		cfg.Limits.TelemetryMinInterval != 5*time.Second || cfg.Limits.AgentBodyBytes != 8192 {
		t.Fatalf("default limits = %+v", cfg.Limits)
	}

	cfg, err = Load(env(valid(map[string]string{
		"LABIC_WS_MAX_CONNECTIONS":              "10",
		"LABIC_WS_MAX_PER_MACHINE":              "1",
		"LABIC_WS_MAX_PER_IP":                   "2",
		"LABIC_AUTH_FAILURES_PER_MINUTE":        "3",
		"LABIC_AUTH_FAILURES_GLOBAL_PER_MINUTE": "4",
		"LABIC_TELEMETRY_MIN_INTERVAL":          "2s",
		"LABIC_AGENT_MAX_BODY_BYTES":            "4096",
		"LABIC_TRUST_FORWARDED_FOR":             "1",
	})))
	if err != nil {
		t.Fatalf("load overrides: %v", err)
	}
	if cfg.Limits.MaxStreams != 10 || cfg.Limits.MaxStreamsPerMachine != 1 ||
		cfg.Limits.MaxStreamsPerIP != 2 || cfg.Limits.AuthFailuresPerMinute != 3 ||
		cfg.Limits.GlobalAuthFailuresPerMinute != 4 ||
		cfg.Limits.TelemetryMinInterval != 2*time.Second ||
		cfg.Limits.AgentBodyBytes != 4096 || !cfg.Limits.TrustForwardedFor {
		t.Fatalf("overridden limits = %+v", cfg.Limits)
	}

	for name, values := range map[string]map[string]string{
		"zero connections": {"LABIC_WS_MAX_CONNECTIONS": "0"},
		"tiny body":        {"LABIC_AGENT_MAX_BODY_BYTES": "10"},
		"bad interval":     {"LABIC_TELEMETRY_MIN_INTERVAL": "soon"},
	} {
		if _, err := Load(env(valid(values))); err == nil {
			t.Fatalf("%s was accepted", name)
		}
	}
}
