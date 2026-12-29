package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
)

const manifests = "../../deploy/k8s"

// TestManifestSettings loads the settings of the example overlay, so a setting that is missing, refused or misspelled fails here and not in a cluster.
func TestManifestSettings(t *testing.T) {
	settings := map[string]string{"LABIC_DATABASE_URL": "postgres://db.example.com/labic"}
	for _, name := range []string{"base/labic.env", "example/settings.env", "example/secret.env"} {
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
	read := map[string]bool{}
	cfg, err := config.Load(func(name string) string {
		read[name] = true
		return settings[name]
	})
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Builds.Enabled || !cfg.GitHubConfigured() || cfg.GitHub.WebhookSecret == "" || cfg.Builds.S3.BucketURL == "" || len(cfg.TrustedProxies) == 0 {
		t.Fatalf("the example is not complete: %+v", cfg)
	}
	for name := range settings {
		if !read[name] {
			t.Errorf("%s is not a setting", name)
		}
	}
}

// TestAlertsMatchTheCode keeps alerts from watching for messages that nobody logs, or pointing at sections that do not exist.
func TestAlertsMatchTheCode(t *testing.T) {
	rules, err := os.ReadFile(filepath.Join(manifests, "base/alerts.yaml"))
	if err != nil {
		t.Fatal(err)
	}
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
	filters := regexp.MustCompile(`\|[=~] "([^"]+)"`).FindAllStringSubmatch(string(rules), -1)
	if alerts := strings.Count(string(rules), "- alert: "); alerts == 0 || len(filters) != alerts {
		t.Fatalf("%d filters for %d alerts", len(filters), alerts)
	}
	for _, filter := range filters {
		for message := range strings.SplitSeq(filter[1], "|") {
			if !strings.Contains(source.String(), `"`+message) {
				t.Errorf("no code logs %q", message)
			}
		}
	}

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
	for _, link := range regexp.MustCompile(`runbook\.md#(\S+)`).FindAllStringSubmatch(string(rules), -1) {
		if !sections[link[1]] {
			t.Errorf("the runbook has no section %s", link[1])
		}
	}
}
