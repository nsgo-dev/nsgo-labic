package config

import (
	"strings"
	"testing"
)

func TestBuildsConfig(t *testing.T) {
	base := map[string]string{
		"LABIC_SECRET_KEY":         strings.Repeat("a", 32),
		"LABIC_BUILDS_ENABLED":     "true",
		"LABIC_BUILD_SECRETS_KEY":  strings.Repeat("b", 32),
		"LABIC_BUILD_ARTIFACT_DIR": "/var/lib/labic",
		"LABIC_BUILD_LAUNCHER":     "docker",
		"LABIC_BUILD_DOCKER_IMAGE": "runner",
	}
	load := func(changes map[string]string) (Config, error) {
		return Load(func(name string) string {
			if value, ok := changes[name]; ok {
				return value
			}
			return base[name]
		})
	}
	cfg, err := load(nil)
	if err != nil || !cfg.Builds.Enabled || cfg.Builds.RunnerURL != cfg.BaseURL || cfg.Builds.MaxRunners != 10 {
		t.Fatalf("builds = %+v, %v", cfg.Builds, err)
	}
	if cfg, err := load(map[string]string{"LABIC_BUILDS_ENABLED": "", "LABIC_BUILD_LAUNCHER": "bad"}); err != nil || cfg.Builds.Enabled {
		t.Fatalf("disabled builds = %+v, %v", cfg.Builds, err)
	}
	if cfg, err := load(map[string]string{"LABIC_BUILD_SECRETS_OLD_KEYS": "one two"}); err != nil || len(cfg.Builds.OldSecretsKeys) != 2 {
		t.Fatalf("old keys = %+v, %v", cfg.Builds, err)
	}
	if cfg, err := load(map[string]string{"LABIC_BUILD_LAUNCHER": "hosts", "LABIC_BUILD_DOCKER_IMAGE": ""}); err != nil || cfg.Builds.Launcher != "hosts" {
		t.Fatalf("hosts only = %+v, %v", cfg.Builds, err)
	}
	if _, err := load(map[string]string{"LABIC_BUILD_SITE": "preview", "LABIC_BUILD_DEMO": "true"}); err != nil {
		t.Fatalf("a demonstration = %v", err)
	}
	if _, err := load(map[string]string{"LABIC_BUILD_SITE": "public", "LABIC_BUILD_LAUNCHER": "hosts", "LABIC_BASE_URL": "https://cloud.test"}); err != nil {
		t.Fatalf("a public site = %v", err)
	}
	for name, changes := range map[string]map[string]string{
		"docker with a site":       {"LABIC_BUILD_SITE": "preview", "LABIC_BASE_URL": "https://cloud.test"},
		"http with a site":         {"LABIC_BUILD_SITE": "preview", "LABIC_BUILD_LAUNCHER": "hosts"},
		"http pages with a site":   {"LABIC_BUILD_SITE": "preview", "LABIC_BUILD_LAUNCHER": "hosts", "LABIC_BASE_URL": "http://cloud.test", "LABIC_BUILD_RUNNER_URL": "https://cloud.test"},
		"http runners with a site": {"LABIC_BUILD_SITE": "preview", "LABIC_BUILD_LAUNCHER": "hosts", "LABIC_BASE_URL": "https://cloud.test", "LABIC_BUILD_RUNNER_URL": "http://cloud.test"},
		"public demonstration":     {"LABIC_BUILD_SITE": "public", "LABIC_BUILD_DEMO": "true"},
		"short key":                {"LABIC_BUILD_SECRETS_KEY": "short"},
		"shared key":               {"LABIC_BUILD_SECRETS_KEY": strings.Repeat("a", 32)},
		"no directory":             {"LABIC_BUILD_ARTIFACT_DIR": ""},
		"no launcher":              {"LABIC_BUILD_LAUNCHER": ""},
		"no image":                 {"LABIC_BUILD_DOCKER_IMAGE": ""},
		"live stripe key":          {"LABIC_STRIPE_KEY": "rk_live_x", "LABIC_STRIPE_WEBHOOK_SECRET": "w", "LABIC_STRIPE_PRICE_STARTER": "a", "LABIC_STRIPE_PRICE_TEAM": "b", "LABIC_STRIPE_PRICE_CREDITS": "c"},
		"full live key":            {"LABIC_STRIPE_KEY": "sk_live_x", "LABIC_STRIPE_LIVE": "true", "LABIC_STRIPE_WEBHOOK_SECRET": "w", "LABIC_STRIPE_PRICE_STARTER": "a", "LABIC_STRIPE_PRICE_TEAM": "b", "LABIC_STRIPE_PRICE_CREDITS": "c"},
		"test key in live mode":    {"LABIC_STRIPE_KEY": "rk_test_x", "LABIC_STRIPE_LIVE": "true", "LABIC_STRIPE_WEBHOOK_SECRET": "w", "LABIC_STRIPE_PRICE_STARTER": "a", "LABIC_STRIPE_PRICE_TEAM": "b", "LABIC_STRIPE_PRICE_CREDITS": "c"},
		"stripe without prices":    {"LABIC_STRIPE_KEY": "rk_test_x"},
		"incomplete bucket":        {"LABIC_BUILD_S3_BUCKET_URL": "https://s3.test/b"},
		"plain http bucket": {"LABIC_BUILD_S3_BUCKET_URL": "http://s3.test/b", "LABIC_BUILD_S3_REGION": "auto",
			"LABIC_BUILD_S3_ACCESS_KEY_ID": "id", "LABIC_BUILD_S3_SECRET_ACCESS_KEY": "secret"},
		"negative account age": {"LABIC_BUILD_FREE_ACCOUNT_DAYS": "-1"},
		"other Linux rate":     {"LABIC_BUILD_SITE": "preview", "LABIC_CREDITS_PER_MINUTE_LINUX": "2"},
		"unknown site":         {"LABIC_BUILD_SITE": "on"},
		"zero runners":         {"LABIC_BUILD_MAX_RUNNERS": "0"},
		"incomplete":           {"LABIC_BUILD_LAUNCHER": "gcp"},
		"plain http": {"LABIC_BUILD_LAUNCHER": "gcp", "LABIC_BUILD_GCP_CREDENTIALS_FILE": "f",
			"LABIC_BUILD_GCP_PROJECT": "p", "LABIC_BUILD_GCP_ZONE": "z", "LABIC_BUILD_GCP_IMAGE": "i"},
	} {
		if _, err := load(changes); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
