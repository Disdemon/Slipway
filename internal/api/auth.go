package api

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Disdemon/DokForge/internal/auth"
	"github.com/Disdemon/DokForge/internal/mcpserver"
	"github.com/Disdemon/DokForge/internal/state"
)

// Authenticator signs people in and checks sessions and API tokens
// (ADR-008). *auth.Service implements it.
type Authenticator interface {
	SetupNeeded() bool
	Setup(ctx context.Context, code, email, password string, c auth.Client) (auth.NewSession, error)
	Login(ctx context.Context, email, password, code string, c auth.Client) (auth.NewSession, error)
	Logout(ctx context.Context, cookie string) error
	FromSession(ctx context.Context, cookie string) (state.User, error)
	FromToken(ctx context.Context, secret string) (state.User, state.APIToken, error)
	CreateToken(ctx context.Context, u state.User, spec auth.TokenSpec) (auth.NewToken, error)
	TokenForPassword(ctx context.Context, email, password, code, name string, c auth.Client) (auth.NewToken, error)
	NewTOTP(u state.User, host string) (auth.TOTPSetup, error)
	EnableTOTP(ctx context.Context, u state.User, secret, code string) ([]string, error)
	DisableTOTP(ctx context.Context, u state.User, password, code string, c auth.Client) error
	NewRecoveryCodes(ctx context.Context, u state.User, password, code string, c auth.Client) ([]string, error)
	TOTPStatus(ctx context.Context, u state.User) (auth.TOTPStatus, error)
	Gate(u state.User) error
	RequireTOTP() bool
	TeamSettings(ctx context.Context) (state.TeamSettings, error)
	SetTeamSettings(ctx context.Context, actor state.User, t state.TeamSettings) (state.TeamSettings, error)
	ListMembers(ctx context.Context) ([]state.User, error)
	AddMember(ctx context.Context, actor state.User, m auth.NewMember) (state.User, error)
	UpdateMember(ctx context.Context, actor state.User, id string, m state.MemberUpdate) (state.User, error)
	ResetMemberPassword(ctx context.Context, actor state.User, id, password string) (state.User, error)
	ResetMemberTOTP(ctx context.Context, actor state.User, id string) error
	RemoveMember(ctx context.Context, actor state.User, id string) error
	ChangePassword(ctx context.Context, u state.User, current, password, cookie string, c auth.Client) (state.User, error)
	ListTokens(ctx context.Context, u state.User) ([]state.APIToken, error)
	RevokeToken(ctx context.Context, u state.User, id string) error
	SSOAuthenticator
	AIAuthenticator
}

const (
	// SessionCookie holds a dashboard session.
	SessionCookie = "dokforge_session"
	// RequestHeader must be on every request that changes something and
	// signs in with a cookie, and on sign-in itself. Browsers send a custom
	// header cross-site only after a CORS preflight, which dokd refuses.
	RequestHeader = "X-Dokforge-Request"
)

type principalKey struct{}

// principal is who made a request.
type principal struct {
	User state.User
	// Token is set when the request used an API token.
	Token *state.APIToken
	// Cookie is set when it used a session.
	Cookie string
}

func principalFrom(ctx context.Context) principal {
	p, _ := ctx.Value(principalKey{}).(principal)
	return p
}

func clientOf(r *http.Request) auth.Client {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return auth.Client{Address: host, UserAgent: r.UserAgent()}
}

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// sameOrigin checks a browser request comes from dokd's own pages: it
// carries the custom header, and its Origin, if any, is this host.
func sameOrigin(r *http.Request) bool {
	if r.Header.Get(RequestHeader) != "1" {
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	return err == nil && strings.EqualFold(u.Host, r.Host)
}

// authed wraps a handler that needs a signed-in user.
func (s *server) authed(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := s.authenticate(r)
		switch {
		case errors.Is(err, errForgery):
			writeError(w, http.StatusForbidden, err.Error())
			return
		case errors.Is(err, errOnlyMCP):
			writeError(w, http.StatusForbidden, err.Error())
			return
		case errors.Is(err, auth.ErrUnauthenticated):
			writeError(w, http.StatusUnauthorized, "sign in first: dok login, or open the dashboard")
			return
		case err != nil:
			s.fail(w, err)
			return
		}
		noHurry(w)
		ctx := context.WithValue(r.Context(), principalKey{}, p)
		// Who the changes this request makes are by, on the timeline.
		by := actorName(p)
		if askedFor(ctx) {
			by = askedBy(by)
		}
		ctx = state.WithActor(ctx, state.Actor{Name: by, Address: clientOf(r).Address})
		h(w, r.WithContext(ctx))
	}
}

