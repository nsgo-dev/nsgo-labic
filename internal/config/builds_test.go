package config

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestBuildsConfig(t *testing.T) {
	base := map[string]string{
		"LABIC_SECRET_KEY":         strings.Repeat("a", 32),
		"LABIC_BUILDS_ENABLED":     "true",
		"LABIC_BUILD_SECRETS_KEY":  strings.Repeat("b", 32),
		"LABIC_BUILD_ARTIFACT_DIR": "/var/lib/labic",
		"LABIC_BUILD_LAUNCHER":     "docker",
		"LABIC_BUILD_DOCKER_IMAGE": "runner",
		"LABIC_SUPPORT_EMAIL":      "support@example.com",
		"LABIC_TERMS_URL":          "https://example.com/terms",
		"LABIC_PRIVACY_URL":        "https://example.com/privacy",
		"LABIC_TERMS_VERSION":      "2027-01-15",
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
	if _, err := load(map[string]string{"LABIC_BUILD_SITE": "preview", "LABIC_BUILD_DEMO": "true", "LABIC_SUPPORT_EMAIL": "", "LABIC_TERMS_URL": "", "LABIC_PRIVACY_URL": "", "LABIC_TERMS_VERSION": ""}); err != nil {
		t.Fatalf("a demonstration = %v", err)
	}
	if _, err := load(map[string]string{"LABIC_BUILD_SITE": "public", "LABIC_BUILD_LAUNCHER": "hosts", "LABIC_BASE_URL": "https://cloud.test"}); err != nil {
		t.Fatalf("a public site = %v", err)
	}
	if cfg.Builds.TermsVersion != "2027-01-15" {
		t.Fatalf("terms version = %q", cfg.Builds.TermsVersion)
	}
	// The runner service asks nobody for terms, and any value there is harmless.
	if cfg, err := load(map[string]string{"LABIC_BUILDS_ENABLED": "", "LABIC_TERMS_VERSION": "not a version"}); err != nil || cfg.Builds.TermsVersion != "" {
		t.Fatalf("terms without builds = %q, %v", cfg.Builds.TermsVersion, err)
	}
	if cfg.Builds.Apple != AppleWaitlist || !cfg.JobsEnabled {
		t.Fatalf("defaults = Apple %q, jobs %v", cfg.Builds.Apple, cfg.JobsEnabled)
	}
	if cfg, err := load(map[string]string{"LABIC_BUILD_APPLE": "on", "LABIC_JOBS_ENABLED": "false"}); err != nil || cfg.Builds.Apple != AppleOn || cfg.JobsEnabled {
		t.Fatalf("packages only = %+v, %v", cfg.Builds, err)
	}
	if cfg, err := load(map[string]string{"LABIC_OPERATOR_GITHUB_IDS": "7  12", "LABIC_BUILD_MINIMUM_CLIENTS": "ios/1.2.0 android/3"}); err != nil ||
		!slices.Equal(cfg.Builds.Operators, []int64{7, 12}) || !maps.Equal(cfg.Builds.MinimumClients, map[string]string{"ios": "1.2.0", "android": "3"}) {
		t.Fatalf("operators and clients = %+v, %v", cfg.Builds, err)
	}
	if len(cfg.Builds.Operators) != 0 || len(cfg.Builds.MinimumClients) != 0 {
		t.Fatalf("operators %v and clients %v by default", cfg.Builds.Operators, cfg.Builds.MinimumClients)
	}
	if cfg.Builds.DrainTimeout != time.Minute {
		t.Fatalf("drain timeout = %s", cfg.Builds.DrainTimeout)
	}
	if cfg, err := load(map[string]string{"LABIC_BUILD_DRAIN_TIMEOUT": "0"}); err != nil || cfg.Builds.DrainTimeout != 0 {
		t.Fatalf("no drain = %s, %v", cfg.Builds.DrainTimeout, err)
	}
	smtp := func(changes map[string]string) map[string]string {
		all := map[string]string{"LABIC_SMTP_ADDRESS": "smtp.example.com:587", "LABIC_SMTP_USERNAME": "user", "LABIC_SMTP_PASSWORD": "pass", "LABIC_MAIL_FROM": "NSGo Cloud <cloud@example.com>"}
		maps.Copy(all, changes)
		return all
	}
	if cfg, err := load(smtp(nil)); err != nil || cfg.Builds.Mail != (BuildsMail{Address: "smtp.example.com:587", Username: "user", Password: "pass", From: "NSGo Cloud <cloud@example.com>"}) {
		t.Fatalf("mail = %+v, %v", cfg.Builds.Mail, err)
	}
	if cfg, err := load(smtp(map[string]string{"LABIC_BUILDS_ENABLED": "", "LABIC_SMTP_PASSWORD": ""})); err != nil || cfg.Builds.Mail != (BuildsMail{}) {
		t.Fatalf("mail without builds = %+v, %v", cfg.Builds.Mail, err)
	}
	phones := func(changes map[string]string) map[string]string {
		all := map[string]string{"LABIC_APNS_KEY": "-----BEGIN", "LABIC_APNS_KEY_ID": "K1", "LABIC_APNS_TEAM_ID": "T1", "LABIC_APNS_TOPIC": "com.example.app", "LABIC_WEB_PUSH_KEY": "web"}
		maps.Copy(all, changes)
		return all
	}
	if cfg, err := load(phones(nil)); err != nil || cfg.Builds.Push != (BuildsPush{APNsKey: "-----BEGIN", APNsKeyID: "K1", APNsTeamID: "T1", APNsTopic: "com.example.app", WebPushKey: "web"}) {
		t.Fatalf("keys for phones = %+v, %v", cfg.Builds.Push, err)
	}
	if cfg, err := load(map[string]string{"LABIC_WEB_PUSH_KEY": "web"}); err != nil || cfg.Builds.Push != (BuildsPush{WebPushKey: "web"}) {
		t.Fatalf("a key for Android alone = %+v, %v", cfg.Builds.Push, err)
	}
	certificate := strings.Repeat("ab:", 31) + "ab"
	if cfg, err := load(map[string]string{"LABIC_APPLE_APP": "A1B2C3D4E5.com.example.app", "LABIC_ANDROID_APP": "com.example.app", "LABIC_ANDROID_CERTIFICATES": certificate + " " + certificate}); err != nil || cfg.Builds.Links.AppleApp != "A1B2C3D4E5.com.example.app" || cfg.Builds.Links.AndroidApp != "com.example.app" || !slices.Equal(cfg.Builds.Links.AndroidCertificates, []string{strings.ToUpper(certificate), strings.ToUpper(certificate)}) {
		t.Fatalf("apps for links = %+v, %v", cfg.Builds.Links, err)
	}
	const key = "projects/p/locations/global/keyRings/r/cryptoKeys/k"
	if cfg, err := load(map[string]string{"LABIC_BUILD_KMS_KEY": key, "LABIC_BUILD_KMS_OLD_KEYS": key + "1 " + key + "2"}); err != nil || cfg.Builds.KMSKey != key || len(cfg.Builds.OldKMSKeys) != 2 || len(cfg.Builds.SecretsKey) == 0 {
		t.Fatalf("a KMS key next to the local one = %+v, %v", cfg.Builds, err)
	}
	if cfg, err := load(map[string]string{"LABIC_BUILD_KMS_KEY": key, "LABIC_BUILD_SECRETS_KEY": ""}); err != nil || cfg.Builds.KMSKey != key {
		t.Fatalf("a KMS key alone = %+v, %v", cfg.Builds, err)
	}
	if cfg, err := load(nil); err != nil || cfg.Builds.DailyBudgetUSD != 0 || cfg.Builds.MonthlyBudgetUSD != 0 || cfg.Builds.MachineHourUSD != 0.15 {
		t.Fatalf("a budget nobody asked for = %+v, %v", cfg.Builds, err)
	}
	if cfg, err := load(map[string]string{"LABIC_BUILD_DAILY_BUDGET_USD": "20", "LABIC_BUILD_MONTHLY_BUDGET_USD": "400.5", "LABIC_BUILD_MACHINE_HOUR_USD": "0.2"}); err != nil ||
		cfg.Builds.DailyBudgetUSD != 20 || cfg.Builds.MonthlyBudgetUSD != 400.5 || cfg.Builds.MachineHourUSD != 0.2 {
		t.Fatalf("budget = %+v, %v", cfg.Builds, err)
	}
	for name, changes := range map[string]map[string]string{
		"budget without a number":  {"LABIC_BUILD_DAILY_BUDGET_USD": "$20"},
		"budget of zero":           {"LABIC_BUILD_MONTHLY_BUDGET_USD": "0"},
		"budget that is no number": {"LABIC_BUILD_MONTHLY_BUDGET_USD": "NaN"},
		"budget below one machine": {"LABIC_BUILD_DAILY_BUDGET_USD": "0.10"},
		"budget without machines":  {"LABIC_BUILD_DAILY_BUDGET_USD": "20", "LABIC_BUILD_LAUNCHER": "hosts"},
		"free machines":            {"LABIC_BUILD_MACHINE_HOUR_USD": "0"},
		"drain without a unit":     {"LABIC_BUILD_DRAIN_TIMEOUT": "60"},
		"negative drain":           {"LABIC_BUILD_DRAIN_TIMEOUT": "-1s"},
		"no key":                   {"LABIC_BUILD_SECRETS_KEY": ""},
		"short key next to KMS":    {"LABIC_BUILD_KMS_KEY": key, "LABIC_BUILD_SECRETS_KEY": "short"},
		"old keys alone":           {"LABIC_BUILD_KMS_KEY": key, "LABIC_BUILD_SECRETS_KEY": "", "LABIC_BUILD_SECRETS_OLD_KEYS": "one"},
		"old KMS keys alone":       {"LABIC_BUILD_KMS_OLD_KEYS": key},
		"version of a KMS key":     {"LABIC_BUILD_KMS_KEY": key + "/cryptoKeyVersions/1"},
		"short name of a KMS key":  {"LABIC_BUILD_KMS_KEY": "k"},
		"bad old KMS key":          {"LABIC_BUILD_KMS_KEY": key, "LABIC_BUILD_KMS_OLD_KEYS": "k"},
		"mail without a password":  smtp(map[string]string{"LABIC_SMTP_PASSWORD": ""}),
		"mail without a sender":    smtp(map[string]string{"LABIC_MAIL_FROM": ""}),
		"mail server without port": smtp(map[string]string{"LABIC_SMTP_ADDRESS": "smtp.example.com"}),
		"sender is no address":     smtp(map[string]string{"LABIC_MAIL_FROM": "NSGo Cloud"}),
		"iPhones without a team":   phones(map[string]string{"LABIC_APNS_TEAM_ID": ""}),
		"iPhones without a key":    phones(map[string]string{"LABIC_APNS_KEY": ""}),
		"Apple app without a team": {"LABIC_APPLE_APP": "com.example.app"},
		"Android app alone":        {"LABIC_ANDROID_APP": "com.example.app"},
		"certificate alone":        {"LABIC_ANDROID_CERTIFICATES": certificate},
		"bad certificate":          {"LABIC_ANDROID_APP": "com.example.app", "LABIC_ANDROID_CERTIFICATES": "ab:cd"},
		"docker with a site":       {"LABIC_BUILD_SITE": "preview", "LABIC_BASE_URL": "https://cloud.test"},
		"http with a site":         {"LABIC_BUILD_SITE": "preview", "LABIC_BUILD_LAUNCHER": "hosts"},
		"http pages with a site":   {"LABIC_BUILD_SITE": "preview", "LABIC_BUILD_LAUNCHER": "hosts", "LABIC_BASE_URL": "http://cloud.test", "LABIC_BUILD_RUNNER_URL": "https://cloud.test"},
		"http runners with a site": {"LABIC_BUILD_SITE": "preview", "LABIC_BUILD_LAUNCHER": "hosts", "LABIC_BASE_URL": "https://cloud.test", "LABIC_BUILD_RUNNER_URL": "http://cloud.test"},
		"site without support":     {"LABIC_BUILD_SITE": "preview", "LABIC_BUILD_LAUNCHER": "hosts", "LABIC_BASE_URL": "https://cloud.test", "LABIC_SUPPORT_EMAIL": ""},
		"site without terms":       {"LABIC_BUILD_SITE": "preview", "LABIC_BUILD_LAUNCHER": "hosts", "LABIC_BASE_URL": "https://cloud.test", "LABIC_TERMS_URL": ""},
		"site without privacy":     {"LABIC_BUILD_SITE": "public", "LABIC_BUILD_LAUNCHER": "hosts", "LABIC_BASE_URL": "https://cloud.test", "LABIC_PRIVACY_URL": ""},
		"name in the support mail": {"LABIC_SUPPORT_EMAIL": "Support <support@example.com>"},
		"site without a version":   {"LABIC_BUILD_SITE": "preview", "LABIC_BUILD_LAUNCHER": "hosts", "LABIC_BASE_URL": "https://cloud.test", "LABIC_TERMS_VERSION": ""},
		"terms version":            {"LABIC_TERMS_VERSION": "version 2"},
		"version without terms":    {"LABIC_TERMS_URL": ""},
		"http terms":               {"LABIC_TERMS_URL": "http://example.com/terms"},
		"privacy without a host":   {"LABIC_PRIVACY_URL": "https:///privacy"},
		"unknown Apple state":      {"LABIC_BUILD_APPLE": "yes"},
		"workspace by name":        {"LABIC_BUILD_APPLE_ON_LINUX": "1 example"},
		"operator by name":         {"LABIC_OPERATOR_GITHUB_IDS": "7 alice"},
		"client without a version": {"LABIC_BUILD_MINIMUM_CLIENTS": "ios"},
		"unknown jobs state":       {"LABIC_JOBS_ENABLED": "no"},
		"neither jobs nor builds":  {"LABIC_JOBS_ENABLED": "false", "LABIC_BUILDS_ENABLED": "false"},
		"cloud hosts without jobs": {"LABIC_JOBS_ENABLED": "false", "LABIC_CLOUD_ENABLED": "true"},
		"public demonstration":     {"LABIC_BUILD_SITE": "public", "LABIC_BUILD_DEMO": "true"},
		"short key":                {"LABIC_BUILD_SECRETS_KEY": "short"},
		"shared key":               {"LABIC_BUILD_SECRETS_KEY": strings.Repeat("a", 32)},
		"shared with an old key":   {"LABIC_BUILD_SECRETS_KEY": strings.Repeat("o", 32), "LABIC_SECRET_OLD_KEYS": strings.Repeat("o", 32)},
		"no directory":             {"LABIC_BUILD_ARTIFACT_DIR": ""},
		"no launcher":              {"LABIC_BUILD_LAUNCHER": ""},
		"no image":                 {"LABIC_BUILD_DOCKER_IMAGE": ""},
		"live stripe key":          {"LABIC_STRIPE_KEY": "rk_live_x", "LABIC_STRIPE_WEBHOOK_SECRET": "w", "LABIC_STRIPE_PRICE_STARTER": "a", "LABIC_STRIPE_PRICE_TEAM": "b", "LABIC_STRIPE_PRICE_CREDITS": "c"},
		"full live key":            {"LABIC_STRIPE_KEY": "sk_live_x", "LABIC_STRIPE_LIVE": "true", "LABIC_STRIPE_WEBHOOK_SECRET": "w", "LABIC_STRIPE_PRICE_STARTER": "a", "LABIC_STRIPE_PRICE_TEAM": "b", "LABIC_STRIPE_PRICE_CREDITS": "c"},
		"test key in live mode":    {"LABIC_STRIPE_KEY": "rk_test_x", "LABIC_STRIPE_LIVE": "true", "LABIC_STRIPE_WEBHOOK_SECRET": "w", "LABIC_STRIPE_PRICE_STARTER": "a", "LABIC_STRIPE_PRICE_TEAM": "b", "LABIC_STRIPE_PRICE_CREDITS": "c"},
		"stripe without prices":    {"LABIC_STRIPE_KEY": "rk_test_x"},
		"other stripe portal":      {"LABIC_STRIPE_KEY": "rk_test_x", "LABIC_STRIPE_PORTAL": "price_x", "LABIC_STRIPE_WEBHOOK_SECRET": "w", "LABIC_STRIPE_PRICE_STARTER": "a", "LABIC_STRIPE_PRICE_TEAM": "b", "LABIC_STRIPE_PRICE_CREDITS": "c"},
		"incomplete bucket":        {"LABIC_BUILD_S3_BUCKET_URL": "https://s3.test/b"},
		"plain http bucket": {"LABIC_BUILD_S3_BUCKET_URL": "http://s3.test/b", "LABIC_BUILD_S3_REGION": "auto",
			"LABIC_BUILD_S3_ACCESS_KEY_ID": "id", "LABIC_BUILD_S3_SECRET_ACCESS_KEY": "secret"},
		"negative account age": {"LABIC_BUILD_FREE_ACCOUNT_DAYS": "-1"},
		"other Linux rate":     {"LABIC_BUILD_SITE": "preview", "LABIC_CREDITS_PER_MINUTE_LINUX": "2"},
		"unknown site":         {"LABIC_BUILD_SITE": "on"},
		"zero runners":         {"LABIC_BUILD_MAX_RUNNERS": "0"},
		"incomplete":           {"LABIC_BUILD_LAUNCHER": "gcp"},
	} {
		if _, err := load(changes); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestBuildsGCPConfig(t *testing.T) {
	load := func(changes map[string]string) (Builds, error) {
		values := map[string]string{
			"LABIC_SECRET_KEY":                 strings.Repeat("a", 32),
			"LABIC_BUILDS_ENABLED":             "true",
			"LABIC_BUILD_SECRETS_KEY":          strings.Repeat("b", 32),
			"LABIC_BUILD_ARTIFACT_DIR":         "/var/lib/labic",
			"LABIC_BUILD_LAUNCHER":             "gcp",
			"LABIC_BUILD_KMS_KEY":              "projects/p/locations/global/keyRings/r/cryptoKeys/k",
			"LABIC_BUILD_RUNNER_URL":           "https://cloud.test",
			"LABIC_BUILD_DEPLOYMENT":           "cloud-test",
			"LABIC_BUILD_GCP_CREDENTIALS_FILE": "f",
			"LABIC_BUILD_GCP_PROJECT":          "p",
			"LABIC_BUILD_GCP_ZONE":             "z",
			"LABIC_BUILD_GCP_IMAGE":            "projects/p/global/images/family/nsgo-runner-p2",
			"LABIC_BUILD_GCP_NETWORK":          "builds",
			"LABIC_BUILD_GCP_SUBNET":           "builds",
		}
		for name, value := range changes {
			values[name] = value
		}
		cfg, err := Load(func(name string) string { return values[name] })
		return cfg.Builds, err
	}
	b, err := load(nil)
	if err != nil || b.GCP.DiskGB != 60 || b.GCP.DiskType != "pd-balanced" || b.Deployment != "cloud-test" {
		t.Fatalf("defaults = %+v, %v", b, err)
	}
	if b, err = load(map[string]string{"LABIC_BUILD_GCP_ZONE": "us-central1-a us-central1-b"}); err != nil || !slices.Equal(b.GCP.Zones, []string{"us-central1-a", "us-central1-b"}) {
		t.Fatalf("zones = %q, %v", b.GCP.Zones, err)
	}
	if b, err = load(map[string]string{"LABIC_BUILD_GCP_IMAGE": "projects/p/global/images/nsgo-runner-0123456789ab"}); err != nil || b.GCP.Image != "projects/p/global/images/nsgo-runner-0123456789ab" {
		t.Fatalf("one image = %q, %v", b.GCP.Image, err)
	}
	b, err = load(map[string]string{"LABIC_BUILD_GCP_DISK_GB": "100", "LABIC_BUILD_GCP_DISK_TYPE": "pd-ssd"})
	if err != nil || b.GCP.DiskGB != 100 || b.GCP.DiskType != "pd-ssd" {
		t.Fatalf("chosen disk = %+v, %v", b.GCP, err)
	}
	if _, err := load(map[string]string{"LABIC_BUILD_KMS_KEY": "", "LABIC_BUILD_ALLOW_LOCAL_KEY": "true"}); err != nil {
		t.Fatalf("a local key that the operator allows: %v", err)
	}
	// A control plane for on-demand runners only has no signing credentials.
	if b, err := load(map[string]string{"LABIC_BUILDS_ENABLED": "false", "LABIC_BUILD_KMS_KEY": "", "LABIC_BUILD_SECRETS_KEY": ""}); err != nil || b.Enabled {
		t.Fatalf("without builds = %+v, %v", b, err)
	}
	for name, test := range map[string]struct{ variable, value, says string }{
		"no KMS key":              {"LABIC_BUILD_KMS_KEY", "", "LABIC_BUILD_KMS_KEY"},
		"no network":              {"LABIC_BUILD_GCP_NETWORK", "", "default network"},
		"default network":         {"LABIC_BUILD_GCP_NETWORK", "default", "default network"},
		"path of the default":     {"LABIC_BUILD_GCP_NETWORK", "projects/p/global/networks/default", "default network"},
		"no subnet":               {"LABIC_BUILD_GCP_SUBNET", "", "_SUBNET"},
		"no zone":                 {"LABIC_BUILD_GCP_ZONE", " ", "_ZONE"},
		"zones with a comma":      {"LABIC_BUILD_GCP_ZONE", "us-central1-a,us-central1-b", "spaces"},
		"image without a project": {"LABIC_BUILD_GCP_IMAGE", "nsgo-runner", "LABIC_BUILD_GCP_IMAGE"},
		"family without a name":   {"LABIC_BUILD_GCP_IMAGE", "projects/p/global/images/family/", "LABIC_BUILD_GCP_IMAGE"},
		"image of another cloud":  {"LABIC_BUILD_GCP_IMAGE", "ghcr.io/nsgo-dev/runner:latest", "LABIC_BUILD_GCP_IMAGE"},
		"no deployment":           {"LABIC_BUILD_DEPLOYMENT", "", "LABIC_BUILD_DEPLOYMENT"},
		"deployment is no label":  {"LABIC_BUILD_DEPLOYMENT", "Cloud.Test", "LABIC_BUILD_DEPLOYMENT"},
		"disk without a size":     {"LABIC_BUILD_GCP_DISK_GB", "big", "DISK_GB"},
		"disk under the image":    {"LABIC_BUILD_GCP_DISK_GB", "10", "DISK_GB"},
		"plain http":              {"LABIC_BUILD_RUNNER_URL", "http://cloud.test", "https"},
	} {
		if _, err := load(map[string]string{test.variable: test.value}); err == nil || !strings.Contains(err.Error(), test.says) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
