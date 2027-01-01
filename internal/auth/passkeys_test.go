package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/fxamacker/cbor/v2"
	"github.com/go-webauthn/webauthn/protocol"

	"github.com/Disdemon/Slipway/internal/state"
)

// authenticator is a software passkey for one site.
type authenticator struct {
	t      *testing.T
	rpID   string
	origin string
	id     []byte
	key    *ecdsa.PrivateKey
	count  uint32
}

func newAuthenticator(t *testing.T, base string) *authenticator {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	return &authenticator{t: t, rpID: base[len("https://"):], origin: base, id: id, key: key}
}

func (a *authenticator) clientData(kind string, challenge []byte) []byte {
	b, _ := json.Marshal(map[string]any{"type": kind, "challenge": b64(challenge), "origin": a.origin})
	return b
}

func (a *authenticator) authData(flags byte, extra []byte) []byte {
	rp := sha256.Sum256([]byte(a.rpID))
	out := append(rp[:], flags)
	out = binary.BigEndian.AppendUint32(out, a.count)
	return append(out, extra...)
}

// create answers a registration challenge.
func (a *authenticator) create(ch PasskeyChallenge) PasskeyAnswer {
	opts := ch.Options.(*protocol.CredentialCreation)
	x, y := a.key.X.FillBytes(make([]byte, 32)), a.key.Y.FillBytes(make([]byte, 32))
	coseKey, err := cbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: x, -3: y})
	if err != nil {
		a.t.Fatal(err)
	}
	attested := make([]byte, 16) // AAGUID
	attested = binary.BigEndian.AppendUint16(attested, uint16(len(a.id)))
	attested = append(append(attested, a.id...), coseKey...)
	// User present, user verified, attested credential data.
	obj, err := cbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": a.authData(0x45, attested)})
	if err != nil {
		a.t.Fatal(err)
	}
	cred, _ := json.Marshal(map[string]any{"id": b64(a.id), "rawId": b64(a.id), "type": "public-key",
		"response": map[string]any{"clientDataJSON": b64(a.clientData("webauthn.create", opts.Response.Challenge)), "attestationObject": b64(obj)}})
	return PasskeyAnswer{Challenge: ch.Challenge, Credential: cred}
}

