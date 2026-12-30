// Package mail sends plain text messages over SMTP.
package mail

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	netmail "net/mail"
	"strconv"
	"strings"
	"time"

	gomail "github.com/wneessen/go-mail"
)

// ErrRefused reports that the mail server will not take the message, also not later.
var ErrRefused = errors.New("mail: the server refused the message")

const timeout = 15 * time.Second

type Options struct {
	// Address is host:port of the server. Port 465 begins with TLS, and any other one must offer STARTTLS.
	Address  string
	Username string
	Password string
	// From is the sender, with or without a name.
	From string
	// Roots replaces the certificate authorities of the system.
	Roots *x509.CertPool
}

type Message struct {
	// ID is the same for each try to send one message, so mail programs can tell a repeated one.
	ID      string
	To      string
	Subject string
	Body    string
}

type SMTP struct {
	host     string
	from     *netmail.Address
	settings []gomail.Option
}

func New(o Options) (*SMTP, error) {
	host, port, err := net.SplitHostPort(o.Address)
	if err != nil {
		return nil, fmt.Errorf("mail server: %w", err)
	}
	number, err := strconv.Atoi(port)
	if err != nil {
		return nil, fmt.Errorf("mail server: port %q is not a number", port)
	}
	from, err := netmail.ParseAddress(o.From)
	if err != nil {
		return nil, fmt.Errorf("mail sender: %w", err)
	}
	_, domain, _ := strings.Cut(from.Address, "@")
	s := &SMTP{host: host, from: from, settings: []gomail.Option{
		gomail.WithPort(number), gomail.WithTimeout(timeout), gomail.WithHELO(domain), gomail.WithTLSPolicy(gomail.TLSMandatory),
		gomail.WithTLSConfig(&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, RootCAs: o.Roots}),
		gomail.WithSMTPAuth(gomail.SMTPAuthAutoDiscover), gomail.WithUsername(o.Username), gomail.WithPassword(o.Password),
	}}
	if number == 465 {
		s.settings = append(s.settings, gomail.WithSSL())
	}
	_, err = gomail.NewClient(host, s.settings...)
	return s, err
}

// connect signs in to the server.
func (s *SMTP) connect(ctx context.Context) (*gomail.Client, error) {
	client, err := gomail.NewClient(s.host, s.settings...)
	if err != nil {
		return nil, err
	}
	if err := client.DialWithContext(ctx); err != nil {
		return nil, fmt.Errorf("connect to the mail server: %w", err)
	}
	return client, nil
}

// Check connects and signs in without sending anything.
func (s *SMTP) Check(ctx context.Context) error {
	client, err := s.connect(ctx)
	if err != nil {
		return err
	}
	return client.Close()
}

// Send returns ErrRefused when another try is useless. Its errors do not name the recipient.
func (s *SMTP) Send(ctx context.Context, m Message) error {
	msg := gomail.NewMsg(gomail.WithNoDefaultUserAgent())
	msg.FromMailAddress(s.from)
	if err := msg.To(m.To); err != nil {
		return fmt.Errorf("%w: the address is not valid", ErrRefused)
	}
	_, domain, _ := strings.Cut(s.from.Address, "@")
	msg.SetMessageIDWithValue(m.ID + "@" + domain)
	msg.SetDate()
	msg.Subject(m.Subject)
	// Programs that answer mail by themselves leave these alone.
	msg.SetGenHeader("Auto-Submitted", "auto-generated")
	msg.SetBodyString(gomail.TypeTextPlain, m.Body)
	client, err := s.connect(ctx)
	if err != nil {
		return err
	}
	err = client.Send(msg)
	// The server has the message or not by now, so a failed goodbye changes nothing.
	client.Close()
	var failed *gomail.SendError
	if !errors.As(err, &failed) {
		return err
	}
	answer := fmt.Sprintf("%s (%d %s)", failed.Reason, failed.ErrorCode(), failed.EnhancedStatusCode())
	if failed.ErrorCode() >= 500 {
		return fmt.Errorf("%w: %s", ErrRefused, answer)
	}
	return errors.New("mail: " + answer)
}
