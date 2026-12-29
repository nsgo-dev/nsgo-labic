package server

import (
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/internal/config"
)

func TestClientIP(t *testing.T) {
	h := newHarness(t, func(cfg *config.Config, _ *fakeGitHub) {
		cfg.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("10.42.0.0/16"), netip.MustParsePrefix("fd00::/8")}
	})
	for _, tc := range []struct {
		name, peer string
		forwarded  []string
		want       string
	}{
		{"direct", "203.0.113.9:4711", nil, "203.0.113.9"},
		{"forged by an untrusted peer", "203.0.113.9:4711", []string{"198.51.100.1"}, "203.0.113.9"},
		{"through a proxy", "10.42.0.7:4711", []string{"203.0.113.9"}, "203.0.113.9"},
		{"through two proxies", "10.42.0.7:4711", []string{"203.0.113.9, 10.42.1.1"}, "203.0.113.9"},
		{"forged before a proxy", "10.42.0.7:4711", []string{"198.51.100.1, 203.0.113.9"}, "203.0.113.9"},
		{"forged in a header of its own", "10.42.0.7:4711", []string{"198.51.100.1", "203.0.113.9"}, "203.0.113.9"},
		{"no header from a proxy", "10.42.0.7:4711", nil, "10.42.0.7"},
		{"not an address", "10.42.0.7:4711", []string{"203.0.113.9, unknown"}, "10.42.0.7"},
		{"IPv6", "[fd00::7]:4711", []string{"2001:db8::1"}, "2001:db8::1"},
		{"IPv4 in IPv6", "[::ffff:10.42.0.7]:4711", []string{"::ffff:203.0.113.9"}, "203.0.113.9"},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = tc.peer
		for _, value := range tc.forwarded {
			r.Header.Add("X-Forwarded-For", value)
		}
		if got := h.app.clientIP(r); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestStrictTransportSecurity(t *testing.T) {
	for base, want := range map[string]string{"http://example.test": "", "https://example.test": "max-age=31536000"} {
		h := newHarness(t, func(cfg *config.Config, _ *fakeGitHub) { cfg.BaseURL = base })
		resp, _ := h.get(t, "/login")
		if got := resp.Header.Get("Strict-Transport-Security"); got != want {
			t.Errorf("%s: %q", base, got)
		}
	}
}
