package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/Slipway/internal/state"
)

var (
	// ErrInvalidCredentials is returned for a wrong email or password, or a
	// session or token that does not exist or has ended. The causes are not
	// told apart.
	ErrInvalidCredentials = errors.New("wrong email or password")
	// ErrUnauthenticated is returned for a session or token that does not
	// exist or has ended.
	ErrUnauthenticated = errors.New("sign in first")
	// ErrRateLimited is returned after too many failed sign-ins.
	ErrRateLimited = errors.New("too many failed sign-ins; wait a few minutes and try again")
	// ErrSetupDone is returned by Setup once an account exists.
	ErrSetupDone = errors.New("this server already has an account; sign in instead")
	// ErrBadSetupCode is returned by Setup for a wrong setup code.
	ErrBadSetupCode = errors.New("wrong setup code; it is in slipd's log")
)

// Session lifetimes (ADR-008).
const (
	SessionLifetime = 30 * 24 * time.Hour
	SessionIdle     = 7 * 24 * time.Hour
)

// Store is the part of the state store that sign-in needs.
type Store interface {
	CountUsers(ctx context.Context) (int, error)
	CreateUser(ctx context.Context, u state.User, onlyFirst bool) (state.User, error)
	UserByEmail(ctx context.Context, email string) (state.User, error)
	SetPassword(ctx context.Context, email, hash string) (state.User, error)
	EnableTOTP(ctx context.Context, userID string, secret []byte, step int64, recovery [][]byte) error
	DisableTOTP(ctx context.Context, userID string) error
	UseTOTPStep(ctx context.Context, userID string, step int64) (bool, error)
	UseRecoveryCode(ctx context.Context, userID string, hash []byte) (bool, error)
	SetRecoveryCodes(ctx context.Context, userID string, hashes [][]byte) error
	CountRecoveryCodes(ctx context.Context, userID string) (int, error)
	CreateSession(ctx context.Context, sess state.Session) error
	SessionUser(ctx context.Context, id []byte, now time.Time, idle time.Duration) (state.User, state.Session, error)
	DeleteSession(ctx context.Context, id []byte) error
	CreateAPIToken(ctx context.Context, t state.APIToken) (state.APIToken, error)
	TokenUser(ctx context.Context, hash []byte, now time.Time) (state.User, state.APIToken, error)
	ListAPITokens(ctx context.Context, userID string) ([]state.APIToken, error)
	DeleteAPIToken(ctx context.Context, userID, id string) error
	RenewAPIToken(ctx context.Context, key, family []byte, client string, next state.Renewal, now time.Time) (state.APIToken, error)
	SSOProviders(ctx context.Context) ([]state.SSOProvider, error)
	SSOProvider(ctx context.Context, id string) (state.SSOProvider, error)
	SaveSSOProvider(ctx context.Context, p state.SSOProvider) error
	DeleteSSOProvider(ctx context.Context, id string) error
	UserByIdentity(ctx context.Context, provider, subject, email string, now time.Time) (state.User, error)
	LinkIdentity(ctx context.Context, id state.Identity) error
	AddPasskey(ctx context.Context, p state.Passkey) (state.Passkey, error)
	ListPasskeys(ctx context.Context, userID string) ([]state.Passkey, error)
	Passkey(ctx context.Context, id []byte) (state.Passkey, error)
	UsePasskey(ctx context.Context, id, credential []byte, now time.Time) error
	DeletePasskey(ctx context.Context, userID string, id []byte) error
	DeletePasskeys(ctx context.Context, userID string) error
	MemberStore
}

// Client describes where a sign-in comes from.
type Client struct {
	Address   string
	UserAgent string
}

// NewSession is a session that was just made; Cookie goes to the browser.
type NewSession struct {
	User      state.User
	Cookie    string
	ExpiresAt time.Time
}

// NewToken is an API token that was just made; Secret is shown once.
type NewToken struct {
	state.APIToken
	Secret string `json:"token"`
}

// Service signs people in and checks sessions and tokens.
type Service struct {
	store Store
	log   *slog.Logger
	now   func() time.Time

	mu          sync.Mutex
	setupCode   string // empty once an account exists
	requireTOTP bool   // the team's rules, kept here so requests need no query
	requireSSO  bool
	failures    map[string][]time.Time
	// OnSetupDone, if set, runs once the first account exists.
	OnSetupDone func()

	// HTTP makes requests to single sign-on providers; nil uses a client
	// with a timeout. GoogleIssuer, GitHubURL and GitHubAPI point at
	// stand-ins for Google and GitHub in tests.
	HTTP                               *http.Client
	GoogleIssuer, GitHubURL, GitHubAPI string
	// AITools fetches what an AI tool says about itself; nil uses a client
	// that reaches only public addresses.
	AITools *http.Client

	sso ssoState
	pk  passkeyState
	ai  aiState

	// hashing bounds how many argon2id hashes run at once (64 MiB each).
	hashing chan struct{}
	// dummy is a hash to check against for an unknown email, so a wrong
	// email takes as long as a wrong password.
	dummy string
}

