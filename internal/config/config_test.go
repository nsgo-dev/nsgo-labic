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
