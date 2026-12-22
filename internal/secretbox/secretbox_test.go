package secretbox

import (
	"bytes"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	box, err := New([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	plain := []byte("github-token")
	sealed, err := box.Seal(plain)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, plain) {
		t.Fatal("ciphertext contains the plaintext")
	}
	opened, err := box.Open(sealed)
	if err != nil || !bytes.Equal(opened, plain) {
		t.Fatalf("open = %q %v", opened, err)
	}
}

func TestWrongKeyFails(t *testing.T) {
	a, _ := New([]byte("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"))
	b, _ := New([]byte("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"))
	sealed, err := a.Seal([]byte("secret"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Open(sealed); err == nil {
		t.Fatal("wrong key must fail")
	}
	if _, err := a.Open(sealed[:5]); err == nil {
		t.Fatal("short ciphertext must fail")
	}
}

func TestContextIsAuthenticated(t *testing.T) {
	box, err := New([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := box.SealFor("repo:1", []byte("value"))
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := box.OpenFor("repo:1", sealed); err != nil || string(plain) != "value" {
		t.Fatalf("open = %q, %v", plain, err)
	}
	if _, err := box.OpenFor("repo:2", sealed); err == nil {
		t.Fatal("ciphertext opened in another context")
	}
}
