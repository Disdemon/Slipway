package auth

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/Disdemon/DokForge/internal/state"
)

var (
	// ErrPasskeysUnavailable is returned when the dashboard is not at a
	// name a passkey can belong to.
	ErrPasskeysUnavailable = errors.New("passkeys need the dashboard at a domain name over HTTPS; set dokd's --public-url")
	// ErrBadPasskey is returned when a passkey did not prove who it is.
	ErrBadPasskey = errors.New("that passkey did not work; try again")
	// ErrPasskeyElsewhere is returned to a member whose passkeys were all made
	// at another address of the dashboard.
	ErrPasskeyElsewhere = errors.New("your passkey was made at another address of this dashboard, and works only there")
	// ErrReauthRequired is returned for a change to passkeys in a session
	// that did not sign in recently.
	ErrReauthRequired = errors.New("sign in again to change passkeys: it must be within 15 minutes of signing in")
)

// passkeyFlowTTL is how long the browser may take to use a passkey;
// freshSignIn is how recent a sign-in must be to change passkeys.
const (
	passkeyFlowTTL = 5 * time.Minute
	freshSignIn    = 15 * time.Minute
	maxPasskeys    = 20
)

// What a passkey ceremony is for.
const (
	flowLogin    = "login"
	flowSecond   = "second"
	flowRegister = "register"
)

type passkeyState struct {
	mu    sync.Mutex
	flows map[string]passkeyFlow
}

type passkeyFlow struct {
	// from is who began it: a network, or a member.
	from               string
	kind, userID, base string
	data               webauthn.SessionData
	expires            time.Time
}

// PasskeyChallenge is what the browser needs to use or make a passkey:
// Options goes to navigator.credentials, Challenge comes back with the
// answer.
type PasskeyChallenge struct {
	Challenge string `json:"challenge"`
	Options   any    `json:"options"`
}

// PasskeyAnswer is the browser's answer: the credential as JSON, and the
// challenge it answers.
type PasskeyAnswer struct {
	Challenge  string          `json:"challenge"`
	Credential json.RawMessage `json:"credential"`
}

// SecondFactorError is ErrCodeRequired with what the account can confirm
// a sign-in with: a code, a passkey, or either.
type SecondFactorError struct {
	TOTP, Passkey bool
	userID        string
}

func (e *SecondFactorError) Error() string {
	switch {
	case e.TOTP && e.Passkey:
		return "enter the code from your authenticator app, or use your passkey"
	case e.Passkey:
		return "confirm with your passkey"
	}
	return ErrCodeRequired.Error()
}

func (e *SecondFactorError) Unwrap() error { return ErrCodeRequired }

// PasskeysAvailable reports whether passkeys can work for a dashboard at
// base: a domain name over HTTPS, or localhost.
func PasskeysAvailable(base string) bool {
	_, err := relyingParty(base)
	return err == nil
}

// madeAt reports whether a passkey was made at the host of base, the only one
// where it works; known is false for one that does not say where.
func madeAt(c webauthn.Credential, base string) (here, known bool) {
	var made struct {
		Origin string `json:"origin"`
	}
	if json.Unmarshal(c.Attestation.ClientDataJSON, &made) != nil {
		return false, false
	}
	at, err := url.Parse(made.Origin)
	u, berr := url.Parse(base)
	if err != nil || berr != nil || at.Hostname() == "" {
		return false, false
	}
	return strings.EqualFold(at.Hostname(), u.Hostname()), true
}

func relyingParty(base string) (*webauthn.WebAuthn, error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return nil, ErrPasskeysUnavailable
	}
	host := u.Hostname()
	local := host == "localhost" || strings.HasSuffix(host, ".localhost")
	if net.ParseIP(host) != nil || !strings.Contains(host, ".") && !local || u.Scheme != "https" && !local {
		return nil, ErrPasskeysUnavailable
	}
	return webauthn.New(&webauthn.Config{RPID: host, RPDisplayName: "DokForge", RPOrigins: []string{u.Scheme + "://" + u.Host}})
}

// passkeyUser is a member as the WebAuthn library sees them.
type passkeyUser struct {
	u     state.User
	creds []webauthn.Credential
}