var (
	errForgery = errors.New("cross-site request refused")
	// An AI tool keeps to the MCP server, whose tools follow the rules for
	// what an AI may change without asking (ADR-106).
	errOnlyMCP = errors.New("an AI tool's sign-in works only for the MCP server, at " + mcpserver.Path)
)

// actorName names who a request is by, as the audit log and the timeline
// do.
func actorName(p principal) string {
	if p.Token != nil {
		return state.ActorLabel(state.ActorToken, p.User.Email, p.Token.Name)
	}
	return p.User.Email
}

func (s *server) authenticate(r *http.Request) (principal, error) {
	if h := r.Header.Get("Authorization"); h != "" {
		secret, ok := strings.CutPrefix(h, "Bearer ")
		if !ok {
			return principal{}, auth.ErrUnauthenticated
		}
		u, t, err := s.auth.FromToken(r.Context(), strings.TrimSpace(secret))
		if err != nil {
			return principal{}, err
		}
		if t.App && !mcpserver.InProcess(r.Context()) {
			return principal{}, errOnlyMCP
		}
		// A narrower token makes a narrower member: every check after this
		// sees only what the token may do.
		nu := t.Narrow(u)
		nu.SignInMethod, nu.SignedInAt = state.SignInToken, nil
		return principal{User: nu, Token: &t}, nil
	}
	c, err := r.Cookie(SessionCookie)
	if err != nil {
		return principal{}, auth.ErrUnauthenticated
	}
	if !safeMethod(r.Method) && !sameOrigin(r) {
		return principal{}, errForgery
	}
	u, err := s.auth.FromSession(r.Context(), c.Value)
	if err != nil {
		return principal{}, err
	}
	return principal{User: u, Cookie: c.Value}, nil
}

func secureRequest(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, value string, expires time.Time) {
	c := &http.Cookie{Name: SessionCookie, Value: value, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode,
		Secure: secureRequest(r)}
	if value == "" {
		c.MaxAge = -1
	} else {
		c.Expires = expires
	}
	http.SetCookie(w, c)
}

// authFail maps a sign-in error to an HTTP status.
func (s *server) authFail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, auth.ErrCodeRequired):
		// The password was right; ask for the code, or a passkey, and send
		// both again.
		body := map[string]any{"error": err.Error(), "totp_required": true}
		var sf *auth.SecondFactorError
		if errors.As(err, &sf) {
			body["totp_required"], body["passkey_required"] = sf.TOTP, sf.Passkey
		}
		writeJSON(w, http.StatusUnauthorized, body)
	case errors.Is(err, auth.ErrSSORequired):
		writeJSON(w, http.StatusForbidden, map[string]any{"error": err.Error(), "sso_required": true})
	case errors.Is(err, auth.ErrInvalidCredentials), errors.Is(err, auth.ErrBadSetupCode), errors.Is(err, auth.ErrBadCode):
		writeError(w, http.StatusUnauthorized, err.Error())
	case errors.Is(err, auth.ErrRateLimited):
		w.Header().Set("Retry-After", "900")
		writeError(w, http.StatusTooManyRequests, err.Error())
	case errors.Is(err, auth.ErrForbidden):
		writeError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, auth.ErrSetupDone):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, auth.ErrMustChangePassword), errors.Is(err, auth.ErrTOTPSetupRequired):
		writeError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, state.ErrInvalid):
		writeError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), "invalid: "))
	case errors.Is(err, state.ErrConflict):
		writeError(w, http.StatusConflict, strings.TrimPrefix(err.Error(), "conflict: "))
	case errors.Is(err, state.ErrNotFound):
		writeError(w, http.StatusNotFound, "no such token")
	default:
		s.fail(w, err)
	}
}