// Limits on failed sign-ins (ADR-008).
const (
	maxFailures   = 10
	failureWindow = 15 * time.Minute
)

// New returns a Service. If there is no account yet it makes a setup code
// and logs it: whoever can read slipd's log can make the first account.
func New(ctx context.Context, store Store, log *slog.Logger) (*Service, error) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	dummy, err := HashPassword("not a password anybody has")
	if err != nil {
		return nil, err
	}
	s := &Service{store: store, log: log, now: time.Now, failures: map[string][]time.Time{},
		hashing: make(chan struct{}, 4), dummy: dummy}
	team, err := store.TeamSettings(ctx)
	if err != nil {
		return nil, err
	}
	s.requireTOTP, s.requireSSO = team.RequireTOTP, team.RequireSSO
	n, err := store.CountUsers(ctx)
	if err != nil {
		return nil, err
	}
	if n == 0 {
		code, err := newSetupCode()
		if err != nil {
			return nil, err
		}
		s.setupCode = code
		log.Warn("no account yet: open the dashboard and enter this setup code, or run slipd admin create",
			"setup_code", s.setupCode)
	}
	return s, nil
}

// SetupCode returns the code that makes the first account, or "" once one
// exists.
func (s *Service) SetupCode() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setupCode
}

// SetupNeeded reports whether the server has no account yet.
func (s *Service) SetupNeeded() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setupCode != ""
}

func (s *Service) hash(password string) (string, error) {
	s.hashing <- struct{}{}
	defer func() { <-s.hashing }()
	return HashPassword(password)
}

func (s *Service) verify(hash, password string) bool {
	s.hashing <- struct{}{}
	defer func() { <-s.hashing }()
	ok, err := VerifyPassword(hash, password)
	if err != nil {
		s.log.Warn("cannot check a password hash", "err", err)
	}
	return ok
}

// limited reports whether a key has failed too often, forgetting old
// failures.
func (s *Service) limited(keys ...string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	cutoff := s.now().Add(-failureWindow)
	limited := false
	for _, k := range keys {
		kept := s.failures[k][:0]
		for _, t := range s.failures[k] {
			if t.After(cutoff) {
				kept = append(kept, t)
			}
		}
		if len(kept) == 0 {
			delete(s.failures, k)
		} else {
			s.failures[k] = kept
		}
		if len(kept) >= maxFailures {
			limited = true
		}
	}
	// Bound memory when many addresses fail.
	if len(s.failures) > 100_000 {
		s.failures = map[string][]time.Time{}
	}
	return limited
}

func (s *Service) fail(keys ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range keys {
		s.failures[k] = append(s.failures[k], s.now())
	}
}

func limitKeys(email string, c Client) []string {
	return []string{"email:" + strings.ToLower(strings.TrimSpace(email)), "addr:" + c.Address}
}

// check signs a user in by email and password.
func (s *Service) check(ctx context.Context, email, password string, c Client) (state.User, error) {
	keys := limitKeys(email, c)
	if s.limited(keys...) {
		return state.User{}, ErrRateLimited
	}
	u, err := s.store.UserByEmail(ctx, email)
	switch {
	case errors.Is(err, state.ErrNotFound), err == nil && u.PasswordHash == "":
		// No such member, or one who signs in only with single sign-on or
		// a passkey: as slow as a wrong password either way.
		s.verify(s.dummy, password)
		s.fail(keys...)
		return state.User{}, ErrInvalidCredentials
	case err != nil:
		return state.User{}, err
	}
	if !s.verify(u.PasswordHash, password) {
		s.fail(keys...)
		s.log.Info("failed sign-in", "email", u.Email, "address", c.Address)
		return state.User{}, ErrInvalidCredentials
	}
	return u, nil
}

