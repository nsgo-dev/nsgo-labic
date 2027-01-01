// Package push sends messages to phones: through Apple's push service to iOS, and as Web Push to Android.
package push

import (
	"context"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/SherClockHolmes/webpush-go"
	"github.com/sideshow/apns2"
	"github.com/sideshow/apns2/payload"
	"github.com/sideshow/apns2/token"
)

const (
	IOS     = "ios"
	Android = "android"

	// Sandbox is the environment of Apple's service for apps signed for development, and Production the one for all others.
	Sandbox    = "sandbox"
	Production = "production"

	// keepFor is how long a push service keeps a message for a phone that it cannot reach.
	keepFor = 24 * time.Hour
	// recordSize is what each message of Web Push is padded to. A push service takes up to 4096 bytes.
	recordSize = 2048
)

var (
	// ErrGone means that the device takes no more messages, such as after the app was removed.
	ErrGone = errors.New("the device takes no more messages")
	// ErrRefused means that another try of the same message is useless.
	ErrRefused = errors.New("the push service refused the message")
)

// Device is where a message goes.
type Device struct {
	Platform string
	// Environment is Sandbox or Production for iOS, and unused for Android.
	Environment string
	// Token is a device token of Apple's service, or a Web Push subscription as JSON.
	Token string
}

// Message is what the phone shows. The Android app gets it as JSON.
type Message struct {
	// ID names what the message is about, up to 64 bytes. A newer message with it takes the place of the older one, and the app hears it when the person presses the message.
	ID    string `json:"id"`
	Title string `json:"title"`
	Body  string `json:"body"`
}

// Options are the keys of the push services. Each service is optional.
type Options struct {
	APNs APNs
	// WebPushKey is the P-256 private key in base64url whose public half the Android app registers with.
	WebPushKey string
	// Contact is an https address where a push service can reach the operator.
	Contact string
}

// APNs is a key of an Apple developer account for Apple's push service.
type APNs struct {
	// Key is the text of the .p8 file.
	Key    string
	KeyID  string
	TeamID string
	// Topic is the bundle ID of the app.
	Topic string
}

// Sender sends messages. Its methods are safe for concurrent use.
type Sender struct {
	apns    map[string]*apns2.Client
	topic   string
	webPush *webpush.Options
}

func New(o Options) (*Sender, error) {
	s := &Sender{topic: o.APNs.Topic}
	if o.APNs != (APNs{}) {
		key, err := token.AuthKeyFromBytes([]byte(o.APNs.Key))
		if err != nil {
			return nil, fmt.Errorf("the key for Apple's push service: %w", err)
		}
		signed := &token.Token{AuthKey: key, KeyID: o.APNs.KeyID, TeamID: o.APNs.TeamID}
		s.apns = map[string]*apns2.Client{Sandbox: apns2.NewTokenClient(signed).Development(), Production: apns2.NewTokenClient(signed).Production()}
	}
	if o.WebPushKey != "" {
		public, err := webPushPublicKey(o.WebPushKey)
		if err != nil {
			return nil, err
		}
		s.webPush = &webpush.Options{
			HTTPClient: publicClient(), RecordSize: recordSize, Subscriber: o.Contact, TTL: int(keepFor.Seconds()), Urgency: webpush.UrgencyHigh,
			VAPIDPublicKey: public, VAPIDPrivateKey: o.WebPushKey,
		}
	}
	return s, nil
}

