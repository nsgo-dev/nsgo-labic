package main

import (
	"os"
	"testing"
)

func TestAppleKeyRequiresExplicitSelection(t *testing.T) {
	for _, name := range []string{"NSGO_APP_STORE_KEY_ID", "NSGO_APP_STORE_ISSUER", "NSGO_APP_STORE_KEY"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, "")
			if _, err := appleKey(); err == nil {
				t.Fatal("accepted incomplete authorization")
			}
		})
	}
}
func TestAuthorizedApp(t *testing.T) {
	id := os.Getenv("NSGO_TEST_APP_ID")
	if id == "" {
		t.Skip("requires App Store Connect authorization")
	}
	g, err := grant(t.Context(), id)
	if err != nil || g.Locale == "" || len(g.Key) == 0 {
		t.Fatal("could not read the authorized app")
	}
}
