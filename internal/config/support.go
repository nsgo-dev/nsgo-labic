package config

import (
	"fmt"
	"net/mail"
	"net/url"
)

// Support holds where the operator answers and what applies to customers. Parts that are not set are not shown.
type Support struct {
	Email      string
	TermsURL   string
	PrivacyURL string
}

func (s Support) complete() bool { return s.Email != "" && s.TermsURL != "" && s.PrivacyURL != "" }

func loadSupport(getenv func(string) string) (Support, error) {
	s := Support{Email: getenv("LABIC_SUPPORT_EMAIL"), TermsURL: getenv("LABIC_TERMS_URL"), PrivacyURL: getenv("LABIC_PRIVACY_URL")}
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
