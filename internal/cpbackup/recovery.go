// Package cpbackup backs up the control plane itself: slipd's database, the
// master key, the cluster CA and the state signing key, in one bundle
// encrypted to a recovery key, uploaded to the backup storage every night;
// and restores it onto a new server. See docs/adr/0030-control-plane-backup.md.
package cpbackup

import (
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"strings"
)

// RecoveryKey opens control-plane backups. slipd keeps only its public
// half, so it can make backups but not read them; the person who turned
// backups on keeps the key.
type RecoveryKey struct {
	priv *ecdh.PrivateKey
}

// NewRecoveryKey makes a random recovery key.
func NewRecoveryKey() (RecoveryKey, error) {
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	return RecoveryKey{priv: k}, err
}

// Public is the half slipd keeps, which backups are encrypted to.
func (k RecoveryKey) Public() []byte { return k.priv.PublicKey().Bytes() }

// keyPrefix starts a recovery key as people see it.
const keyPrefix = "SWRK1"

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

func keyCheck(raw []byte) []byte {
	sum := sha256.Sum256(append([]byte("slipway recovery key\x00"), raw...))
	return sum[:3]
}

// String is the key as people write it down: SWRK1- and 14 groups of four
// letters and digits; the last few are a check against typing mistakes.
func (k RecoveryKey) String() string {
	raw := k.priv.Bytes()
	s := b32.EncodeToString(append(raw, keyCheck(raw)...))
	groups := []string{keyPrefix}
	for len(s) > 0 {
		n := min(4, len(s))
		groups = append(groups, s[:n])
		s = s[n:]
	}
	return strings.Join(groups, "-")
}

// ErrBadRecoveryKey is a recovery key that is mistyped or not one.
var ErrBadRecoveryKey = errors.New("that is not a Slipway recovery key, or it is mistyped: it starts SWRK1- and has 14 groups of four after that")

// ParseRecoveryKey reads a key String wrote. Case, spaces and dashes do
// not matter, and 0, 1 and 8 are read as O, I and B.
func ParseRecoveryKey(s string) (RecoveryKey, error) {
	s = strings.ToUpper(strings.Join(strings.Fields(s), ""))
	s = strings.ReplaceAll(s, "-", "")
	if !strings.HasPrefix(s, keyPrefix) {
		return RecoveryKey{}, ErrBadRecoveryKey
	}
	s = strings.NewReplacer("0", "O", "1", "I", "8", "B").Replace(strings.TrimPrefix(s, keyPrefix))
	raw, err := b32.DecodeString(s)
	if err != nil || len(raw) != 35 || string(keyCheck(raw[:32])) != string(raw[32:]) {
		return RecoveryKey{}, ErrBadRecoveryKey
	}
	priv, err := ecdh.X25519().NewPrivateKey(raw[:32])
	if err != nil {
		return RecoveryKey{}, ErrBadRecoveryKey
	}
	return RecoveryKey{priv: priv}, nil
}

// KeyID names a recovery key by its public half, so a backup can say which
// key opens it without giving anything away.
func KeyID(public []byte) string {
	sum := sha256.Sum256(append([]byte("slipway recovery key id\x00"), public...))
	return hex.EncodeToString(sum[:8])
}

// ID is KeyID of the key's public half.
func (k RecoveryKey) ID() string { return KeyID(k.Public()) }
