package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
	"github.com/nsgo-dev/nsgo-labic/internal/publish"
)

// Only the explicitly selected NSGo credentials may leave the developer's machine.
func appleKey() (json.RawMessage, error) {
	id, issuer, file := os.Getenv("NSGO_APP_STORE_KEY_ID"), os.Getenv("NSGO_APP_STORE_ISSUER"), os.Getenv("NSGO_APP_STORE_KEY")
	if id == "" || issuer == "" || file == "" {
		return nil, errors.New("authorize nsgo publish with NSGO_APP_STORE_KEY, NSGO_APP_STORE_KEY_ID and NSGO_APP_STORE_ISSUER")
	}
	key := []byte(file)
	if !strings.HasPrefix(file, "-----BEGIN") {
		info, err := os.Stat(file)
		if err != nil || !info.Mode().IsRegular() || info.Size() > 16384 {
			return nil, errors.New("cannot read the selected App Store Connect key")
		}
		key, err = os.ReadFile(file)
		if err != nil {
			return nil, errors.New("cannot read the selected App Store Connect key")
		}
	}
	raw, err := json.Marshal(map[string]string{"key": string(key), "issuer_id": issuer, "key_id": id})
	if err != nil {
		return nil, err
	}
	return publish.NormalizeKey("ios", raw)
}

func grant(ctx context.Context, bundle string) (*cloudapi.StoreGrant, error) {
	key, err := appleKey()
	if err != nil {
		return nil, err
	}
	if err = publish.CheckAppleAccess(ctx, "nsgo", bundle, key); err != nil {
		return nil, err
	}
	locale := os.Getenv("NSGO_APP_STORE_LOCALE")
	if locale == "" {
		locale = "en-US"
	}
	return &cloudapi.StoreGrant{Key: key, Locale: locale, Notes: "Version {version}"}, nil
}