// startSession starts a session for u that signed in by method.
func (s *Service) startSession(ctx context.Context, u state.User, c Client, method string) (NewSession, error) {
	cookie, err := newSecret()
	if err != nil {
		return NewSession{}, err
	}
	now := s.now()
	sess := state.Session{ID: digest(cookie), UserID: u.ID, CreatedAt: now, LastSeenAt: now,
		ExpiresAt: now.Add(SessionLifetime), UserAgent: truncate(c.UserAgent, 300), Address: truncate(c.Address, 100), Method: method}
	if err := s.store.CreateSession(ctx, sess); err != nil {
		return NewSession{}, err
	}
	u.SignInMethod, u.SignedInAt = method, &now
	return NewSession{User: u, Cookie: cookie, ExpiresAt: sess.ExpiresAt}, nil
}

// RequireSSO reports whether the team requires single sign-on.
func (s *Service) RequireSSO() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requireSSO
}

// passwordAllowed checks u may sign in with a password: everyone may but
// when the team requires single sign-on, when only the owner may.
func (s *Service) passwordAllowed(u state.User) error {
	if s.RequireSSO() && u.Role != state.RoleOwner {
		return ErrSSORequired
	}
	return nil
}

// Login checks an email and password, and the code from an authenticator
// app when the account has two-factor sign-in on, and starts a session.
// Without the code it fails with ErrCodeRequired.
func (s *Service) Login(ctx context.Context, email, password, code string, c Client) (NewSession, error) {
	u, err := s.check(ctx, email, password, c)
	if err != nil {
		return NewSession{}, err
	}
	if err := s.passwordAllowed(u); err != nil {
		return NewSession{}, err
	}
	if err := s.secondFactor(ctx, u, code, limitKeys(email, c)); err != nil {
		return NewSession{}, err
	}
	s.log.Info("signed in", "email", u.Email, "address", c.Address)
	return s.startSession(ctx, u, c, state.SignInPassword)
}

// Setup makes the first account, given the setup code from slipd's log, and
// starts a session for it.
func (s *Service) Setup(ctx context.Context, code, email, password string, c Client) (NewSession, error) {
	s.mu.Lock()
	want := s.setupCode
	s.mu.Unlock()
	if want == "" {
		return NewSession{}, ErrSetupDone
	}
	keys := []string{"setup", "addr:" + c.Address}
	if s.limited(keys...) {
		return NewSession{}, ErrRateLimited
	}
	if subtle.ConstantTimeCompare([]byte(strings.ToUpper(strings.TrimSpace(code))), []byte(want)) != 1 {
		s.fail(keys...)
		return NewSession{}, ErrBadSetupCode
	}
	u, err := s.CreateUser(ctx, email, password, true)
	if err != nil {
		return NewSession{}, err
	}
	return s.startSession(ctx, u, c, state.SignInPassword)
}

// CreateUser makes an account. With onlyFirst it fails unless there is none.
func (s *Service) CreateUser(ctx context.Context, email, password string, onlyFirst bool) (state.User, error) {
	if _, err := state.NormalizeEmail(email); err != nil {
		return state.User{}, err
	}
	hash, err := s.hash(password)
	if err != nil {
		return state.User{}, fmt.Errorf("%w: %w", state.ErrInvalid, err)
	}
	u, err := s.store.CreateUser(ctx, state.User{Email: email, PasswordHash: hash, Role: state.RoleOwner, CreatedAt: s.now()}, onlyFirst)
	if errors.Is(err, state.ErrConflict) && onlyFirst {
		return state.User{}, ErrSetupDone
	}
	if err != nil {
		return state.User{}, err
	}
	s.mu.Lock()
	wasSetup := s.setupCode != ""
	s.setupCode = ""
	done := s.OnSetupDone
	s.mu.Unlock()
	if wasSetup && done != nil {
		done()
	}
	s.log.Info("account created", "email", u.Email)
	return u, nil
}

// SetPassword gives an account a new password, ending its sessions and
// tokens.
func (s *Service) SetPassword(ctx context.Context, email, password string) (state.User, error) {
	hash, err := s.hash(password)
	if err != nil {
		return state.User{}, fmt.Errorf("%w: %w", state.ErrInvalid, err)
	}
	return s.store.SetPassword(ctx, email, hash)
}

// Logout ends a session.
func (s *Service) Logout(ctx context.Context, cookie string) error {
	return s.store.DeleteSession(ctx, digest(cookie))
}

// FromSession returns the user a session cookie belongs to.
func (s *Service) FromSession(ctx context.Context, cookie string) (state.User, error) {
	if cookie == "" || len(cookie) > 100 {
		return state.User{}, ErrUnauthenticated
	}
	u, _, err := s.store.SessionUser(ctx, digest(cookie), s.now(), SessionIdle)
	if errors.Is(err, state.ErrNotFound) {
		return state.User{}, ErrUnauthenticated
	}
	return u, err
}