func (p passkeyUser) WebAuthnID() []byte                         { return []byte(p.u.ID) }
func (p passkeyUser) WebAuthnName() string                       { return p.u.Email }
func (p passkeyUser) WebAuthnDisplayName() string                { return p.u.Email }
func (p passkeyUser) WebAuthnCredentials() []webauthn.Credential { return p.creds }

func (s *Service) passkeyUser(ctx context.Context, u state.User) (passkeyUser, error) {
	keys, err := s.store.ListPasskeys(ctx, u.ID)
	if err != nil {
		return passkeyUser{}, err
	}
	pu := passkeyUser{u: u}
	for _, k := range keys {
		var c webauthn.Credential
		if err := json.Unmarshal(k.Credential, &c); err != nil {
			return passkeyUser{}, fmt.Errorf("passkey %s: %w", k.Key, err)
		}
		pu.creds = append(pu.creds, c)
	}
	return pu, nil
}

// remember keeps a ceremony for its answer.
func (s *Service) remember(f passkeyFlow, options any) (PasskeyChallenge, error) {
	id, err := newSecret()
	if err != nil {
		return PasskeyChallenge{}, err
	}
	now := s.now()
	f.expires = now.Add(passkeyFlowTTL)
	s.pk.mu.Lock()
	defer s.pk.mu.Unlock()
	if s.pk.flows == nil {
		s.pk.flows = map[string]passkeyFlow{}
	}
	if f.from == "" {
		f.from = "user:" + f.userID
	}
	makeRoom(s.pk.flows, now, f.from, func(f passkeyFlow) (string, time.Time) { return f.from, f.expires })
	s.pk.flows[id] = f
	return PasskeyChallenge{Challenge: id, Options: options}, nil
}

// recall takes a ceremony back, once.
func (s *Service) recall(id, kind, base string) (passkeyFlow, error) {
	s.pk.mu.Lock()
	f, ok := s.pk.flows[id]
	delete(s.pk.flows, id)
	s.pk.mu.Unlock()
	if !ok || f.kind != kind || f.base != base || !s.now().Before(f.expires) {
		return passkeyFlow{}, fmt.Errorf("%w: it took too long; try again", ErrBadPasskey)
	}
	return f, nil
}

// BeginPasskeyLogin starts a sign-in with a passkey alone: the browser
// offers the passkeys it has for this site.
func (s *Service) BeginPasskeyLogin(base string, c Client) (PasskeyChallenge, error) {
	rp, err := relyingParty(base)
	if err != nil {
		return PasskeyChallenge{}, err
	}
	opts, data, err := rp.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return PasskeyChallenge{}, err
	}
	return s.remember(passkeyFlow{kind: flowLogin, from: Network(c.Address), base: base, data: *data}, opts)
}

// FinishPasskeyLogin checks the passkey and starts a session. A passkey
// with user verification is two factors, so no code follows, and it works
// when the team requires single sign-on.
func (s *Service) FinishPasskeyLogin(ctx context.Context, a PasskeyAnswer, base string, c Client) (NewSession, error) {
	undo, err := s.attempt(addressLimit(c))
	if err != nil {
		return NewSession{}, err
	}
	u, err := s.checkPasskey(ctx, a, flowLogin, base, "")
	if err != nil {
		return NewSession{}, err
	}
	undo()
	s.log.Info("signed in", "email", u.Email, "method", "passkey", "address", c.Address)
	return s.startSession(ctx, u, c, state.SignInPasskey)
}

// BeginSecondFactorPasskey starts confirming a password sign-in with one
// of the account's passkeys, after Login failed with e.
func (s *Service) BeginSecondFactorPasskey(ctx context.Context, e *SecondFactorError, base string) (PasskeyChallenge, error) {
	if e == nil || !e.Passkey {
		return PasskeyChallenge{}, ErrPasskeysUnavailable
	}
	rp, err := relyingParty(base)
	if err != nil {
		return PasskeyChallenge{}, err
	}
	u, err := s.store.UserByID(ctx, e.userID)
	if err != nil {
		return PasskeyChallenge{}, err
	}
	pu, err := s.passkeyUser(ctx, u)
	if err != nil {
		return PasskeyChallenge{}, err
	}
	if len(pu.creds) > 0 {
		pu.creds = slices.DeleteFunc(pu.creds, func(c webauthn.Credential) bool {
			here, known := madeAt(c, base)
			return known && !here
		})
		if len(pu.creds) == 0 {
			return PasskeyChallenge{}, ErrPasskeyElsewhere
		}
	}
	opts, data, err := rp.BeginLogin(pu, webauthn.WithUserVerification(protocol.VerificationPreferred))
	if err != nil {
		return PasskeyChallenge{}, err
	}
	return s.remember(passkeyFlow{kind: flowSecond, userID: u.ID, base: base, data: *data}, opts)
}

