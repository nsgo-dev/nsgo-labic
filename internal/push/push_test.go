package push

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo-labic/cloudapi/webpush"
)

// service stands in for a push service. It keeps the last request and gives the next answer.
type service struct {
	*httptest.Server
	status int
	reason string
	got    *http.Request
	body   []byte
}

func newService(t *testing.T) *service {
	s := &service{status: http.StatusOK}
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.got = r
		s.body, _ = io.ReadAll(r.Body)
		w.WriteHeader(s.status)
		if s.reason != "" {
			_ = json.NewEncoder(w).Encode(map[string]string{"reason": s.reason})
		}
	}))
	s.EnableHTTP2 = true
	s.StartTLS()
	t.Cleanup(s.Close)
	return s
}

func testKeys(t *testing.T) (apple, web string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := webpush.NewKeys()
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), base64.RawURLEncoding.EncodeToString(pair.Private)
}

type answerCase struct {
	status int
	reason string
	want   error
	passes bool
}

func checkAnswers(t *testing.T, s *service, send func() error, cases []answerCase) {
	t.Helper()
	for _, c := range cases {
		s.status, s.reason = c.status, c.reason
		err := send()
		switch {
		case c.passes && (err == nil || errors.Is(err, ErrGone) || errors.Is(err, ErrRefused)):
			t.Errorf("status %d %s: %v, want an error that can pass", c.status, c.reason, err)
		case !c.passes && !errors.Is(err, c.want):
			t.Errorf("status %d %s: %v, want %v", c.status, c.reason, err, c.want)
		}
	}
}

func TestSendToApple(t *testing.T) {
	apple, _ := testKeys(t)
	sender, err := New(Options{APNs: APNs{Key: apple, KeyID: "KEY", TeamID: "TEAM", Topic: "dev.example.app"}})
	if err != nil {
		t.Fatal(err)
	}
	s := newService(t)
	for _, client := range sender.apns {
		client.HTTPClient = s.Client()
	}
	sender.apns[Sandbox].Host = s.URL
	device := Device{Platform: IOS, Environment: Sandbox, Token: "00ab"}
	message := Message{ID: "build:7", Title: "Build 7 failed", Body: "alice/app"}
	send := func() error { return sender.Send(t.Context(), device, message) }
	if err := send(); err != nil {
		t.Fatal(err)
	}
	if h := s.got.Header; s.got.URL.Path != "/3/device/00ab" || h.Get("apns-topic") != "dev.example.app" || h.Get("apns-collapse-id") != "build:7" || h.Get("apns-push-type") != "alert" ||
		!strings.HasPrefix(h.Get("authorization"), "bearer ") || h.Get("apns-expiration") == "" {
		t.Errorf("request %s %v", s.got.URL, h)
	}
	if want := `{"aps":{"alert":{"body":"alice/app","title":"Build 7 failed"},"sound":"default"}}`; string(s.body) != want {
		t.Errorf("payload %s, want %s", s.body, want)
	}
	checkAnswers(t, s, send, []answerCase{
		{status: 410, reason: "Unregistered", want: ErrGone}, {status: 400, reason: "BadDeviceToken", want: ErrGone},
		{status: 400, reason: "BadTopic", want: ErrRefused}, {status: 403, reason: "InvalidProviderToken", passes: true},
		{status: 429, reason: "TooManyRequests", passes: true}, {status: 503, reason: "ServiceUnavailable", passes: true},
	})
	if err := sender.Send(t.Context(), Device{Platform: Android, Token: "x"}, message); !errors.Is(err, ErrGone) {
		t.Errorf("a device that is none: %v", err)
	}
}

