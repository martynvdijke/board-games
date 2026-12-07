// Package secret encrypts instance secrets (API tokens, the FCM service
// account) at rest with a key derived from the server's session secret.
//
// Values are version-tagged so a future format can coexist with this one.
// Legacy plaintext is returned unchanged by Open, which keeps instances that
// stored secrets before encryption readable.
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
)

// Prefix marks a value encrypted by this package.
const Prefix = "enc:v1:"

// ErrNoKey means the process has no session secret to derive a key from.
var ErrNoKey = errors.New("session secret is not configured")

// deriveKey turns the session secret into an AES-256 key. HMAC with a fixed
// label is used for domain separation, so the session cookie signer and this
// cipher never share raw key material.
func deriveKey(sessionSecret string) [32]byte {
	mac := hmac.New(sha256.New, []byte(sessionSecret))
	mac.Write([]byte("the-shelf/instance-secret/v1"))
	var key [32]byte
	copy(key[:], mac.Sum(nil))
	return key
}

func gcm(sessionSecret string) (cipher.AEAD, error) {
	key := deriveKey(sessionSecret)
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Seal encrypts plaintext for storage. The nonce is prepended to the
// ciphertext and the result is base64url-encoded and version-tagged.
func Seal(sessionSecret, plaintext string) (string, error) {
	if sessionSecret == "" {
		return "", ErrNoKey
	}
	a, err := gcm(sessionSecret)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, a.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := a.Seal(nonce, nonce, []byte(plaintext), nil)
	return Prefix + base64.RawURLEncoding.EncodeToString(sealed), nil
}

// Open decrypts a stored secret. Legacy plaintext values are returned
// unchanged so upgrading an instance does not lose its token.
func Open(sessionSecret, stored string) (string, error) {
	stored = strings.TrimSpace(stored)
	if stored == "" {
		return "", nil
	}
	if !strings.HasPrefix(stored, Prefix) {
		return stored, nil
	}
	if sessionSecret == "" {
		return "", ErrNoKey
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(stored, Prefix))
	if err != nil {
		return "", errors.New("encrypted secret is not valid base64")
	}
	a, err := gcm(sessionSecret)
	if err != nil {
		return "", err
	}
	if len(raw) < a.NonceSize() {
		return "", errors.New("encrypted secret is truncated")
	}
	nonce, ciphertext := raw[:a.NonceSize()], raw[a.NonceSize():]
	plain, err := a.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", errors.New("encrypted secret failed authentication")
	}
	return string(plain), nil
}

// IsSealed reports whether a stored value carries the encryption prefix.
func IsSealed(stored string) bool {
	return strings.HasPrefix(strings.TrimSpace(stored), Prefix)
}
