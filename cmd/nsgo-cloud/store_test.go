package main

import (
	"os"
	"testing"
)

func TestSelectASCKey(t *testing.T) {
	a := ascIdentity{ID: "A", Issuer: "team", File: "/keys/a.p8"}
	b := ascIdentity{ID: "B", Issuer: "team", File: "/keys/b.p8"}
	for _, tt := range []struct {
		primary ascIdentity
		entries []ascIdentity
		ok      bool
	}{
		{a, nil, true}, {ascIdentity{}, []ascIdentity{a}, true}, {a, []ascIdentity{a}, true}, {a, []ascIdentity{a, b}, false}, {b, nil, false}, {b, []ascIdentity{a}, false}, {ascIdentity{}, nil, false},
	} {
		got, err := selectASCKey("A", tt.primary, tt.entries)
		if (err == nil) != tt.ok || tt.ok && got != a {
			t.Fatal("unexpected account selection")
		}
	}
}

func TestAuthorizedApp(t *testing.T) {
	id := os.Getenv("NSGO_TEST_APP_ID")
	if id == "" {
		t.Skip("requires App Store Connect authorization")
	}
	locale, err := authorizedApp(t.Context(), id)
	if err != nil || locale == "" {
		t.Fatal("could not read the authorized app")
	}
}