// get answers a sign-in challenge as the member userID.
func (a *authenticator) get(ch PasskeyChallenge, userID string) PasskeyAnswer {
	opts := ch.Options.(*protocol.CredentialAssertion)
	a.count++
	data := a.authData(0x05, nil)
	cd := a.clientData("webauthn.get", opts.Response.Challenge)
	sum := sha256.Sum256(cd)
	digest := sha256.Sum256(append(append([]byte{}, data...), sum[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, a.key, digest[:])
	if err != nil {
		a.t.Fatal(err)
	}
	cred, _ := json.Marshal(map[string]any{"id": b64(a.id), "rawId": b64(a.id), "type": "public-key",
		"response": map[string]any{"clientDataJSON": b64(cd), "authenticatorData": b64(data), "signature": b64(sig), "userHandle": b64([]byte(userID))}})
	return PasskeyAnswer{Challenge: ch.Challenge, Credential: cred}
}

func TestPasskeys(t *testing.T) {
	ctx := context.Background()
	s, now := newService(t)
	c := Client{Address: "10.0.0.8"}
	if _, err := s.CreateUser(ctx, "me@example.com", pw, true); err != nil {
		t.Fatal(err)
	}
	for _, base := range []string{"https://203.0.113.5", "http://slip.example.com", "https://slip"} {
		if PasskeysAvailable(base) {
			t.Errorf("passkeys at %s", base)
		}
	}
	if !PasskeysAvailable(testBase) || !PasskeysAvailable("http://localhost:5173") {
		t.Fatal("passkeys unavailable at a domain")
	}
	ns, err := s.Login(ctx, "me@example.com", pw, "", c)
	if err != nil {
		t.Fatal(err)
	}
	me := ns.User

	// Adding a passkey needs a recent sign-in.
	stale := me
	old := *now
	old = old.Add(-time.Hour)
	stale.SignedInAt = &old
	if _, err := s.BeginPasskeyRegistration(ctx, stale, testBase); !errors.Is(err, ErrReauthRequired) {
		t.Fatalf("stale session: %v", err)
	}
	if _, err := s.BeginPasskeyRegistration(ctx, me, "https://203.0.113.5"); !errors.Is(err, ErrPasskeysUnavailable) {
		t.Fatalf("at an address: %v", err)
	}
	a := newAuthenticator(t, testBase)
	ch, err := s.BeginPasskeyRegistration(ctx, me, testBase)
	if err != nil {
		t.Fatal(err)
	}
	k, err := s.FinishPasskeyRegistration(ctx, me, a.create(ch), " Laptop ", testBase)
	if err != nil || k.Name != "Laptop" || k.Key != b64(a.id) {
		t.Fatalf("add %+v %v", k, err)
	}
	// The same challenge, or another site's answer, does not work.
	if _, err := s.FinishPasskeyRegistration(ctx, me, a.create(ch), "Again", testBase); !errors.Is(err, ErrBadPasskey) {
		t.Fatalf("a challenge used twice: %v", err)
	}
	evil := newAuthenticator(t, "https://evil.example")
	ch, _ = s.BeginPasskeyRegistration(ctx, me, testBase)
	if _, err := s.FinishPasskeyRegistration(ctx, me, evil.create(ch), "Evil", testBase); !errors.Is(err, ErrBadPasskey) {
		t.Fatalf("another site's passkey: %v", err)
	}
	if keys, _ := s.ListPasskeys(ctx, me); len(keys) != 1 {
		t.Fatalf("passkeys %+v", keys)
	}

	// A passkey alone signs in.
	ch, err = s.BeginPasskeyLogin(testBase, Client{})
	if err != nil {
		t.Fatal(err)
	}
	answer := a.get(ch, me.ID)
	pk, err := s.FinishPasskeyLogin(ctx, answer, testBase, c)
	if err != nil || pk.User.ID != me.ID || pk.User.SignInMethod != state.SignInPasskey {
		t.Fatalf("passkey sign-in %+v %v", pk.User, err)
	}
	if _, err := s.FinishPasskeyLogin(ctx, answer, testBase, c); !errors.Is(err, ErrBadPasskey) {
		t.Fatalf("an answer used twice: %v", err)
	}
	ch, _ = s.BeginPasskeyLogin(testBase, Client{})
	if _, err := s.FinishPasskeyLogin(ctx, a.get(ch, "usr_someone_else"), testBase, c); !errors.Is(err, ErrBadPasskey) {
		t.Fatalf("someone else's user handle: %v", err)
	}

	// Now the password needs a second factor: the passkey.
	_, err = s.Login(ctx, "me@example.com", pw, "", c)
	var sf *SecondFactorError
	if !errors.As(err, &sf) || !sf.Passkey || sf.TOTP || !errors.Is(err, ErrCodeRequired) {
		t.Fatalf("password alone: %v", err)
	}
	if _, err := s.Login(ctx, "me@example.com", pw, "123456", c); !errors.As(err, &sf) {
		t.Fatalf("a code with no authenticator app: %v", err)
	}
	ch, err = s.BeginSecondFactorPasskey(ctx, sf, testBase)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.LoginWithPasskey(ctx, "me@example.com", "wrong password!", a.get(ch, me.ID), testBase, c); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong password with a passkey: %v", err)
	}
	ch, _ = s.BeginSecondFactorPasskey(ctx, sf, testBase)
	two, err := s.LoginWithPasskey(ctx, "me@example.com", pw, a.get(ch, me.ID), testBase, c)
	if err != nil || two.User.SignInMethod != state.SignInPassword {
		t.Fatalf("password and passkey %+v %v", two.User, err)
	}
	// At another address of the dashboard it cannot work, so a browser is not
	// asked for it, and the person learns where it does.
	const other = "https://panel.example.com"
	if _, err := s.BeginSecondFactorPasskey(ctx, sf, other); !errors.Is(err, ErrPasskeyElsewhere) {
		t.Fatalf("at another address: %v", err)
	}
	if at := s.PasskeyHome(ctx, sf, []string{other, testBase}); at != testBase {
		t.Fatalf("the passkey works at %q", at)
	}
	if at := s.PasskeyHome(ctx, sf, []string{other}); at != "" {
		t.Fatalf("the passkey works at %q", at)
	}
	// A passkey whose count goes back may be a copy.
	ch, _ = s.BeginPasskeyLogin(testBase, Client{})
	a.count -= 2
	if _, err := s.FinishPasskeyLogin(ctx, a.get(ch, me.ID), testBase, c); !errors.Is(err, ErrBadPasskey) {
		t.Fatalf("a cloned passkey: %v", err)
	}

	// Removing needs a recent sign-in too; then the password works alone.
	if err := s.RemovePasskey(ctx, stale, k.Key); !errors.Is(err, ErrReauthRequired) {
		t.Fatalf("remove from a stale session: %v", err)
	}
	if err := s.RemovePasskey(ctx, me, "bm9wZQ"); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("remove a missing passkey: %v", err)
	}
	if err := s.RemovePasskey(ctx, me, k.Key); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Login(ctx, "me@example.com", pw, "", c); err != nil {
		t.Fatalf("password after removing the passkey: %v", err)
	}
}