func webPushPublicKey(private string) (string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(private)
	if err != nil {
		return "", errors.New("the key for Web Push must be in base64url without padding")
	}
	key, err := ecdh.P256().NewPrivateKey(raw)
	if err != nil {
		return "", fmt.Errorf("the key for Web Push: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()), nil
}

// Platforms are those that s has a key for.
func (s *Sender) Platforms() []string {
	out := []string{}
	if s.apns != nil {
		out = append(out, IOS)
	}
	if s.webPush != nil {
		out = append(out, Android)
	}
	return out
}

// Check reports whether d can be a device at all.
func (d Device) Check() error {
	switch d.Platform {
	case IOS:
		if raw, err := hex.DecodeString(d.Token); err != nil || len(raw) == 0 || len(raw) > 128 {
			return errors.New("not a device token")
		}
		if d.Environment != Sandbox && d.Environment != Production {
			return errors.New("the environment is sandbox or production")
		}
		return nil
	case Android:
		_, err := d.subscription()
		return err
	}
	return errors.New("the platform is ios or android")
}

func (d Device) subscription() (*webpush.Subscription, error) {
	var s webpush.Subscription
	if err := json.Unmarshal([]byte(d.Token), &s); err != nil {
		return nil, errors.New("not a Web Push subscription")
	}
	u, err := url.Parse(s.Endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Port() != "" && u.Port() != "443" {
		return nil, errors.New("the endpoint of a Web Push subscription is an https address on port 443")
	}
	public, err := base64.RawURLEncoding.DecodeString(s.Keys.P256dh)
	if err != nil {
		return nil, errors.New("the key of a Web Push subscription is in base64url without padding")
	}
	if _, err := ecdh.P256().NewPublicKey(public); err != nil {
		return nil, errors.New("the key of a Web Push subscription is a point of P-256")
	}
	if auth, err := base64.RawURLEncoding.DecodeString(s.Keys.Auth); err != nil || len(auth) != 16 {
		return nil, errors.New("the secret of a Web Push subscription has 16 bytes")
	}
	return &s, nil
}

// Send hands m to the push service of d. An error other than ErrGone and ErrRefused can pass.
func (s *Sender) Send(ctx context.Context, d Device, m Message) error {
	if err := d.Check(); err != nil {
		return fmt.Errorf("%w: %w", ErrGone, err)
	}
	switch {
	case d.Platform == IOS && s.apns != nil:
		return s.sendAPNs(ctx, d, m)
	case d.Platform == Android && s.webPush != nil:
		return s.sendWebPush(ctx, d, m)
	}
	return fmt.Errorf("%w: no key for %s", ErrRefused, d.Platform)
}

func (s *Sender) sendAPNs(ctx context.Context, d Device, m Message) error {
	answer, err := s.apns[d.Environment].PushWithContext(ctx, &apns2.Notification{
		DeviceToken: d.Token, Topic: s.topic, CollapseID: m.ID, PushType: apns2.PushTypeAlert, Priority: apns2.PriorityHigh, Expiration: time.Now().Add(keepFor),
		Payload: payload.NewPayload().AlertTitle(m.Title).AlertBody(m.Body).Sound("default"),
	})
	if err != nil {
		return fmt.Errorf("apple's push service: %w", err)
	}
	if answer.Sent() {
		return nil
	}
	switch answer.Reason {
	case apns2.ReasonBadDeviceToken, apns2.ReasonUnregistered, apns2.ReasonDeviceTokenNotForTopic:
		return fmt.Errorf("%w: %s", ErrGone, answer.Reason)
	}
	return refusal("apple's push service", answer.StatusCode, answer.Reason)
}

func (s *Sender) sendWebPush(ctx context.Context, d Device, m Message) error {
	to, err := d.subscription()
	if err != nil {
		return err
	}
	text, err := json.Marshal(m)
	if err != nil {
		return err
	}
	answer, err := webpush.SendNotificationWithContext(ctx, text, to, s.webPush)
	if errors.Is(err, errNotPublic) {
		return fmt.Errorf("%w: %w", ErrGone, err)
	}
	if err != nil {
		// The address in the error lets anyone write to the phone, so it stays out of the logs.
		if failed, ok := errors.AsType[*url.Error](err); ok {
			err = failed.Err
		}
		return fmt.Errorf("web push: %w", err)
	}
	defer answer.Body.Close()
	switch answer.StatusCode {
	case http.StatusOK, http.StatusCreated, http.StatusAccepted, http.StatusNoContent:
		return nil
	case http.StatusNotFound, http.StatusGone:
		return fmt.Errorf("%w: status %d", ErrGone, answer.StatusCode)
	}
	return refusal("web push", answer.StatusCode, "")
}

// refusal tells an answer that stays the same from one that can pass. A key that the service does not accept can, as an operator replaces it.
func refusal(service string, status int, reason string) error {
	err := fmt.Errorf("%s answered %s", service, strings.TrimSpace(fmt.Sprint(status, " ", reason)))
	switch {
	case status == http.StatusUnauthorized, status == http.StatusForbidden, status == http.StatusRequestTimeout, status == http.StatusTooManyRequests, status >= 500:
		return err
	}
	return fmt.Errorf("%w: %w", ErrRefused, err)
}

var errNotPublic = errors.New("the address is not on the public internet")

// notPublic are networks that netip does not tell from the public internet.
var notPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("240.0.0.0/4"),
	// These carry an IPv4 address inside.
	netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("64:ff9b:1::/48"), netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("2001::/32"),
}

func isPublic(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	for _, network := range notPublic {
		if network.Contains(ip) {
			return false
		}
	}
	return true
}

// publicClient reaches only the public internet, because people choose the address of their push service. It looks at the address after the name was resolved, and follows no redirect.
func publicClient() *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		at, err := netip.ParseAddrPort(address)
		if err != nil || !isPublic(at.Addr()) {
			return errNotPublic
		}
		return nil
	}}
	return &http.Client{
		Timeout:       20 * time.Second,
		Transport:     &http.Transport{DialContext: dialer.DialContext, ForceAttemptHTTP2: true, TLSHandshakeTimeout: 10 * time.Second, MaxResponseHeaderBytes: 64 << 10, IdleConnTimeout: 90 * time.Second},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
