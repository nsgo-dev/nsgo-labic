package config

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

func TestPublisherIsolation(t *testing.T) {
	token := strings.Repeat("T", 64)
	entry := fmt.Sprintf(`{"workspace":2,"repository":101,"directory":"examples/chat","target":"ios","app":"dev.example.chat","sha256":"%x"}`, sha256.Sum256([]byte(token)))
	for _, raw := range []string{"[]", "null", "{}", "[" + entry + "," + entry + "]", strings.Replace("["+entry+"]", "examples/chat", "../chat", 1), "[{}]"} {
		if _, err := parsePublishers(raw); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	scopes, err := parsePublishers("[" + entry + "]")
	if err != nil {
		t.Fatal(err)
	}
	b := Builds{Publishers: scopes}
	if !b.Publishes(2, 101, "examples/chat", "ios", "dev.example.chat") || b.Publishes(2, 101, "examples/chat", "android_arm64", "dev.example.chat") || b.Publishes(3, 101, "examples/chat", "ios", "dev.example.chat") || b.Publishes(2, 101, "examples/other", "ios", "dev.example.chat") || b.Publishes(2, 101, "examples/chat", "ios", "dev.example.other") {
		t.Fatal("scope mismatch")
	}
	if _, ok := b.PublisherFor("Bearer " + token); !ok {
		t.Fatal("unrecognized publisher")
	}
	for _, auth := range []string{"", token, "Bearer wrong", "Bearer " + scopes[0].Digest} {
		if _, ok := b.PublisherFor(auth); ok {
			t.Fatal("accepted wrong token")
		}
	}
}
