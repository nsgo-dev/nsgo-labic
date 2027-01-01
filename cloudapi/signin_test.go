package cloudapi

import (
	"errors"
	"net/url"
	"testing"
)

func TestParseServer(t *testing.T) {
	for _, c := range []struct {
		address string
		local   bool
		want    string
		err     error
	}{
		{" cloud.nsgo.dev ", false, "https://cloud.nsgo.dev", nil},
		{"https://Cloud.nsgo.dev/", false, "https://cloud.nsgo.dev", nil},
		{"builds.acme.example:8443", false, "https://builds.acme.example:8443", nil},
		{"http://192.168.1.5:8080", true, "http://192.168.1.5:8080", nil},
		{"http://localhost:8080", true, "http://localhost:8080", nil},
		{"http://[::1]:8080", true, "http://[::1]:8080", nil},
		{"http://mac.local", true, "http://mac.local", nil},
		{"http://192.168.1.5:8080", false, "", ErrPlainHTTP},
		{"http://cloud.nsgo.dev", true, "", ErrPlainHTTP},
		{"http://localhost.evil.example", true, "", ErrPlainHTTP},
		{"", false, "", ErrServerAddress},
		{"ftp://cloud.nsgo.dev", false, "", ErrServerAddress},
		{"https://user:pass@cloud.nsgo.dev", false, "", ErrServerAddress},
		{"https://cloud.nsgo.dev/path", false, "", ErrServerAddress},
		{"https://cloud.nsgo.dev?x=1", false, "", ErrServerAddress},
	} {
		if got, err := ParseServer(c.address, c.local); got != c.want || !errors.Is(err, c.err) {
			t.Errorf("ParseServer(%q, %v) = %q, %v; want %q, %v", c.address, c.local, got, err, c.want, c.err)
		}
	}
}

func TestValidRedirect(t *testing.T) {
	for _, c := range []struct {
		client, address string
		want            bool
	}{
		{ClientApp, AppRedirect, true},
		{ClientApp, AppRedirect + "/", false},
		{ClientApp, "DEV.nsgo.cloud:/auth", false},
		{ClientApp, "http://127.0.0.1:4711", false},
		{ClientCLI, "http://127.0.0.1:4711", true},
		{ClientCLI, "http://127.0.0.1:65535", true},
		{ClientCLI, "http://127.0.0.1:65536", false},
		{ClientCLI, "http://127.0.0.1:0", false},
		{ClientCLI, "http://127.0.0.1", false},
		{ClientCLI, "http://127.0.0.1:4711/", false},
		{ClientCLI, "http://127.0.0.1:4711\n", false},
		{ClientCLI, "http://127.0.0.1:4711@evil.example", false},
		{ClientCLI, "http://127.0.0.1.evil.example:4711", false},
		{ClientCLI, "http://localhost:4711", false},
		{ClientCLI, "https://127.0.0.1:4711", false},
		{ClientCLI, AppRedirect, false},
		{"other", AppRedirect, false},
		{"", "", false},
	} {
		if got := ValidRedirect(c.client, c.address); got != c.want {
			t.Errorf("ValidRedirect(%q, %q) = %v", c.client, c.address, got)
		}
	}
}

func TestChallenge(t *testing.T) {
	// The example of RFC 7636, appendix B.
	if got := Challenge("dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"); got != "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM" {
		t.Error(got)
	}
}

func TestAuthorizationCallback(t *testing.T) {
	a, other := NewAuthorization(ClientApp, "Phone", AppScopes), NewAuthorization(ClientApp, "Phone", AppScopes)
	page, err := url.Parse(a.URL("https://cloud.nsgo.dev", AppRedirect))
	if err != nil {
		t.Fatal(err)
	}
	q := page.Query()
	if q.Get("client_id") != "app" || q.Get("scope") != "read build approve manage account" || q.Get("device") != "Phone" ||
		q.Get("code_challenge") != Challenge(a.verifier) || q.Has("code_verifier") || q.Get("state") == other.state || a.verifier == other.verifier {
		t.Errorf("authorization page: %v", q)
	}
	state := url.QueryEscape(a.state)
	if r, err := a.Exchange(AppRedirect + "?code=c&state=" + state); err != nil || r != (TokenRequest{Code: "c", Verifier: a.verifier, Client: ClientApp, RedirectURI: AppRedirect}) {
		t.Errorf("callback: %v", err)
	}
	for callback, want := range map[string]error{
		AppRedirect + "?code=c&state=other":                     ErrCallback,
		AppRedirect + "?code=c":                                 ErrCallback,
		AppRedirect + "?state=" + state:                         ErrCallback,
		AppRedirect + "?error=access_denied&state=" + state:     ErrAccessDenied,
		AppRedirect + "?error=access_denied&state=anotherstate": ErrCallback,
		"%": ErrCallback,
	} {
		if _, err := a.Exchange(callback); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", callback, err, want)
		}
	}
}

func TestParsePairingURL(t *testing.T) {
	server, code, err := ParsePairingURL(PairingURL("https://cloud.nsgo.dev", "A&B=1"), false)
	if err != nil || server != "https://cloud.nsgo.dev" || code != "A&B=1" {
		t.Errorf("%q %q %v", server, code, err)
	}
	for text, want := range map[string]error{
		"https://example.com":                    ErrServerAddress,
		"https://cloud.nsgo.dev/pair":            ErrServerAddress,
		"https://cloud.nsgo.dev/pair?code=x":     ErrServerAddress,
		"WIFI:S:home;T:WPA;P:secret;;":           ErrServerAddress,
		"dev.nsgo.cloud:/pair#code=x":            ErrServerAddress,
		"http://cloud.nsgo.dev/pair#code=x":      ErrPlainHTTP,
		"https://a:b@cloud.nsgo.dev/pair#code=x": ErrServerAddress,
	} {
		if _, _, err := ParsePairingURL(text, false); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", text, err, want)
		}
	}
}

func TestParseBuildURL(t *testing.T) {
	for _, text := range []string{BuildURL("https://cloud.nsgo.dev", "42"), "https://CLOUD.nsgo.dev/builds/42?from=mail#log"} {
		if server, build, err := ParseBuildURL(text, false); err != nil || server != "https://cloud.nsgo.dev" || build != "42" {
			t.Errorf("%s: %q %q %v", text, server, build, err)
		}
	}
	for text, want := range map[string]error{
		"https://cloud.nsgo.dev/builds":               ErrServerAddress,
		"https://cloud.nsgo.dev/builds/new":           ErrServerAddress,
		"https://cloud.nsgo.dev/builds/42/packages/7": ErrServerAddress,
		"https://cloud.nsgo.dev/builds/..%2Faccount":  ErrServerAddress,
		"https://cloud.nsgo.dev/pair#code=x":          ErrServerAddress,
		"http://cloud.nsgo.dev/builds/42":             ErrPlainHTTP,
		"https://a:b@cloud.nsgo.dev/builds/42":        ErrServerAddress,
		"dev.nsgo.cloud:/builds/42":                   ErrServerAddress,
	} {
		if _, _, err := ParseBuildURL(text, false); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", text, err, want)
		}
	}
}

func TestMetaServes(t *testing.T) {
	m := Meta{MinimumClients: map[string]string{"ios": "1.10.0"}}
	for client, want := range map[string]bool{"ios/1.9.9": false, "ios/1.10.0": true, "ios/1.10.1": true, "ios/2.0": true, "ios": false, "android/0.1.0": true, "": true} {
		if m.Serves(client) != want {
			t.Errorf("%q served: %v", client, !want)
		}
	}
}