// SessionResponse is GET /api/v1/auth/session: who is signed in, or, when
// nobody is, whether the server still needs its first account.
type SessionResponse struct {
	User        *state.User `json:"user,omitempty"`
	SetupNeeded bool        `json:"setup_needed"`
	// TOTPSetupRequired: the team requires two-factor sign-in and the user
	// has not set it up, so that comes first.
	TOTPSetupRequired bool   `json:"totp_setup_required,omitempty"`
	Error             string `json:"error,omitempty"`
	// SignIn, when nobody is signed in, lists the ways in besides a
	// password.
	SignIn *SignInOptions `json:"sign_in,omitempty"`
	// Brand is the name and look of the dashboard, signed in or not.
	Brand *state.Brand `json:"brand,omitempty"`
}

func (s *server) sessionView(u state.User) SessionResponse {
	gate := s.auth.Gate(u)
	// A temporary password matters only to a session that used it.
	u.MustChangePassword = errors.Is(gate, auth.ErrMustChangePassword)
	return SessionResponse{User: &u, TOTPSetupRequired: errors.Is(gate, auth.ErrTOTPSetupRequired)}
}

func (s *server) session(w http.ResponseWriter, r *http.Request) {
	brand, err := s.cp.Brand(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	p, err := s.authenticate(r)
	if errors.Is(err, errOnlyMCP) {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	if err != nil {
		if !errors.Is(err, auth.ErrUnauthenticated) && !errors.Is(err, errForgery) {
			s.fail(w, err)
			return
		}
		writeJSON(w, http.StatusUnauthorized, SessionResponse{SetupNeeded: s.auth.SetupNeeded(), Error: "sign in first",
			SignIn: s.signInOptions(r), Brand: &brand})
		return
	}
	view := s.sessionView(p.User)
	view.Brand = &brand
	writeJSON(w, http.StatusOK, view)
}

// LoginRequest is the body of POST /api/v1/auth/login. Code is the
// authenticator app's code, or a recovery code, for an account with
// two-factor sign-in on; without it the answer is 401 with totp_required.
type LoginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	Code     string `json:"code,omitempty"`
	// Passkey confirms the sign-in in place of Code, answering the
	// challenge the 401 gave.
	Passkey *auth.PasskeyAnswer `json:"passkey,omitempty"`
}

// SetupRequest is the body of POST /api/v1/auth/setup.
type SetupRequest struct {
	Code     string `json:"code"`
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		writeError(w, http.StatusForbidden, errForgery.Error())
		return
	}
	var req LoginRequest
	if !decodeStrict(w, r, &req, 8<<10) {
		return
	}
	var ns auth.NewSession
	var err error
	if req.Passkey != nil {
		ns, err = s.auth.LoginWithPasskey(r.Context(), req.Email, req.Password, *req.Passkey, s.base(r), clientOf(r))
	} else {
		ns, err = s.auth.Login(r.Context(), req.Email, req.Password, req.Code, clientOf(r))
	}
	var sf *auth.SecondFactorError
	if errors.As(err, &sf) && sf.Passkey && s.atBase(r) {
		// Offer the account's passkeys along with asking for the code.
		ch, cerr := s.auth.BeginSecondFactorPasskey(r.Context(), sf, s.base(r))
		if cerr == nil {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": err.Error(), "totp_required": sf.TOTP,
				"passkey_required": true, "passkey": ch})
			return
		}
		if errors.Is(cerr, auth.ErrPasskeyElsewhere) {
			// The password was right, so they may know where theirs works.
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": cerr.Error(), "totp_required": sf.TOTP,
				"passkey_required": true, "passkey_at": s.auth.PasskeyHome(r.Context(), sf, s.cp.OwnURLs())})
			return
		}
	}
	if err != nil {
		s.authFail(w, err)
		return
	}
	setSessionCookie(w, r, ns.Cookie, ns.ExpiresAt)
	writeJSON(w, http.StatusOK, s.sessionView(ns.User))
}

