package desiredstate

import (
	"crypto/ed25519"
	"path/filepath"
	"testing"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
)

func newKey(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	key, err := LoadOrCreateSigningKey(filepath.Join(t.TempDir(), "k"))
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestSignVerify(t *testing.T) {
	key := newKey(t)
	signed, err := Sign(key, &agentv1.DesiredState{NodeId: "node-1", Generation: 7})
	if err != nil {
		t.Fatal(err)
	}
	got, err := Verify(key.Public().(ed25519.PublicKey), signed)
	if err != nil {
		t.Fatal(err)
	}
	if got.GetNodeId() != "node-1" || got.GetGeneration() != 7 {
		t.Fatalf("got %v", got)
	}
}

func TestVerifyRejects(t *testing.T) {
	key := newKey(t)
	pub := key.Public().(ed25519.PublicKey)
	signed, err := Sign(key, &agentv1.DesiredState{NodeId: "node-1", Generation: 7})
	if err != nil {
		t.Fatal(err)
	}

	tampered := &agentv1.SignedDesiredState{Payload: append([]byte{}, signed.Payload...), Signature: signed.Signature}
	tampered.Payload[len(tampered.Payload)-1]++
	if _, err := Verify(pub, tampered); err != ErrBadSignature {
		t.Errorf("tampered payload: err = %v", err)
	}

	if _, err := Verify(newKey(t).Public().(ed25519.PublicKey), signed); err != ErrBadSignature {
		t.Errorf("other key: err = %v", err)
	}

	// A signature over the bare payload, without the context prefix, must
	// not verify.
	bare := &agentv1.SignedDesiredState{Payload: signed.Payload, Signature: ed25519.Sign(key, signed.Payload)}
	if _, err := Verify(pub, bare); err != ErrBadSignature {
		t.Errorf("signature without context: err = %v", err)
	}

	if _, err := Verify(pub, nil); err != ErrBadSignature {
		t.Errorf("nil: err = %v", err)
	}
}

func TestSigningKeyPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k")
	a, err := LoadOrCreateSigningKey(path)
	if err != nil {
		t.Fatal(err)
	}
	b, err := LoadOrCreateSigningKey(path)
	if err != nil {
		t.Fatal(err)
	}
	if !a.Equal(b) {
		t.Fatal("reloading created a different key")
	}
}

func TestPublicKeyPEMRoundTrip(t *testing.T) {
	pub := newKey(t).Public().(ed25519.PublicKey)
	pemBytes, err := EncodePublicKeyPEM(pub)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParsePublicKeyPEM(pemBytes)
	if err != nil || !got.Equal(pub) {
		t.Fatalf("round trip = %v, %v", got, err)
	}
}
