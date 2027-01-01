package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestLegalDirectory(t *testing.T) {
	dir := t.TempDir()
	env := map[string]string{"LABIC_LEGAL_DIR": dir}
	load := func() (Support, error) {
		return loadSupport(func(name string) string { return env[name] }, "https://cloud.test")
	}
	write := func(name string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("# Page"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("terms.md")
	write("commerce.md")
	if _, err := load(); err == nil {
		t.Fatal("a directory without a privacy policy was accepted")
	}
	write("privacy.md")
	support, err := load()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(support.Pages, []string{"terms", "privacy", "commerce"}) || support.TermsURL != "https://cloud.test/legal/terms" || support.PrivacyURL != "https://cloud.test/legal/privacy" {
		t.Fatalf("support = %+v", support)
	}
	env["LABIC_TERMS_URL"] = "https://example.com/terms"
	if _, err := load(); err == nil {
		t.Fatal("two sources of the terms were accepted")
	}
}