func (s *server) setup(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		writeError(w, http.StatusForbidden, errForgery.Error())
		return
	}
	var req SetupRequest
	if !decodeStrict(w, r, &req, 8<<10) {
		return
	}
	ns, err := s.auth.Setup(r.Context(), req.Code, req.Email, req.Password, clientOf(r))
	if err != nil {
		s.authFail(w, err)
		return
	}
	setSessionCookie(w, r, ns.Cookie, ns.ExpiresAt)
	writeJSON(w, http.StatusCreated, s.sessionView(ns.User))
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(SessionCookie); err == nil {
		if !sameOrigin(r) {
			writeError(w, http.StatusForbidden, errForgery.Error())
			return
		}
		if err := s.auth.Logout(r.Context(), c.Value); err != nil {
			s.fail(w, err)
			return
		}
	}
	setSessionCookie(w, r, "", time.Time{})
	w.WriteHeader(http.StatusNoContent)
}

// PasswordTokenRequest is the body of POST /api/v1/auth/tokens, which
// dok login uses to swap an email and password for an API token.
type PasswordTokenRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	// Code is as in LoginRequest.
	Code string `json:"code,omitempty"`
	Name string `json:"name"`
}

func (s *server) tokenForPassword(w http.ResponseWriter, r *http.Request) {
	var req PasswordTokenRequest
	if !decodeStrict(w, r, &req, 8<<10) {
		return
	}
	tok, err := s.auth.TokenForPassword(r.Context(), req.Email, req.Password, req.Code, req.Name, clientOf(r))
	if err != nil {
		s.authFail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, tok)
}

// CreateTokenRequest is the body of POST /api/v1/tokens. ReadOnly,
// Projects and ExpiresInDays make the token narrower than its member.
type CreateTokenRequest struct {
	Name          string   `json:"name"`
	ReadOnly      bool     `json:"read_only,omitempty"`
	Projects      []string `json:"projects,omitempty"`
	ExpiresInDays int      `json:"expires_in_days,omitempty"`
}

func (s *server) createToken(w http.ResponseWriter, r *http.Request) {
	var req CreateTokenRequest
	if !decodeStrict(w, r, &req, 8<<10) {
		return
	}
	if req.ExpiresInDays < 0 || req.ExpiresInDays > 3650 {
		writeError(w, http.StatusBadRequest, "expires_in_days is from 1 to 3650")
		return
	}
	p := principalFrom(r.Context())
	spec := auth.TokenSpec{Name: req.Name, ReadOnly: req.ReadOnly, Projects: req.Projects, ExpiresIn: time.Duration(req.ExpiresInDays) * 24 * time.Hour}
	if p.Token != nil && p.Token.Scoped() {
		// A scoped token makes tokens no wider than itself, so an agent
		// cannot mint its way out of its scope.
		spec.ReadOnly = spec.ReadOnly || p.Token.ReadOnly
		if len(p.Token.Projects) > 0 && len(spec.Projects) == 0 {
			spec.Projects = p.Token.Projects
		}
		if e := p.Token.ExpiresAt; e != nil {
			left := time.Until(*e).Truncate(time.Second)
			if spec.ExpiresIn == 0 || spec.ExpiresIn > left {
				spec.ExpiresIn = max(left, time.Second)
			}
		}
	}
	tok, err := s.auth.CreateToken(r.Context(), p.User, spec)
	if err != nil {
		s.authFail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, tok)
}

// TokenView is an API token in a list; Current marks the one the request
// used.
type TokenView struct {
	state.APIToken
	Current bool `json:"current"`
}

func (s *server) listTokens(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	tokens, err := s.auth.ListTokens(r.Context(), p.User)
	if err != nil {
		s.authFail(w, err)
		return
	}
	out := make([]TokenView, 0, len(tokens))
	for _, t := range tokens {
		out = append(out, TokenView{APIToken: t, Current: p.Token != nil && p.Token.ID == t.ID})
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": out})
}

func (s *server) revokeToken(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	id := r.PathValue("id")
	if id == "current" {
		if p.Token == nil {
			writeError(w, http.StatusBadRequest, "this request did not use an API token")
			return
		}
		id = p.Token.ID
	}
	if p.Token != nil && p.Token.Scoped() && id != p.Token.ID {
		writeError(w, http.StatusForbidden, "a scoped token can revoke only itself")
		return
	}
	if err := s.auth.RevokeToken(r.Context(), p.User, id); err != nil {
		s.authFail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
