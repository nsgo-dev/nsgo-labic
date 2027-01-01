package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
	"github.com/nsgo-dev/nsgo-labic/internal/logging"
)

const manifests = "../../deploy/k8s"

// manifestSettings reads settings files of the manifests, the later ones over the earlier.
func manifestSettings(t *testing.T, names ...string) map[string]string {
	t.Helper()
	settings := map[string]string{"LABIC_DATABASE_URL": "postgres://db.example.com/labic"}
	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(manifests, name))
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.Lines(string(data)) {
			key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
			if !ok || strings.HasPrefix(line, "#") {
				continue
			}
			if name == "example/secret.env" {
				if value != "" {
					t.Errorf("%s holds a value for %s", name, key)
				}
				value = key + strings.Repeat("x", 32)
			}
			settings[key] = value
		}
	}
	return settings
}

// TestRunnerServiceSettings loads what a deployment on the same base sets that only serves GitHub Actions jobs. It has no site, so it needs no support address.
func TestRunnerServiceSettings(t *testing.T) {
	settings := manifestSettings(t, "base/labic.env", "example/secret.env")
	settings["LABIC_BUILDS_ENABLED"], settings["LABIC_SIGNUP_ALLOWLIST"], settings["LABIC_RUNNERS_FILE"] = "false", "octocat", exampleRunners(t)
	cfg, err := config.Load(func(name string) string { return settings[name] })
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.JobsEnabled || cfg.Builds.Enabled || cfg.Builds.Site != "" || cfg.Support.Email != "" || cfg.Support.TermsURL != "" || len(cfg.Runners.Classes) != 4 {
		t.Fatalf("settings = %+v", cfg)
	}
}

// TestManifestSettings loads the settings of the example overlay, so a setting that is missing, refused or misspelled fails here and not in a cluster.
func TestManifestSettings(t *testing.T) {
	settings := manifestSettings(t, "base/labic.env", "example/settings.env", "example/secret.env")
	metrics, err := os.ReadFile(filepath.Join(manifests, "metrics/kustomization.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, setting := range regexp.MustCompile(`"(LABIC_\w+)=([^"]*)"`).FindAllStringSubmatch(string(metrics), -1) {
		settings[setting[1]] = setting[2]
	}
	read := map[string]bool{}
	cfg, err := config.Load(func(name string) string {
		read[name] = true
		return settings[name]
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := checkImageProtocol(cfg.Builds.GCP.Image); err != nil {
		t.Error(err)
	}
	if cfg.JobsEnabled || !cfg.Builds.Enabled || !cfg.GitHubConfigured() || cfg.GitHub.WebhookSecret == "" || cfg.Builds.S3.BucketURL == "" || cfg.Builds.KMSKey == "" || len(cfg.TrustedProxies) == 0 || cfg.MetricsListen == "" || cfg.LogFormat != logging.JSON {
		t.Fatalf("the example is not complete: %+v", cfg)
	}
	// Google's client reads this one itself.
	read["GOOGLE_APPLICATION_CREDENTIALS"] = true
	for name := range settings {
		if !read[name] {
			t.Errorf("%s is not a setting", name)
		}
	}
}

// exampleRunners returns the example of the runners file with credentials files that exist here.
func exampleRunners(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(manifests, "example/runners.json"))
	if err != nil {
		t.Fatal(err)
	}
	const mounted = "/run/secrets/labic/"
	dir := t.TempDir() + "/"
	for _, match := range regexp.MustCompile(`"`+mounted+`([^"]+)"`).FindAllStringSubmatch(string(data), -1) {
		if err := os.WriteFile(dir+match[1], []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	file := dir + "runners.json"
	if err := os.WriteFile(file, []byte(strings.ReplaceAll(string(data), mounted, dir)), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// TestAlertsMatchTheCode keeps alerts from watching for messages that nobody logs, or pointing at sections that do not exist.
func TestAlertsMatchTheCode(t *testing.T) {
	rules, err := os.ReadFile(filepath.Join(manifests, "base/alerts.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	source := sourceText(t)
	filters := regexp.MustCompile(`\|[=~] "([^"]+)"`).FindAllStringSubmatch(string(rules), -1)
	if alerts := strings.Count(string(rules), "- alert: "); alerts == 0 || len(filters) != alerts {
		t.Fatalf("%d filters for %d alerts", len(filters), alerts)
	}
	for _, filter := range filters {
		for message := range strings.SplitSeq(filter[1], "|") {
			if !strings.Contains(source, `"`+message) {
				t.Errorf("no code logs %q", message)
			}
		}
	}
	checkRunbookLinks(t, string(rules))
}

// TestMetricAlertsMatchTheCode does the same for the rules of Prometheus.
func TestMetricAlertsMatchTheCode(t *testing.T) {
	rules, err := os.ReadFile("../../deploy/prometheus/rules.yaml")
	if err != nil {
		t.Fatal(err)
	}
	source := sourceText(t)
	alerts := strings.Count(string(rules), "- alert: ")
	names := regexp.MustCompile(`\blabic_\w+`).FindAllString(string(rules), -1)
	if alerts == 0 || len(names) < alerts || strings.Count(string(rules), "runbook_url: ") != alerts {
		t.Fatalf("%d metrics for %d alerts", len(names), alerts)
	}
	for _, name := range names {
		if !strings.Contains(source, `"`+name+`"`) {
			t.Errorf("no code has the metric %s", name)
		}
	}
	checkRunbookLinks(t, string(rules))
}

// sourceText is the code of the control plane without its tests.
func sourceText(t *testing.T) string {
	t.Helper()
	source := strings.Builder{}
	for _, root := range []string{".", "../../internal"} {
		if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			data, err := os.ReadFile(path)
			source.Write(data)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	return source.String()
}

func checkRunbookLinks(t *testing.T, rules string) {
	t.Helper()
	runbook, err := os.ReadFile("../../docs/runbook.md")
	if err != nil {
		t.Fatal(err)
	}
	sections := map[string]bool{}
	for line := range strings.Lines(string(runbook)) {
		if title, ok := strings.CutPrefix(line, "## "); ok {
			sections[strings.ReplaceAll(strings.ToLower(strings.TrimSpace(title)), " ", "-")] = true
		}
	}
	for _, link := range regexp.MustCompile(`runbook\.md#(\S+)`).FindAllStringSubmatch(rules, -1) {
		if !sections[link[1]] {
			t.Errorf("the runbook has no section %s", link[1])
		}
	}
}
