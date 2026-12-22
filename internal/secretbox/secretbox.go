// Package secretbox encrypts data at rest with AES-256-GCM.
package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"io"
)

// Box seals with one key and can also open what earlier keys sealed.
type Box struct {
	aead cipher.AEAD
	old  []cipher.AEAD
}

func New(key []byte, oldKeys ...[]byte) (*Box, error) {
	current, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	box := &Box{aead: current}
	for _, key := range oldKeys {
		old, err := newAEAD(key)
		if err != nil {
			return nil, err
		}
		box.old = append(box.old, old)
	}
	return box, nil
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	sum := sha256.Sum256(key)
	block, err := aes.NewCipher(sum[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (b *Box) Seal(plain []byte) ([]byte, error) { return b.SealFor("", plain) }

func (b *Box) Open(ciphertext []byte) ([]byte, error) { return b.OpenFor("", ciphertext) }

// SealFor binds the ciphertext to a context, such as the row that owns it.
// OpenFor fails for any other context.
func (b *Box) SealFor(context string, plain []byte) ([]byte, error) {
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return b.aead.Seal(nonce, nonce, plain, []byte(context)), nil
}

func (b *Box) OpenFor(context string, ciphertext []byte) ([]byte, error) {
	size := b.aead.NonceSize()
	if len(ciphertext) < size {
		return nil, fmt.Errorf("secretbox: ciphertext too short")
	}
	plain, err := b.aead.Open(nil, ciphertext[:size], ciphertext[size:], []byte(context))
	for _, old := range b.old {
		if err == nil {
			break
		}
		plain, err = old.Open(nil, ciphertext[:size], ciphertext[size:], []byte(context))
	}
	if err != nil {
		return nil, fmt.Errorf("secretbox: %w", err)
	}
	return plain, nil
}