// PasskeyHome is the first of the dashboard's addresses at which the account
// of a sign-in that stopped at e has a passkey, or "".
func (s *Service) PasskeyHome(ctx context.Context, e *SecondFactorError, urls []string) string {
	u, err := s.store.UserByID(ctx, e.userID)
	if err != nil {
		return ""
	}
	pu, err := s.passkeyUser(ctx, u)
	if err != nil {
		return ""
	}
	for _, at := range urls {
		if slices.ContainsFunc(pu.creds, func(c webauthn.Credential) bool { here, _ := madeAt(c, at); return here }) {
			return at
		}
	}
	return ""
}

// LoginWithPasskey checks an email and password, then one of the
// account's passkeys in place of the code, and starts a session.
func (s *Service) LoginWithPasskey(ctx context.Context, email, password string, a PasskeyAnswer, base string, c Client) (NewSession, error) {
	u, err := s.check(ctx, email, password, c)
	if err != nil {
		return NewSession{}, err
	}
	if err := s.passwordAllowed(u); err != nil {
		return NewSession{}, err
	}
	undo, err := s.attemptAs(ctx, u.Email, codeLimit(u), c)
	if err != nil {
		return NewSession{}, err
	}
	if _, err := s.checkPasskey(ctx, a, flowSecond, base, u.ID); err != nil {
		return NewSession{}, err
	}
	undo()
	s.log.Info("signed in", "email", u.Email, "method", "password and passkey", "address", c.Address)
	return s.startSession(ctx, u, c, state.SignInPassword)
}

