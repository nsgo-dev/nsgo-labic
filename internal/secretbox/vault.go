package secretbox

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
)

// Sealed is an encrypted value with what is needed to open it.
type Sealed struct {
	Ciphertext []byte
	// KeyID names the key that wraps WrappedKey, the data key of this value. It is empty when a key of the configuration sealed the value.
	KeyID      string
	WrappedKey []byte
}

// KeyWrapper encrypts data keys with a named key that never leaves its key management service. Unwrap fails unless it gets the context that Wrap got.
type KeyWrapper interface {
	Wrap(ctx context.Context, keyID string, dataKey, additional []byte) ([]byte, error)
	Unwrap(ctx context.Context, keyID string, wrapped, additional []byte) ([]byte, error)
}

// Vault seals values with a key of the configuration, or with a random data key for each value that a key management service wraps. It opens both kinds.
type Vault struct {
	local   *Box
	wrapper KeyWrapper
	keyIDs  []string
}

// NewVault returns a vault that seals with the first of keyIDs and also opens what the others wrapped. Without a wrapper it seals with local. With one, local may be nil when it sealed nothing that is still stored.
func NewVault(local *Box, wrapper KeyWrapper, keyIDs ...string) *Vault {
	return &Vault{local: local, wrapper: wrapper, keyIDs: keyIDs}
}

// Seal binds the value to an owner, such as the row that holds it. Open fails for any other owner.
func (v *Vault) Seal(ctx context.Context, owner string, plain []byte) (Sealed, error) {
	if v.wrapper == nil {
		ciphertext, err := v.local.SealFor(owner, plain)
		return Sealed{Ciphertext: ciphertext}, err
	}
	dataKey := make([]byte, 32)
	rand.Read(dataKey)
	box, err := New(dataKey)
	if err != nil {
		return Sealed{}, err
	}
	sealed := Sealed{KeyID: v.keyIDs[0]}
	if sealed.Ciphertext, err = box.SealFor(owner, plain); err != nil {
		return Sealed{}, err
	}
	if sealed.WrappedKey, err = v.wrapper.Wrap(ctx, sealed.KeyID, dataKey, []byte(owner)); err != nil {
		return Sealed{}, err
	}
	// The caller may replace the only other copy, so a damaged data key or a missing permission to unwrap must show now.
	if opened, err := v.Open(ctx, owner, sealed); err != nil {
		return Sealed{}, fmt.Errorf("open the sealed value again: %w", err)
	} else if !bytes.Equal(opened, plain) {
		return Sealed{}, errors.New("secretbox: the sealed value differs")
	}
	return sealed, nil
}

func (v *Vault) Open(ctx context.Context, owner string, sealed Sealed) ([]byte, error) {
	if sealed.KeyID == "" {
		if v.local == nil {
			return nil, errors.New("secretbox: the value needs a key of the configuration, which has none")
		}
		return v.local.OpenFor(owner, sealed.Ciphertext)
	}
	// The name comes from the database, which must not choose whose key is asked.
	if v.wrapper == nil || !slices.Contains(v.keyIDs, sealed.KeyID) {
		return nil, fmt.Errorf("secretbox: the value needs the key %s, which the configuration does not name", sealed.KeyID)
	}
	dataKey, err := v.wrapper.Unwrap(ctx, sealed.KeyID, sealed.WrappedKey, []byte(owner))
	if err != nil {
		return nil, err
	}
	box, err := New(dataKey)
	if err != nil {
		return nil, err
	}
	return box.OpenFor(owner, sealed.Ciphertext)
}
