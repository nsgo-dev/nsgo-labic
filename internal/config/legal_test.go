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
	write("terms.ja.md")
	write("terms.zh-Hans.md")
	if translated, err := load(); err != nil || !slices.Equal(translated.Pages, support.Pages) {
		t.Fatalf("with translations: %q, %v", translated.Pages, err)
	}
	write("seller.ja.md")
	if _, err := load(); err == nil {
		t.Fatal("a translation of a page that does not exist was accepted")
	}
	write("seller.md")
	write("terms.xx.md")
	if _, err := load(); err == nil {
		t.Fatal("a translation into a language without pages was accepted")
	}
	if err := os.Remove(filepath.Join(dir, "terms.xx.md")); err != nil {
		t.Fatal(err)
	}
	env["LABIC_TERMS_URL"] = "https://example.com/terms"
	if _, err := load(); err == nil {
		t.Fatal("two sources of the terms were accepted")
	}
}