// FromToken returns the user an API token belongs to, and the token.
func (s *Service) FromToken(ctx context.Context, secret string) (state.User, state.APIToken, error) {
	if !strings.HasPrefix(secret, TokenPrefix) || len(secret) > 100 {
		return state.User{}, state.APIToken{}, ErrUnauthenticated
	}
	u, t, err := s.store.TokenUser(ctx, digest(secret), s.now())
	if errors.Is(err, state.ErrNotFound) {
		return state.User{}, state.APIToken{}, ErrUnauthenticated
	}
	return u, t, err
}

// TokenSpec says what a new API token is called and how far it reaches.
type TokenSpec struct {
	Name string
	// ReadOnly limits it to what a Viewer can do.
	ReadOnly bool
	// Projects, when set, limits it to these projects.
	Projects []string
	// ExpiresIn, when set, is how long it works.
	ExpiresIn time.Duration
}

// MaxTokenLife bounds ExpiresIn.
const MaxTokenLife = 10 * 365 * 24 * time.Hour

// CreateToken makes an API token for a user, no wider than the user.
func (s *Service) CreateToken(ctx context.Context, u state.User, spec TokenSpec) (NewToken, error) {
	if spec.ExpiresIn < 0 || spec.ExpiresIn > MaxTokenLife {
		return NewToken{}, fmt.Errorf("%w: a token expires within 10 years", state.ErrInvalid)
	}
	for _, p := range spec.Projects {
		if !u.CanReach(p) {
			return NewToken{}, fmt.Errorf("%w: project %s does not exist", state.ErrInvalid, p)
		}
	}
	raw, err := newSecret()
	if err != nil {
		return NewToken{}, err
	}
	secret := TokenPrefix + raw
	t := state.APIToken{UserID: u.ID, Name: spec.Name, Hash: digest(secret), Prefix: secret[:len(TokenPrefix)+6],
		CreatedAt: s.now(), ReadOnly: spec.ReadOnly, Projects: spec.Projects}
	if spec.ExpiresIn > 0 {
		at := s.now().Add(spec.ExpiresIn)
		t.ExpiresAt = &at
	}
	t, err = s.store.CreateAPIToken(ctx, t)
	if err != nil {
		return NewToken{}, err
	}
	s.log.Info("API token created", "email", u.Email, "token", t.ID, "name", t.Name)
	return NewToken{APIToken: t, Secret: secret}, nil
}

// TokenForPassword checks an email and password, and a code as Login
// does, and makes an API token, as slip login does.
func (s *Service) TokenForPassword(ctx context.Context, email, password, code, name string, c Client) (NewToken, error) {
	u, err := s.check(ctx, email, password, c)
	if err != nil {
		return NewToken{}, err
	}
	if err := s.passwordAllowed(u); err != nil {
		return NewToken{}, err
	}
	if err := s.secondFactor(ctx, u, code, limitKeys(email, c)); err != nil {
		return NewToken{}, err
	}
	if err := s.Gate(u); err != nil {
		return NewToken{}, fmt.Errorf("%w: sign in to the dashboard to do that, then run slip login again", err)
	}
	return s.CreateToken(ctx, u, TokenSpec{Name: name})
}

// ListTokens lists a user's API tokens.
func (s *Service) ListTokens(ctx context.Context, u state.User) ([]state.APIToken, error) {
	list, err := s.store.ListAPITokens(ctx, u.ID)
	// An AI tool nobody used for long is signed out.
	return slices.DeleteFunc(list, func(t state.APIToken) bool { return t.RenewBy != nil && !s.now().Before(*t.RenewBy) }), err
}

// RevokeToken deletes one of a user's API tokens.
func (s *Service) RevokeToken(ctx context.Context, u state.User, id string) error {
	err := s.store.DeleteAPIToken(ctx, u.ID, id)
	if err == nil {
		s.log.Info("API token revoked", "email", u.Email, "token", id)
	}
	return err
}

// truncate shortens s to at most n bytes of valid UTF-8.
func truncate(s string, n int) string {
	if len(s) > n {
		s = s[:n]
	}
	return strings.ToValidUTF8(s, "")
}

// setupAlphabet leaves out letters and digits that are easy to confuse.
const setupAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

// newSetupCode returns a code such as K7QXM-3RTZP: 50 bits, easy to type.
func newSetupCode() (string, error) {
	b := make([]byte, 10)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	out := make([]byte, 0, 11)
	for i, c := range b {
		if i == 5 {
			out = append(out, '-')
		}
		out = append(out, setupAlphabet[int(c)%len(setupAlphabet)])
	}
	return string(out), nil
}
