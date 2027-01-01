package cloudapi

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"math"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

const (
	// AuthorizePath is the page that asks a signed-in person to let a client in.
	AuthorizePath = "/oauth/authorize"
	// PairPath is the page behind a pairing address, for people who open it in a browser.
	PairPath = "/pair"

	// ClientApp and ClientCLI are the clients the server knows.
	ClientApp = "app"
	ClientCLI = "cli"

	// AppRedirect is where the server sends the app's authorization code.
	AppRedirect = "dev.nsgo.cloud:/auth"
)

// loopbackRedirect is where it sends that of a command line tool, which waits on a port of its own choice.
var loopbackRedirect = regexp.MustCompile(`^http://127\.0\.0\.1:([1-9][0-9]{0,4})$`)

// ValidRedirect reports whether a client may get its authorization code at an address. Nothing about the address may differ, a slash at the end included.
func ValidRedirect(client, address string) bool {
	switch client {
	case ClientApp:
		return address == AppRedirect
	case ClientCLI:
		match := loopbackRedirect.FindStringSubmatch(address)
		if match == nil {
			return false
		}
		port, err := strconv.Atoi(match[1])
		return err == nil && port <= math.MaxUint16
	}
	return false
}

var (
	// ErrServerAddress reports an address that is not that of a server.
	ErrServerAddress = errors.New("cloudapi: not a server address")
	// ErrPlainHTTP reports an address whose connection would not be encrypted.
	ErrPlainHTTP = errors.New("cloudapi: the server needs https")
	// ErrAccessDenied reports that the person or the server refused to let the client in.
	ErrAccessDenied = errors.New("cloudapi: access denied")
	// ErrCallback reports a callback that does not answer this sign-in.
	ErrCallback = errors.New("cloudapi: the callback does not belong to this sign-in")
)

// ParseServer returns the address of a server without a path, such as "https://cloud.nsgo.dev". An address without a scheme gets https. Plain http is refused unless plainLocal allows it, and then only for private addresses.
func ParseServer(address string, plainLocal bool) (string, error) {
	address = strings.TrimSpace(address)
	if !strings.Contains(address, "://") {
		address = "https://" + address
	}
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" || u.User != nil || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", ErrServerAddress
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !plainLocal || !PrivateServer(address) {
			return "", ErrPlainHTTP
		}
	default:
		return "", ErrServerAddress
	}
	return u.Scheme + "://" + strings.ToLower(u.Host), nil
}

// PrivateServer reports whether address names a machine on this device or its local network.
func PrivateServer(address string) bool {
	u, err := url.Parse(address)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
	}
	return host == "localhost" || strings.HasSuffix(host, ".local")
}

// Authorization is one sign-in through the browser. Keep it until the callback arrives.
type Authorization struct {
	Client   string
	Scopes   []Scope
	Device   string
	state    string
	verifier string
	redirect string
}

// NewAuthorization starts a sign-in with a new state and PKCE verifier. device names the token in the user's list of devices.
func NewAuthorization(client, device string, scopes []Scope) *Authorization {
	return &Authorization{Client: client, Device: device, Scopes: scopes, state: randomText(), verifier: randomText()}
}

// URL returns the page to open on the server. The code comes back to redirect.
func (a *Authorization) URL(server, redirect string) string {
	a.redirect = redirect
	scopes := make([]string, len(a.Scopes))
	for i, scope := range a.Scopes {
		scopes[i] = string(scope)
	}
	return server + AuthorizePath + "?" + url.Values{
		"response_type": {"code"}, "client_id": {a.Client}, "redirect_uri": {redirect}, "scope": {strings.Join(scopes, " ")},
		"state": {a.state}, "code_challenge": {Challenge(a.verifier)}, "code_challenge_method": {"S256"}, "device": {a.Device},
	}.Encode()
}

// Exchange reads the callback and returns what Client.ExchangeCode needs.
func (a *Authorization) Exchange(callback string) (TokenRequest, error) {
	u, err := url.Parse(callback)
	if err != nil {
		return TokenRequest{}, ErrCallback
	}
	q := u.Query()
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(a.state)) != 1 {
		return TokenRequest{}, ErrCallback
	}
	if q.Get("error") != "" {
		return TokenRequest{}, ErrAccessDenied
	}
	if q.Get("code") == "" {
		return TokenRequest{}, ErrCallback
	}
	return TokenRequest{Code: q.Get("code"), Verifier: a.verifier, Client: a.Client, RedirectURI: a.redirect}, nil
}

// Challenge returns the S256 challenge of a PKCE verifier.
func Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// PairingURL is a pairing code together with its server. The code follows a "#", so a browser that opens the address does not send it.
func PairingURL(server, code string) string {
	return server + PairPath + "#" + url.Values{"code": {code}}.Encode()
}

// ParsePairingURL reads the server and the code from a pairing address. plainLocal is as for ParseServer.
func ParsePairingURL(text string, plainLocal bool) (server, code string, err error) {
	u, err := url.Parse(strings.TrimSpace(text))
	if err != nil || u.Host == "" || u.Path != PairPath || u.RawQuery != "" {
		return "", "", ErrServerAddress
	}
	values, err := url.ParseQuery(u.EscapedFragment())
	if err != nil || values.Get("code") == "" {
		return "", "", ErrServerAddress
	}
	u.Path, u.Fragment, u.RawFragment = "", "", ""
	server, err = ParseServer(u.String(), plainLocal)
	return server, values.Get("code"), err
}

// BuildURL is the address of a build's page.
func BuildURL(server, build string) string { return server + "/builds/" + build }

// ParseBuildURL reads the server and the build from the address of a build's page. Pages below and beside it, such as /builds/new, are not one. plainLocal is as for ParseServer.
func ParseBuildURL(text string, plainLocal bool) (server, build string, err error) {
	u, err := url.Parse(strings.TrimSpace(text))
	if err != nil || u.Host == "" {
		return "", "", ErrServerAddress
	}
	match := buildPage.FindStringSubmatch(u.Path)
	if match == nil || match[1] == "new" {
		return "", "", ErrServerAddress
	}
	u.Path, u.RawPath, u.RawQuery, u.Fragment, u.RawFragment = "", "", "", "", ""
	server, err = ParseServer(u.String(), plainLocal)
	return server, match[1], err
}

var buildPage = regexp.MustCompile(`^/builds/([A-Za-z0-9]+)$`)

// NewIdempotencyKey returns a key for one change. Keep it for every repeat of the same change.
func NewIdempotencyKey() string { return randomText() }

func randomText() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // It never fails.
	return base64.RawURLEncoding.EncodeToString(b)
}
