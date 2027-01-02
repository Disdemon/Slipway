// Package seal encrypts the secrets dokd keeps in its database, with
// envelope encryption: each value is sealed with a data key, and each data
// key is wrapped by the master key, which lives in a file on the server.
// See docs/adr/0027-secrets-at-rest.md.
package seal

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Disdemon/DokForge/internal/fileutil"
)

// Key is an AES-256 key.
type Key [32]byte

// NewKey makes a random key.
func NewKey() (Key, error) {
	var k Key
	_, err := rand.Read(k[:])
	return k, err
}

// ID names a master key without giving it away, so dokd can tell whether
// the key file is the one the database's data keys were wrapped with.
func (k Key) ID() string {
	sum := sha256.Sum256(append([]byte("dokforge master key id\x00"), k[:]...))
	return hex.EncodeToString(sum[:8])
}

const fileHeader = "dokforge-master-key-v1"

// File is the key as a key file holds it.
func (k Key) File() []byte {
	return []byte(fileHeader + "\n" + base64.StdEncoding.EncodeToString(k[:]) + "\n")
}

// ParseFile reads a key file.
func ParseFile(b []byte) (Key, error) {
	header, rest, _ := strings.Cut(string(b), "\n")
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(rest))
	var k Key
	if strings.TrimSpace(header) != fileHeader || err != nil || len(raw) != len(k) {
		return k, errors.New("not a DokForge master key file")
	}
	copy(k[:], raw)
	return k, nil
}

// ReadFile reads the key file at path.
func ReadFile(path string) (Key, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Key{}, err
	}
	k, err := ParseFile(b)
	if err != nil {
		return k, fmt.Errorf("%s: %w", path, err)
	}
	return k, nil
}

// WriteFile writes a key file readable only by its owner, in a directory
// only its owner can open if it makes one.
func WriteFile(path string, k Key) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return fileutil.WriteAtomic(path, k.File(), 0o600)
}

func aead(k Key) cipher.AEAD {
	block, err := aes.NewCipher(k[:])
	if err != nil {
		panic(err) // a 32-byte key is always valid
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		panic(err)
	}
	return gcm
}

// Wrap encrypts a data key with the master key; scope says what the data
// key is for, and Unwrap must be given the same.
func Wrap(master, data Key, scope string) []byte {
	return sealBytes(aead(master), []byte("data key\x00"+scope), data[:])
}

// Unwrap decrypts a data key that Wrap encrypted.
func Unwrap(master Key, wrapped []byte, scope string) (Key, error) {
	var k Key
	raw, err := openBytes(aead(master), []byte("data key\x00"+scope), wrapped)
	if err != nil || len(raw) != len(k) {
		return k, fmt.Errorf("unwrap the %s data key: the master key does not open it", scope)
	}
	copy(k[:], raw)
	return k, nil
}

func sealBytes(a cipher.AEAD, aad, plain []byte) []byte {
	nonce := make([]byte, a.NonceSize(), a.NonceSize()+len(plain)+a.Overhead())
	if _, err := rand.Read(nonce); err != nil {
		panic(err)
	}
	return a.Seal(nonce, nonce, plain, aad)
}

func openBytes(a cipher.AEAD, aad, sealed []byte) ([]byte, error) {
	if len(sealed) < a.NonceSize()+a.Overhead() {
		return nil, errors.New("too short")
	}
	return a.Open(nil, sealed[:a.NonceSize()], sealed[a.NonceSize():], aad)
}

// prefix starts every sealed value, so a value can be told from plain text.
const prefix = "sw1."

// IsSealed reports whether v is a value Box.Seal made.
func IsSealed(v string) bool { return strings.HasPrefix(v, prefix) }

// Box seals and opens values with one data key.
type Box struct {
	a   cipher.AEAD
	mac []byte
}

// NewBox returns a box for a data key.
func NewBox(k Key) *Box {
	m := sha256.Sum256(append([]byte("dokforge mac key v1\x00"), k[:]...))
	return &Box{a: aead(k), mac: m[:]}
}

// MAC returns an HMAC-SHA256 of data, with a key derived from the data key
// (not the key itself, which seals values).
func (b *Box) MAC(data []byte) []byte {
	h := hmac.New(sha256.New, b.mac)
	h.Write(data)
	return h.Sum(nil)
}

// Seal encrypts plain. label says what the value is, such as
// services.secrets; Open must be given the same, so a value cannot be
// moved to another kind of field.
func (b *Box) Seal(label string, plain []byte) string {
	return prefix + base64.RawURLEncoding.EncodeToString(sealBytes(b.a, []byte(label), plain))
}

// Open decrypts a value Seal made.
func (b *Box) Open(label, v string) ([]byte, error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(v, prefix))
	if !IsSealed(v) || err != nil {
		return nil, fmt.Errorf("%s: not a sealed value", label)
	}
	plain, err := openBytes(b.a, []byte(label), raw)
	if err != nil {
		return nil, fmt.Errorf("%s: the data key does not open it", label)
	}
	return plain, nil
}

// Equal reports whether two keys are the same, in constant time.
func Equal(a, b Key) bool { return bytes.Equal(a[:], b[:]) }
