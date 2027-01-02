package main

import (
	"testing"

	"github.com/nsgo-dev/nsgo-labic/cloudapi"
)

func TestReviewVideoParts(t *testing.T) {
	const dest = "https://upload.apple.com/asset"
	parts := []cloudapi.VideoPart{{Method: "PUT", URL: dest, Length: 6}, {Method: "PUT", URL: dest, Offset: 6, Length: 2}}
	if err := validateParts(parts, 8); err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{"http://upload.apple.com/asset", "https://apple.com.invalid/", "https://upload.apple.com@other.invalid/", "https://upload.apple.com:8080/file", "https://127.0.0.1/"} {
		parts[1].URL = u
		if validateParts(parts, 8) == nil {
			t.Fatal("unexpected destination", u)
		}
	}
	parts[1].URL = dest
	for _, offset := range []int64{-1, 5, 7, 8, 1 << 62} {
		parts[1].Offset = offset
		if validateParts(parts, 8) == nil {
			t.Fatal("bad video range", offset)
		}
	}
	parts[1].Offset = 6
	parts[1].Length = 1 << 62
	if validateParts(parts, 8) == nil || validateParts(parts[:1], 8) == nil {
		t.Fatal("oversized or incomplete transfer")
	}
}
