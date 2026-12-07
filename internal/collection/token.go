package collection

import (
	"errors"
	"fmt"

	"boardgames/internal/secret"
)

// tokenCipherPrefix marks instance secrets encrypted with the server's
// session secret. It is the shared prefix used by internal/secret, kept here
// so existing callers and tests do not depend on the new package by name.
const tokenCipherPrefix = secret.Prefix

// errNoTokenKey means the process has no session secret to derive a key from.
var errNoTokenKey = secret.ErrNoKey

// sealToken encrypts a secret for storage.
func sealToken(sessionSecret, plaintext string) (string, error) {
	return secret.Seal(sessionSecret, plaintext)
}

// openToken decrypts a stored secret. Legacy plaintext values are returned
// unchanged so upgrading an instance does not lose its token.
func openToken(sessionSecret, stored string) (string, error) {
	return secret.Open(sessionSecret, stored)
}

// describeSealError keeps key problems actionable without revealing material.
func describeSealError(err error) error {
	if errors.Is(err, errNoTokenKey) {
		return fmt.Errorf("set SESSION_SECRET so the BGG API token can be encrypted: %w", err)
	}
	return err
}
