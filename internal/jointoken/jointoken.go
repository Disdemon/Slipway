// Package jointoken defines the token a server uses to join a Slipway
// cluster: sj1.<id>.<secret>.<ca-sha256>. See
// docs/adr/0002-agent-enrollment-and-desired-state.md.
package jointoken

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
)

const prefix = "sj1"

const (
	idBytes     = 8
	secretBytes = 32
)

// ErrMalformed is returned for a string that is not a join token.
var ErrMalformed = errors.New("malformed join token")

// Token is a parsed join token.
type Token struct {
	// ID identifies the token in slipd's store.
	ID string
	// Secret proves possession of the token. slipd stores only its hash.
	Secret string
	// CAFingerprint is the hex SHA-256 of the cluster CA certificate.
	CAFingerprint string
}

// Generate creates a token for the cluster whose CA has caFingerprint.
func Generate(caFingerprint string) (Token, error) {
	id := make([]byte, idBytes)
	secret := make([]byte, secretBytes)
	if _, err := rand.Read(id); err != nil {
		return Token{}, err
	}
	if _, err := rand.Read(secret); err != nil {
		return Token{}, err
	}
	return Token{
		ID:            hex.EncodeToString(id),
		Secret:        base64.RawURLEncoding.EncodeToString(secret),
		CAFingerprint: caFingerprint,
	}, nil
}

// String formats the token for the operator to paste.
func (t Token) String() string {
	return strings.Join([]string{prefix, t.ID, t.Secret, t.CAFingerprint}, ".")
}

// Parse parses a token produced by Token.String.
func Parse(s string) (Token, error) {
	parts := strings.Split(strings.TrimSpace(s), ".")
	if len(parts) != 4 || parts[0] != prefix {
		return Token{}, ErrMalformed
	}
	t := Token{ID: parts[1], Secret: parts[2], CAFingerprint: parts[3]}
	if id, err := hex.DecodeString(t.ID); err != nil || len(id) != idBytes {
		return Token{}, ErrMalformed
	}
	if secret, err := base64.RawURLEncoding.DecodeString(t.Secret); err != nil || len(secret) != secretBytes {
		return Token{}, ErrMalformed
	}
	if fp, err := hex.DecodeString(t.CAFingerprint); err != nil || len(fp) != sha256.Size {
		return Token{}, ErrMalformed
	}
	return t, nil
}

// HashSecret returns the value slipd stores in place of the secret.
func HashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// SecretMatches reports, in constant time, whether secret hashes to hash.
func SecretMatches(hash, secret string) bool {
	return subtle.ConstantTimeCompare([]byte(hash), []byte(HashSecret(secret))) == 1
}
