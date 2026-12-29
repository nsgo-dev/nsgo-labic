package secretbox

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"cloud.google.com/go/kms/apiv1/kmspb"
)

const (
	keyA = "projects/p/locations/global/keyRings/r/cryptoKeys/a"
	keyB = "projects/p/locations/global/keyRings/r/cryptoKeys/b"
)

// fakeKMS answers like Cloud KMS: a ciphertext opens only with the same key and additional data.
type fakeKMS struct {
	box *Box
	// key is the last plaintext it got.
	key        []byte
	encryptErr error
	decryptErr error
	damage     bool
}

func newFakeKMS(t *testing.T) (*fakeKMS, *CloudKMS) {
	t.Helper()
	f := &fakeKMS{box: mustBox(t, "held by the service")}
	return f, &CloudKMS{
		encrypt: func(ctx context.Context, req *kmspb.EncryptRequest) (*kmspb.EncryptResponse, error) {
			if _, ok := ctx.Deadline(); !ok {
				t.Error("a call without a deadline")
			}
			if f.encryptErr != nil {
				return nil, f.encryptErr
			}
			f.key = req.Plaintext
			ciphertext, err := f.box.SealFor(req.Name+string(req.AdditionalAuthenticatedData), req.Plaintext)
			if f.damage {
				ciphertext[len(ciphertext)-1]++
			}
			return &kmspb.EncryptResponse{Name: req.Name + "/cryptoKeyVersions/1", Ciphertext: ciphertext}, err
		},
		decrypt: func(ctx context.Context, req *kmspb.DecryptRequest) (*kmspb.DecryptResponse, error) {
			if _, ok := ctx.Deadline(); !ok {
				t.Error("a call without a deadline")
			}
			if f.decryptErr != nil {
				return nil, f.decryptErr
			}
			plain, err := f.box.OpenFor(req.Name+string(req.AdditionalAuthenticatedData), req.Ciphertext)
			return &kmspb.DecryptResponse{Plaintext: plain}, err
		},
	}
}

func mustBox(t *testing.T, key string) *Box {
	t.Helper()
	box, err := New([]byte(key))
	if err != nil {
		t.Fatal(err)
	}
	return box
}

func TestVaultWithKMS(t *testing.T) {
	ctx := t.Context()
	fake, wrapper := newFakeKMS(t)
	local := mustBox(t, "local")
	vault := NewVault(local, wrapper, keyA)
	// Larger than the 64 KiB that KMS encrypts directly.
	plain := bytes.Repeat([]byte("certificate "), 10000)
	first, err := vault.Seal(ctx, "row 1", plain)
	if err != nil || first.KeyID != keyA || len(first.WrappedKey) == 0 {
		t.Fatalf("sealed = %q %d, %v", first.KeyID, len(first.WrappedKey), err)
	}
	firstKey := fake.key
	if len(firstKey) != 32 || bytes.Contains(first.Ciphertext, []byte("certificate")) {
		t.Fatalf("the service got %d bytes", len(firstKey))
	}
	if got, err := vault.Open(ctx, "row 1", first); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("open = %d bytes, %v", len(got), err)
	}
	if _, err := vault.Seal(ctx, "row 1", plain); err != nil || bytes.Equal(firstKey, fake.key) {
		t.Fatalf("two values share a data key, %v", err)
	}
	if _, err := vault.Open(ctx, "row 2", first); err == nil {
		t.Fatal("a copied value opened for another row")
	}

	// Values from before KMS still open next to the new ones, with and without KMS.
	old, err := NewVault(local, nil).Seal(ctx, "row 1", plain)
	if err != nil || old.KeyID != "" || old.WrappedKey != nil {
		t.Fatalf("a local value = %q, %v", old.KeyID, err)
	}
	if got, err := vault.Open(ctx, "row 1", old); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("open an old value: %v", err)
	}
	if got, err := local.OpenFor("row 1", old.Ciphertext); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("the format of local values changed: %v", err)
	}
	if _, err := NewVault(nil, wrapper, keyA).Open(ctx, "row 1", old); err == nil || !strings.Contains(err.Error(), "configuration") {
		t.Fatalf("a local value without the local key: %v", err)
	}

	// Another key of the service seals new values, and the old one still opens.
	moved := NewVault(nil, wrapper, keyB, keyA)
	if got, err := moved.Seal(ctx, "row 1", plain); err != nil || got.KeyID != keyB {
		t.Fatalf("sealed with %q, %v", got.KeyID, err)
	}
	if _, err := moved.Open(ctx, "row 1", first); err != nil {
		t.Fatal(err)
	}
	for name, other := range map[string]*Vault{"another key": NewVault(local, wrapper, keyB), "no service": NewVault(local, nil)} {
		if _, err := other.Open(ctx, "row 1", first); err == nil || !strings.Contains(err.Error(), keyA) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A sealed value may replace the only other copy, so one that does not open again must not be returned.
func TestVaultRefusesWhatItCannotOpen(t *testing.T) {
	ctx := t.Context()
	down := errors.New("permission denied")
	for name, change := range map[string]func(*fakeKMS){
		"no permission to encrypt": func(f *fakeKMS) { f.encryptErr = down },
		"no permission to decrypt": func(f *fakeKMS) { f.decryptErr = down },
		"a damaged answer":         func(f *fakeKMS) { f.damage = true },
	} {
		fake, wrapper := newFakeKMS(t)
		change(fake)
		if sealed, err := NewVault(nil, wrapper, keyA).Seal(ctx, "row", []byte("value")); err == nil || sealed.Ciphertext != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
