package mail

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"mime/quotedprintable"
	"net"
	"net/http/httptest"
	netmail "net/mail"
	"net/textproto"
	"strings"
	"testing"
	"time"
)

// server is a mail server for one test. It takes messages only over TLS and after a sign-in.
type server struct {
	address string
	roots   *x509.CertPool
	// recipient is the answer to the address of a message, and plain turns STARTTLS off.
	recipient string
	plain     bool
	messages  chan string
}

func newServer(t *testing.T) *server {
	t.Helper()
	certificates := httptest.NewTLSServer(nil)
	defer certificates.Close()
	s := &server{roots: x509.NewCertPool(), recipient: "250 ok", messages: make(chan string, 4)}
	s.roots.AddCert(certificates.Certificate())
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	s.address = listener.Addr().String()
	settings := &tls.Config{Certificates: certificates.TLS.Certificates}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go s.serve(conn, settings)
		}
	}()
	return s
}

func (s *server) serve(conn net.Conn, settings *tls.Config) {
	defer func() { conn.Close() }()
	text, secure, signedIn := textproto.NewConn(conn), false, false
	text.PrintfLine("220 mail.test")
	for {
		line, err := text.ReadLine()
		if err != nil {
			return
		}
		command, _, _ := strings.Cut(strings.ToUpper(line), " ")
		switch {
		case command == "EHLO" && secure:
			text.PrintfLine("250-mail.test\r\n250 AUTH PLAIN")
		case command == "EHLO" && s.plain:
			text.PrintfLine("250-mail.test\r\n250 AUTH PLAIN")
		case command == "EHLO":
			text.PrintfLine("250-mail.test\r\n250 STARTTLS")
		case command == "STARTTLS":
			text.PrintfLine("220 go")
			conn = tls.Server(conn, settings)
			text, secure = textproto.NewConn(conn), true
		case command == "AUTH":
			// "\0user\0pass" in base64.
			signedIn = secure && strings.HasSuffix(line, " AHVzZXIAcGFzcw==")
			if signedIn {
				text.PrintfLine("235 ok")
			} else {
				text.PrintfLine("535 no")
			}
		case command == "QUIT":
			text.PrintfLine("221 bye")
			return
		case !signedIn && command != "NOOP" && command != "RSET":
			text.PrintfLine("530 sign in")
		case command == "RCPT":
			text.PrintfLine("%s", s.recipient)
		case command == "DATA":
			text.PrintfLine("354 go")
			body, err := io.ReadAll(text.DotReader())
			if err != nil {
				return
			}
			s.messages <- string(body)
			text.PrintfLine("250 ok")
		default:
			text.PrintfLine("250 ok")
		}
	}
}

func (s *server) client(t *testing.T, password string) *SMTP {
	t.Helper()
	client, err := New(Options{Address: s.address, Username: "user", Password: password, From: "NSGo Cloud <cloud@example.com>", Roots: s.roots})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func deadline(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestSend(t *testing.T) {
	s, ctx := newServer(t), deadline(t)
	client := s.client(t, "pass")
	if err := client.Check(ctx); err != nil {
		t.Fatal(err)
	}
	body := "Build of acme/one – größer\n\nhttp://example.test/builds/1\n.\nBcc: all@example.com\n"
	err := client.Send(ctx, Message{ID: "notification-1-2", To: "alice@example.com", Subject: "Build 1 failed: acme/ö\r\nBcc: all@example.com", Body: body})
	if err != nil {
		t.Fatal(err)
	}
	raw := <-s.messages
	m, err := netmail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("%v\n%s", err, raw)
	}
	for name, want := range map[string]string{
		"From": `"NSGo Cloud" <cloud@example.com>`, "To": "<alice@example.com>", "Message-Id": "<notification-1-2@example.com>", "Auto-Submitted": "auto-generated", "Bcc": "",
	} {
		if got := m.Header.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	got, err := io.ReadAll(quotedprintable.NewReader(m.Body))
	if err != nil || strings.TrimSpace(strings.ReplaceAll(string(got), "\r\n", "\n")) != strings.TrimSpace(body) {
		t.Fatalf("body = %q, %v", got, err)
	}
}

func TestSendFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		password, recipient, to string
		plain, refused          bool
	}{
		"bad address":         {password: "pass", to: "alice", refused: true},
		"no mailbox":          {password: "pass", recipient: "550 5.1.1 alice@example.com is unknown", refused: true},
		"mailbox is full":     {password: "pass", recipient: "452 4.2.2 alice@example.com is full"},
		"wrong password":      {password: "other"},
		"server without TLS":  {password: "pass", plain: true},
		"unknown certificate": {password: "pass"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newServer(t)
			s.plain = tc.plain
			if tc.recipient != "" {
				s.recipient = tc.recipient
			}
			if name == "unknown certificate" {
				s.roots = x509.NewCertPool()
			}
			if tc.to == "" {
				tc.to = "alice@example.com"
			}
			err := s.client(t, tc.password).Send(deadline(t), Message{ID: "1", To: tc.to, Subject: "s", Body: "b"})
			if err == nil || errors.Is(err, ErrRefused) != tc.refused || strings.Contains(err.Error(), "alice") || strings.Contains(err.Error(), "other") {
				t.Fatalf("error = %v", err)
			}
			if len(s.messages) != 0 {
				t.Fatal("the server took a message")
			}
		})
	}
}

func TestNewChecksItsOptions(t *testing.T) {
	for _, o := range []Options{
		{Address: "smtp.example.com", From: "a@example.com"},
		{Address: "smtp.example.com:smtp", From: "a@example.com"},
		{Address: "smtp.example.com:587", From: "a"},
	} {
		if _, err := New(o); err == nil {
			t.Errorf("%+v is accepted", o)
		}
	}
}
