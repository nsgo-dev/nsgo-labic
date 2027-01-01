// Package webpush is the receiving end of Web Push (RFC 8291): the keys of a subscription, and messages encrypted for them.
package webpush

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"slices"
)

// Keys open the messages of a subscription. Marshal them with encoding/json to keep them, in a place for secrets.
type Keys struct {
	Private []byte `json:"private"`
	Auth    []byte `json:"auth"`
}

// NewKeys makes the keys of a new subscription.
func NewKeys() (Keys, error) {
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return Keys{}, err
	}
	auth := make([]byte, 16)
	rand.Read(auth)
	return Keys{Private: key.Bytes(), Auth: auth}, nil
}

// Subscription is what a server needs to send messages to endpoint, as JSON in the form of the Push API.
func (k Keys) Subscription(endpoint string) (string, error) {
	key, err := ecdh.P256().NewPrivateKey(k.Private)
	if err != nil {
		return "", err
	}
	type keys struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	}
	out, err := json.Marshal(struct {
		Endpoint string `json:"endpoint"`
		Keys     keys   `json:"keys"`
	}{endpoint, keys{base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()), base64.RawURLEncoding.EncodeToString(k.Auth)}})
	return string(out), err
}

var errMessage = errors.New("webpush: the message was not encrypted for these keys")

// Open decrypts a message, which is one record of the coding aes128gcm (RFC 8188).
func (k Keys) Open(message []byte) ([]byte, error) {
	const saltSize, headerSize = 16, 16 + 4 + 1
	if len(message) < headerSize {
		return nil, errMessage
	}
	salt, size, idSize := message[:saltSize], binary.BigEndian.Uint32(message[saltSize:]), int(message[headerSize-1])
	if len(message) < headerSize+idSize {
		return nil, errMessage
	}
	sender, record := message[headerSize:headerSize+idSize], message[headerSize+idSize:]
	if uint64(len(record)) > uint64(size) {
		return nil, errMessage
	}
	key, err := ecdh.P256().NewPrivateKey(k.Private)
	if err != nil {
		return nil, err
	}
	other, err := ecdh.P256().NewPublicKey(sender)
	if err != nil {
		return nil, errMessage
	}
	shared, err := key.ECDH(other)
	if err != nil {
		return nil, errMessage
	}
	secret, err := hkdf.Key(sha256.New, shared, k.Auth, "WebPush: info\x00"+string(key.PublicKey().Bytes())+string(sender), 32)
	if err != nil {
		return nil, err
	}
	contentKey, err := hkdf.Key(sha256.New, secret, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Key(sha256.New, secret, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(contentKey)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, nonce, record, nil)
	if err != nil {
		return nil, errMessage
	}
	// The last record ends with a 2 and padding of zeros.
	end := len(plain) - 1
	for end >= 0 && plain[end] == 0 {
		end--
	}
	if end < 0 || plain[end] != 2 {
		return nil, errMessage
	}
	return slices.Clip(plain[:end]), nil
}
