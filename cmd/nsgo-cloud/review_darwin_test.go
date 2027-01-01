package main

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo-labic/internal/publish"
)

// Explicit opt-in. The CLI must select the same single System Keychain identity as connect.
func TestKeychainReview(t *testing.T) {
	file := os.Getenv("NSGO_REVIEW_IPA")
	if file == "" {
		t.Skip("requires a signed IPA and a macOS App Store Connect login")
	}
	app, version := os.Getenv("NSGO_REVIEW_APP"), os.Getenv("NSGO_REVIEW_VERSION")
	number, err := publish.InspectIPA(file, app, version, os.Getenv("NSGO_REVIEW_BUILD"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	id, err := defaultASCIdentity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := keychainGrant(ctx, id, "en-US")
	if err != nil {
		t.Fatal(err)
	}
	state, err := publish.Review(ctx, "ios", app, version, number, publish.Authorization{Key: grant.Key})
	if err != nil || state == "" {
		t.Fatal("unconfirmed Apple receipt", err)
	}
	t.Log(app, version, number, state)
	other, err := publish.Review(ctx, "ios", app, version, number+"0", publish.Authorization{Key: grant.Key})
	if err != nil || other != "" {
		t.Fatal("unexpected receipt for another build", err)
	}
}
