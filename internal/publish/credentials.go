// Package publish prepares store submissions without executing repository code.
package publish

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/mail"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/secretbox"
	"github.com/nsgo-dev/nsgo-labic/internal/signing"
	"github.com/nsgo-dev/nsgo-labic/internal/store"
)

type Authorization struct {
	Key    json.RawMessage
	Notes  string
	Locale string
}

func (a Authorization) Seal(ctx context.Context, vault *secretbox.Vault, t store.BuildTrigger) (string, error) {
	plain, err := json.Marshal(a)
	if err != nil {
		return "", err
	}
	sealed, err := vault.Seal(ctx, t.PublicationOwner(), plain)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(sealed)
	return string(data), err
}

func Open(ctx context.Context, vault *secretbox.Vault, t store.BuildTrigger) (Authorization, error) {
	var sealed secretbox.Sealed
	var a Authorization
	if err := json.Unmarshal([]byte(t.PublishKey), &sealed); err != nil {
		return a, err
	}
	plain, err := vault.Open(ctx, t.PublicationOwner(), sealed)
	if err != nil {
		return a, err
	}
	err = json.Unmarshal(plain, &a)
	return a, err
}

// NormalizeKey only admits service-account credentials. In particular, never pass external-account commands or user-supplied token endpoints to nsgo publish.
func NormalizeKey(target string, data []byte) (json.RawMessage, error) {
	switch target {
	case "ios":
		var k struct {
			ID     string `json:"key_id"`
			Issuer string `json:"issuer_id"`
			Key    string `json:"key"`
		}
		if json.Unmarshal(data, &k) != nil {
			return nil, errors.New("Choose an App Store Connect API key JSON file.")
		}
		_, err := signing.Inspect(&signing.Credential{Kind: signing.AppleAPIKey, File: []byte(k.Key), KeyID: k.ID, Issuer: k.Issuer}, time.Now())
		if err != nil {
			return nil, err
		}
		return json.Marshal(k)
	case "android_arm64":
		var k struct {
			Type     string `json:"type"`
			Email    string `json:"client_email"`
			Key      string `json:"private_key"`
			ID       string `json:"private_key_id"`
			Project  string `json:"project_id"`
			TokenURI string `json:"token_uri"`
		}
		invalid := errors.New("Choose a Google Play service account JSON key.")
		if json.Unmarshal(data, &k) != nil || k.Type != "service_account" || k.TokenURI != "https://oauth2.googleapis.com/token" || !strings.HasSuffix(k.Email, ".iam.gserviceaccount.com") {
			return nil, invalid
		}
		if addr, err := mail.ParseAddress(k.Email); err != nil || addr.Address != k.Email {
			return nil, invalid
		}
		block, _ := pem.Decode([]byte(k.Key))
		if block == nil {
			return nil, invalid
		}
		key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if _, ok := key.(*rsa.PrivateKey); err != nil || !ok {
			return nil, invalid
		}
		return json.Marshal(k)
	default:
		return nil, errors.New("Choose App Store or Google Play.")
	}
}
