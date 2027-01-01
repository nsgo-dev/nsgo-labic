package config

import (
	"fmt"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nsgo-dev/nsgo-labic/internal/i18n"
)

// Support holds where the operator answers and what applies to customers. Parts that are not set are not shown.
type Support struct {
	Email      string
	TermsURL   string
	PrivacyURL string
	// Dir holds the legal pages that the control plane serves itself, and Pages their names without the extension.
	Dir   string
	Pages []string
}

// LegalPath is where the pages of Support.Dir are.
const LegalPath = "/legal/"

// legalPages lists the Markdown files of the directory: the terms, the privacy policy, then the others by name. A file such as terms.ja.md is the translation of one.
func legalPages(dir string) ([]string, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.md"))
	if err != nil {
		return nil, err
	}
	pages := []string{"terms", "privacy"}
	for _, file := range files {
		name := strings.TrimSuffix(filepath.Base(file), ".md")
		if page, lang, ok := strings.Cut(name, "."); ok {
			if !slices.Contains(i18n.All, i18n.Lang(lang)) || lang == string(i18n.English) {
				return nil, fmt.Errorf("LABIC_LEGAL_DIR has %s.md, and %q is no language of the pages", name, lang)
			}
			name = page
		}
		if !slices.Contains(pages, name) {
			pages = append(pages, name)
		}
	}
	for _, name := range pages {
		if _, err := os.Stat(filepath.Join(dir, name+".md")); err != nil {
			return nil, fmt.Errorf("LABIC_LEGAL_DIR needs %s.md: %w", name, err)
		}
	}
	return pages, nil
}

func (s Support) complete() bool { return s.Email != "" && s.TermsURL != "" && s.PrivacyURL != "" }

func loadSupport(getenv func(string) string, baseURL string) (Support, error) {
	s := Support{Email: getenv("LABIC_SUPPORT_EMAIL"), TermsURL: getenv("LABIC_TERMS_URL"), PrivacyURL: getenv("LABIC_PRIVACY_URL"), Dir: getenv("LABIC_LEGAL_DIR")}
	if s.Dir != "" {
		if s.TermsURL != "" || s.PrivacyURL != "" {
			return Support{}, fmt.Errorf("LABIC_LEGAL_DIR replaces LABIC_TERMS_URL and LABIC_PRIVACY_URL")
		}
		pages, err := legalPages(s.Dir)
		if err != nil {
			return Support{}, err
		}
		s.Pages, s.TermsURL, s.PrivacyURL = pages, baseURL+LegalPath+"terms", baseURL+LegalPath+"privacy"
	}
	if s.Email != "" {
		// Only the address itself fits into a mailto link.
		if address, err := mail.ParseAddress(s.Email); err != nil || address.Address != s.Email {
			return Support{}, fmt.Errorf("LABIC_SUPPORT_EMAIL must be an email address")
		}
	}
	for name, value := range map[string]string{"LABIC_TERMS_URL": s.TermsURL, "LABIC_PRIVACY_URL": s.PrivacyURL} {
		if parsed, err := url.Parse(value); value != "" && (err != nil || parsed.Scheme != "https" || parsed.Host == "") {
			return Support{}, fmt.Errorf("%s must be an https URL", name)
		}
	}
	return s, nil
}