// checkPasskey checks an answer to a sign-in ceremony and saves the
// passkey's new signature count. userID, if set, is whose passkey it
// must be.
func (s *Service) checkPasskey(ctx context.Context, a PasskeyAnswer, kind, base, userID string) (state.User, error) {
	f, err := s.recall(a.Challenge, kind, base)
	if err != nil {
		return state.User{}, err
	}
	rp, err := relyingParty(base)
	if err != nil {
		return state.User{}, err
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(a.Credential)
	if err != nil {
		return state.User{}, fmt.Errorf("%w: %v", ErrBadPasskey, err)
	}
	var who state.User
	find := func(rawID, userHandle []byte) (webauthn.User, error) {
		k, err := s.store.Passkey(ctx, rawID)
		if err != nil {
			return nil, err
		}
		if len(userHandle) > 0 && !bytes.Equal(userHandle, []byte(k.UserID)) || userID != "" && k.UserID != userID {
			return nil, ErrBadPasskey
		}
		u, err := s.store.UserByID(ctx, k.UserID)
		if err != nil {
			return nil, err
		}
		who = u
		return s.passkeyUser(ctx, u)
	}
	var cred *webauthn.Credential
	if kind == flowLogin {
		_, cred, err = rp.ValidatePasskeyLogin(find, f.data, parsed)
	} else {
		var pu webauthn.User
		if pu, err = find(parsed.RawID, parsed.Response.UserHandle); err == nil {
			cred, err = rp.ValidateLogin(pu, f.data, parsed)
		}
	}
	if err != nil {
		s.log.Info("passkey refused", "err", err)
		return state.User{}, ErrBadPasskey
	}
	if cred.Authenticator.CloneWarning {
		s.log.Warn("passkey refused: its signature count went back, so it may be cloned", "email", who.Email)
		return state.User{}, ErrBadPasskey
	}
	raw, err := json.Marshal(cred)
	if err != nil {
		return state.User{}, err
	}
	if err := s.store.UsePasskey(ctx, cred.ID, raw, s.now()); err != nil {
		return state.User{}, err
	}
	return who, nil
}

// fresh checks a request's session signed in recently, for a change to
// how its member signs in.
func (s *Service) fresh(u state.User) error {
	if u.SignedInAt == nil || u.SignInMethod == state.SignInToken || s.now().Sub(*u.SignedInAt) > freshSignIn {
		return ErrReauthRequired
	}
	return nil
}

// BeginPasskeyRegistration starts adding a passkey to u's account.
func (s *Service) BeginPasskeyRegistration(ctx context.Context, u state.User, base string) (PasskeyChallenge, error) {
	if err := s.fresh(u); err != nil {
		return PasskeyChallenge{}, err
	}
	rp, err := relyingParty(base)
	if err != nil {
		return PasskeyChallenge{}, err
	}
	pu, err := s.passkeyUser(ctx, u)
	if err != nil {
		return PasskeyChallenge{}, err
	}
	if len(pu.creds) >= maxPasskeys {
		return PasskeyChallenge{}, fmt.Errorf("%w: an account has at most %d passkeys", state.ErrInvalid, maxPasskeys)
	}
	exclude := make([]protocol.CredentialDescriptor, 0, len(pu.creds))
	for _, c := range pu.creds {
		exclude = append(exclude, c.Descriptor())
	}
	opts, data, err := rp.BeginRegistration(pu,
		webauthn.WithResidentKeyRequirement(protocol.ResidentKeyRequirementRequired),
		webauthn.WithExclusions(exclude),
		webauthn.WithConveyancePreference(protocol.PreferNoAttestation))
	if err != nil {
		return PasskeyChallenge{}, err
	}
	return s.remember(passkeyFlow{kind: flowRegister, userID: u.ID, base: base, data: *data}, opts)
}

// FinishPasskeyRegistration checks the new passkey and saves it as name.
func (s *Service) FinishPasskeyRegistration(ctx context.Context, u state.User, a PasskeyAnswer, name, base string) (state.Passkey, error) {
	if err := s.fresh(u); err != nil {
		return state.Passkey{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "Passkey"
	}
	if len(name) > 60 {
		return state.Passkey{}, fmt.Errorf("%w: the name is at most 60 characters", state.ErrInvalid)
	}
	f, err := s.recall(a.Challenge, flowRegister, base)
	if err != nil {
		return state.Passkey{}, err
	}
	if f.userID != u.ID {
		return state.Passkey{}, ErrBadPasskey
	}
	rp, err := relyingParty(base)
	if err != nil {
		return state.Passkey{}, err
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(a.Credential)
	if err != nil {
		return state.Passkey{}, fmt.Errorf("%w: %v", ErrBadPasskey, err)
	}
	pu, err := s.passkeyUser(ctx, u)
	if err != nil {
		return state.Passkey{}, err
	}
	cred, err := rp.CreateCredential(pu, f.data, parsed)
	if err != nil {
		s.log.Info("new passkey refused", "email", u.Email, "err", err)
		return state.Passkey{}, ErrBadPasskey
	}
	raw, err := json.Marshal(cred)
	if err != nil {
		return state.Passkey{}, err
	}
	k, err := s.store.AddPasskey(ctx, state.Passkey{ID: cred.ID, UserID: u.ID, Name: name, Credential: raw, CreatedAt: s.now()})
	if err == nil {
		s.log.Info("passkey added", "email", u.Email, "name", name)
	}
	return k, err
}

// ListPasskeys lists u's passkeys.
func (s *Service) ListPasskeys(ctx context.Context, u state.User) ([]state.Passkey, error) {
	return s.store.ListPasskeys(ctx, u.ID)
}

// RemovePasskey removes one of u's passkeys, named by its key. It keeps
// the last way in of a member whose password no longer works.
func (s *Service) RemovePasskey(ctx context.Context, u state.User, key string) error {
	if err := s.fresh(u); err != nil {
		return err
	}
	id, err := base64.RawURLEncoding.DecodeString(key)
	if err != nil {
		return state.ErrNotFound
	}
	if u.Passkeys == 1 && len(u.SSO) == 0 && s.RequireSSO() && u.Role != state.RoleOwner {
		return fmt.Errorf("%w: this passkey is your only way to sign in while the team requires single sign-on", state.ErrConflict)
	}
	if err := s.store.DeletePasskey(ctx, u.ID, id); err != nil {
		return err
	}
	s.log.Info("passkey removed", "email", u.Email)
	return nil
}
