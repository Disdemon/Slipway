// Package desiredstate signs and verifies the desired-state documents dokd
// sends to nodes. See docs/adr/0002-agent-enrollment-and-desired-state.md.
package desiredstate

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"

	"google.golang.org/protobuf/proto"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/fileutil"
	"github.com/Disdemon/DokForge/internal/pki"
)

// signingContext is prepended to the payload before signing, so a desired
// state signature can never be valid for any other kind of message.
const signingContext = "dokforge.desired-state.v1\x00"

// ErrBadSignature is returned when a document's signature does not verify.
var ErrBadSignature = errors.New("desired state signature does not verify")

// Sign serializes and signs a desired-state document.
func Sign(key ed25519.PrivateKey, state *agentv1.DesiredState) (*agentv1.SignedDesiredState, error) {
	payload, err := proto.Marshal(state)
	if err != nil {
		return nil, fmt.Errorf("marshal desired state: %w", err)
	}
	return &agentv1.SignedDesiredState{
		Payload:   payload,
		Signature: ed25519.Sign(key, signedBytes(payload)),
	}, nil
}

// Verify checks the signature on a document and returns its contents.
func Verify(pub ed25519.PublicKey, signed *agentv1.SignedDesiredState) (*agentv1.DesiredState, error) {
	if signed == nil || len(pub) != ed25519.PublicKeySize {
		return nil, ErrBadSignature
	}
	if !ed25519.Verify(pub, signedBytes(signed.GetPayload()), signed.GetSignature()) {
		return nil, ErrBadSignature
	}
	var state agentv1.DesiredState
	if err := proto.Unmarshal(signed.GetPayload(), &state); err != nil {
		return nil, fmt.Errorf("unmarshal desired state: %w", err)
	}
	return &state, nil
}

func signedBytes(payload []byte) []byte {
	b := make([]byte, 0, len(signingContext)+len(payload))
	b = append(b, signingContext...)
	return append(b, payload...)
}

// LoadOrCreateSigningKey loads the state signing key from path, or creates and
// saves one (readable only by its owner) if the file does not exist.
func LoadOrCreateSigningKey(path string) (ed25519.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err == nil {
		signer, err := pki.ParsePrivateKeyPEM(data)
		if err != nil {
			return nil, fmt.Errorf("state signing key: %w", err)
		}
		key, ok := signer.(ed25519.PrivateKey)
		if !ok {
			return nil, errors.New("state signing key is not Ed25519")
		}
		return key, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	pemBytes, err := pki.EncodePrivateKeyPEM(key)
	if err != nil {
		return nil, err
	}
	if err := fileutil.WriteAtomic(path, pemBytes, 0o600); err != nil {
		return nil, err
	}
	return key, nil
}

// EncodePublicKeyPEM encodes a state signing public key as PEM.
func EncodePublicKeyPEM(pub ed25519.PublicKey) ([]byte, error) {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), nil
}

// ParsePublicKeyPEM parses a state signing public key.
func ParsePublicKeyPEM(data []byte) (ed25519.PublicKey, error) {
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "PUBLIC KEY" {
		return nil, errors.New("no PEM public key found")
	}
	key, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	pub, ok := key.(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("state signing public key is not Ed25519")
	}
	return pub, nil
}
