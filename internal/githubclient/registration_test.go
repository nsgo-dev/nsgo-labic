package githubclient

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestParsePrivateKey(t *testing.T) {
	key := testKey(t)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	parsed, err := ParsePrivateKey(pemBytes)
	if err != nil || parsed.N.Cmp(key.N) != 0 {
		t.Fatalf("parse = %v %v", parsed, err)
	}
	if _, err := ParsePrivateKey([]byte("not a key")); err == nil {
		t.Fatal("garbage must fail")
	}
}

func TestAppJWTIsSigned(t *testing.T) {
	key := testKey(t)
	client := New(1234, "id", "secret", "labic", "https://api.test", "https://github.test/login/oauth", key, nil)

	token, err := client.appJWT(time.Unix(1_800_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token parts = %d", len(parts))
	}
	header, _ := base64.RawURLEncoding.DecodeString(parts[0])
	if string(header) != `{"alg":"RS256","typ":"JWT"}` {
		t.Fatalf("header = %s", header)
	}
	claims, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var parsed struct {
		Iss string `json:"iss"`
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
	}
	if err := json.Unmarshal(claims, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.Iss != "1234" || parsed.Exp <= parsed.Iat {
		t.Fatalf("claims = %+v", parsed)
	}
	signature, _ := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], signature); err != nil {
		t.Fatalf("signature: %v", err)
	}
}

func TestRegistrationToken(t *testing.T) {
	key := testKey(t)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /app/installations/42/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ey") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"token":"installation-token"}`))
	})
	mux.HandleFunc("POST /repos/acme/one/actions/runners/registration-token", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer installation-token" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"token":"registration-token","expires_at":"2026-12-12T01:00:00Z"}`))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	client := New(1, "id", "secret", "labic", server.URL, server.URL+"/login/oauth", key, server.Client())
	token, err := client.RegistrationToken(context.Background(), 42, "acme", "one")
	if err != nil || token != "registration-token" {
		t.Fatalf("token = %q %v", token, err)
	}
}

func TestRegistrationTokenWithoutKeyFails(t *testing.T) {
	client := New(0, "id", "secret", "labic", "https://api.test", "https://github.test/login/oauth", nil, nil)
	if _, err := client.RegistrationToken(context.Background(), 1, "acme", "one"); err == nil {
		t.Fatal("missing key must fail")
	}
}