func TestSendAsWebPush(t *testing.T) {
	_, web := testKeys(t)
	sender, err := New(Options{WebPushKey: web, Contact: "https://cloud.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	keys, err := webpush.NewKeys()
	if err != nil {
		t.Fatal(err)
	}
	device := func(endpoint string) Device {
		subscription, err := keys.Subscription(endpoint)
		if err != nil {
			t.Fatal(err)
		}
		return Device{Platform: Android, Token: subscription}
	}
	message := Message{ID: "build:7", Title: "Build 7 failed", Body: "alice/app"}

	// The client of the sender does not reach this computer.
	if err := sender.Send(t.Context(), device("https://127.0.0.1/"), message); !errors.Is(err, ErrGone) || !errors.Is(err, errNotPublic) {
		t.Errorf("an address inside: %v", err)
	}
	s := newService(t)
	inside := s.Client()
	base := inside.Transport.(*http.Transport)
	sender.webPush.HTTPClient = doer(func(r *http.Request) (*http.Response, error) {
		r.URL.Host = strings.TrimPrefix(s.URL, "https://")
		return base.RoundTrip(r)
	})
	to := device("https://push.example.com/abc")
	send := func() error { return sender.Send(t.Context(), to, message) }
	s.status = http.StatusCreated
	if err := send(); err != nil {
		t.Fatal(err)
	}
	if h := s.got.Header; s.got.URL.Path != "/abc" || h.Get("TTL") != "86400" || h.Get("Urgency") != "high" || h.Get("Content-Encoding") != "aes128gcm" || !strings.HasPrefix(h.Get("Authorization"), "vapid t=") {
		t.Errorf("request %s %v", s.got.URL, h)
	}
	opened, err := keys.Open(s.body)
	if err != nil {
		t.Fatal(err)
	}
	var got Message
	if err := json.Unmarshal(opened, &got); err != nil || got != message {
		t.Errorf("the phone reads %s, %v", opened, err)
	}
	checkAnswers(t, s, send, []answerCase{
		{status: 404, want: ErrGone}, {status: 410, want: ErrGone}, {status: 413, want: ErrRefused}, {status: 302, want: ErrRefused}, {status: 403, passes: true}, {status: 502, passes: true},
	})
	s.Close()
	if err := send(); err == nil || strings.Contains(err.Error(), "/abc") {
		t.Errorf("no connection: %v", err)
	}
}

type doer func(*http.Request) (*http.Response, error)

func (d doer) Do(r *http.Request) (*http.Response, error) { return d(r) }

func TestKeysOfServices(t *testing.T) {
	apple, web := testKeys(t)
	none, err := New(Options{})
	if err != nil || len(none.Platforms()) != 0 {
		t.Errorf("no keys: %v, %v", none.Platforms(), err)
	}
	both, err := New(Options{APNs: APNs{Key: apple, KeyID: "K", TeamID: "T", Topic: "a"}, WebPushKey: web})
	if err != nil || strings.Join(both.Platforms(), " ") != "ios android" {
		t.Errorf("both keys: %v, %v", both.Platforms(), err)
	}
	if err := none.Send(context.Background(), Device{Platform: IOS, Environment: Sandbox, Token: "00"}, Message{}); !errors.Is(err, ErrRefused) {
		t.Errorf("a platform without a key: %v", err)
	}
	for _, wrong := range []Options{{APNs: APNs{Key: "no key", KeyID: "K"}}, {WebPushKey: "!"}, {WebPushKey: "AAAA"}} {
		if _, err := New(wrong); err == nil {
			t.Errorf("accepted %+v", wrong)
		}
	}
}

func TestDevicesThatAreNone(t *testing.T) {
	keys, err := webpush.NewKeys()
	if err != nil {
		t.Fatal(err)
	}
	good, err := keys.Subscription("https://push.example.com/a")
	if err != nil {
		t.Fatal(err)
	}
	if err := (Device{Platform: Android, Token: good}).Check(); err != nil {
		t.Error(err)
	}
	for _, d := range []Device{
		{Platform: "web", Token: good}, {Platform: IOS, Environment: Sandbox, Token: "xyz"}, {Platform: IOS, Environment: Sandbox}, {Platform: IOS, Environment: "test", Token: "00ab"},
		{Platform: Android, Token: "fcm-token"}, {Platform: Android, Token: `{"endpoint":"https://push.example.com/a"}`},
		{Platform: Android, Token: strings.Replace(good, "https:", "http:", 1)}, {Platform: Android, Token: strings.Replace(good, "example.com", "example.com:8443", 1)},
		{Platform: Android, Token: strings.Replace(good, "push.example", "user@push.example", 1)},
	} {
		if d.Check() == nil {
			t.Errorf("accepted %+v", d)
		}
	}
}

func TestOnlyThePublicInternet(t *testing.T) {
	for address, want := range map[string]bool{
		"142.250.196.106": true, "2404:6800:4004:80a::200a": true,
		"127.0.0.1": false, "10.43.0.1": false, "172.16.0.1": false, "192.168.1.1": false, "169.254.169.254": false, "100.64.0.1": false, "0.0.0.0": false, "224.0.0.1": false, "255.255.255.255": false,
		"::1": false, "fe80::1": false, "fd00::1": false, "::ffff:10.0.0.1": false, "64:ff9b::a00:1": false, "2002:a00:1::": false,
	} {
		if isPublic(netip.MustParseAddr(address)) != want {
			t.Errorf("%s: want %v", address, want)
		}
	}
}
