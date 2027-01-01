package server

import (
	"net/url"
	"strings"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
)

// supportView is how pages lead to the operator. Without settings it shows nothing.
type supportView struct{ config.Support }

func (s *Server) support() supportView { return supportView{s.cfg.Support} }

// Any reports whether a page has something to link to.
func (v supportView) Any() bool {
	return v.Support.Email != "" || v.Support.TermsURL != "" || v.Support.PrivacyURL != ""
}

// Mail returns the address of a message to the operator, or nothing without a support address.
func (v supportView) Mail(subject string) string {
	if v.Email == "" {
		return ""
	}
	link := "mailto:" + url.PathEscape(v.Email)
	if subject != "" {
		// Mail programs do not read a plus sign as a space.
		link += "?subject=" + strings.ReplaceAll(url.QueryEscape(subject), "+", "%20")
	}
	return link
}

// contact is a link to the operator for a refusal. It is empty without a support address.
func (v supportView) contact(label, subject string) pageLink {
	if v.Email == "" {
		return pageLink{}
	}
	return pageLink{URL: v.Mail(subject), Label: label}
}
