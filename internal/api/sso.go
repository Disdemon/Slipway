package api

import (
	"cmp"
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/Disdemon/Slipway/internal/auth"
	"github.com/Disdemon/Slipway/internal/state"
)

// SSOAuthenticator signs people in with single sign-on and passkeys
// (ADR-045). *auth.Service implements it. base is the dashboard's URL,
// which providers send people back to and passkeys belong to.
type SSOAuthenticator interface {
	RequireSSO() bool
	SSOButtons(ctx context.Context) ([]auth.SSOButton, error)
	ListSSOProviders(ctx context.Context, base string) ([]auth.SSOProviderView, error)
	SaveSSOProvider(ctx context.Context, actor state.User, p state.SSOProvider, base string) (auth.SSOProviderView, error)
	DeleteSSOProvider(ctx context.Context, actor state.User, id string) error
	StartSSO(ctx context.Context, id, base, next string, c auth.Client) (authURL, flowID string, err error)
	FinishSSO(ctx context.Context, id, base, flowID, cookie, code string, c auth.Client) (auth.NewSession, string, auth.SSOResult, error)
	BeginPasskeyLogin(base string, c auth.Client) (auth.PasskeyChallenge, error)
	FinishPasskeyLogin(ctx context.Context, a auth.PasskeyAnswer, base string, c auth.Client) (auth.NewSession, error)
	BeginSecondFactorPasskey(ctx context.Context, e *auth.SecondFactorError, base string) (auth.PasskeyChallenge, error)
	PasskeyHome(ctx context.Context, e *auth.SecondFactorError, urls []string) string
	LoginWithPasskey(ctx context.Context, email, password string, a auth.PasskeyAnswer, base string, c auth.Client) (auth.NewSession, error)
	BeginPasskeyRegistration(ctx context.Context, u state.User, base string) (auth.PasskeyChallenge, error)
	FinishPasskeyRegistration(ctx context.Context, u state.User, a auth.PasskeyAnswer, name, base string) (state.Passkey, error)
	ListPasskeys(ctx context.Context, u state.User) ([]state.Passkey, error)
	RemovePasskey(ctx context.Context, u state.User, key string) error
}

// ssoCookie keeps which sign-in at a provider this browser began. It is
// Lax, unlike the session cookie, because the provider sends the browser
// back from another site.
const ssoCookie = "slipway_sso"

// base is the dashboard's URL: the address this request came to, if it is one
// of its own, or else the main one. Without any, it is this request's own scheme
// and host.
//
// Passkeys belong to the name they were made at, and a provider sends people
// back to the addresses it was told of. So whoever can sign in at one address
// still can there when another becomes the main one.
func (s *server) base(r *http.Request) string {
	if u := cmp.Or(s.cp.OwnURL(r.Host), s.cp.PublicURL(), s.publicURL); u != "" {
		return u
	}
	scheme := "http"
	if secureRequest(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// atBase reports whether r reached the dashboard at its URL, where
// passkeys and the provider's way back work.
func (s *server) atBase(r *http.Request) bool {
	u, err := url.Parse(s.base(r))
	return err == nil && strings.EqualFold(u.Host, r.Host)
}

// SignInOptions are the ways in the sign-in page offers besides a
// password.
type SignInOptions struct {
	SSO []auth.SSOButton `json:"sso"`
	// Passkeys is set when passkeys work at this address.
	Passkeys bool `json:"passkeys"`
	// DashboardURL is set when this is not the dashboard's own address,
	// where single sign-on and passkeys work.
	DashboardURL string `json:"dashboard_url,omitempty"`
}

func (s *server) signInOptions(r *http.Request) *SignInOptions {
	buttons, err := s.auth.SSOButtons(r.Context())
	if err != nil {
		s.log.Warn("cannot list single sign-on providers", "err", err)
	}
	o := &SignInOptions{SSO: buttons, Passkeys: auth.PasskeysAvailable(s.base(r))}
	if !s.atBase(r) {
		o.Passkeys = false
		o.DashboardURL = s.base(r)
	}
	if o.SSO == nil {
		o.SSO = []auth.SSOButton{}
	}
	return o
}

// ssoStart sends the browser to a provider, from the dashboard's own
// address so the way back finds the cookie.
func (s *server) ssoStart(w http.ResponseWriter, r *http.Request) {
	if !s.atBase(r) {
		http.Redirect(w, r, s.base(r)+r.URL.RequestURI(), http.StatusFound)
		return
	}
	id := r.PathValue("provider")
	to, flow, err := s.auth.StartSSO(r.Context(), id, s.base(r), r.URL.Query().Get("next"), clientOf(r))
	if err != nil {
		s.ssoPage(w, http.StatusBadRequest, "", ssoMessage(err))
		return
	}
	http.SetCookie(w, &http.Cookie{Name: ssoCookie, Value: flow, Path: "/api/v1/auth/sso/", MaxAge: 600, HttpOnly: true,
		SameSite: http.SameSiteLaxMode, Secure: secureRequest(r)})
	http.Redirect(w, r, to, http.StatusFound)
}

// ssoCallback is where a provider sends the browser back. It answers
// with a page that moves on to the dashboard from this site, so the
// browser sends the new session cookie, which is SameSite=Strict, at once.
func (s *server) ssoCallback(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("provider")
	http.SetCookie(w, &http.Cookie{Name: ssoCookie, Path: "/api/v1/auth/sso/", MaxAge: -1, HttpOnly: true,
		SameSite: http.SameSiteLaxMode, Secure: secureRequest(r)})
	q := r.URL.Query()
	if e := q.Get("error"); e != "" {
		msg := "the sign-in was cancelled"
		if e != "access_denied" {
			msg = "the provider refused the sign-in: " + truncate(e+" "+q.Get("error_description"), 200)
		}
		s.ssoPage(w, http.StatusUnauthorized, "", msg)
		return
	}
	cookie := ""
	if c, err := r.Cookie(ssoCookie); err == nil {
		cookie = c.Value
	}
	ns, next, res, err := s.auth.FinishSSO(r.Context(), id, s.base(r), q.Get("state"), cookie, q.Get("code"), clientOf(r))
	note := auditNoteFrom(r.Context())
	note.set("provider", id)
	if res.Joined {
		note.set("joined", true)
	}
	if err != nil {
		note.actor(state.User{Email: res.Email})
		status := http.StatusUnauthorized
		switch {
		case errors.Is(err, auth.ErrRateLimited):
			status = http.StatusTooManyRequests
		case errors.Is(err, auth.ErrNotMember):
			status = http.StatusForbidden
		case !errors.Is(err, auth.ErrSSOFailed):
			s.log.Error("single sign-on failed", "provider", id, "err", err)
			status = http.StatusInternalServerError
		}
		s.ssoPage(w, status, "", ssoMessage(err))
		return
	}
	note.actor(ns.User)
	setSessionCookie(w, r, ns.Cookie, ns.ExpiresAt)
	s.ssoPage(w, http.StatusOK, next, "")
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return strings.TrimSpace(s)
}

// ssoMessage is what the sign-in page says when single sign-on fails.
func ssoMessage(err error) string {
	switch {
	case errors.Is(err, auth.ErrSSOFailed):
		return strings.TrimPrefix(err.Error(), auth.ErrSSOFailed.Error()+": ")
	case errors.Is(err, auth.ErrNotMember), errors.Is(err, auth.ErrRateLimited), errors.Is(err, state.ErrConflict):
		return err.Error()
	}
	return "something went wrong; see slipd's log"
}

var ssoPageTemplate = template.Must(template.New("sso").Parse(`<!doctype html>
<meta charset="utf-8"><meta name="referrer" content="no-referrer">
<meta http-equiv="refresh" content="0;url={{.}}">
<title>Slipway</title>
<p>Continue to <a href="{{.}}">Slipway</a>.</p>`))

// ssoPage moves the browser on to next, or to the sign-in page with a
// message when msg is set.
func (s *server) ssoPage(w http.ResponseWriter, status int, next, msg string) {
	if msg != "" {
		next = "/login?" + url.Values{"sso_error": {msg}}.Encode()
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	w.WriteHeader(status)
	_ = ssoPageTemplate.Execute(w, auth.SafeNext(next))
}

// passkeyFail answers a failed passkey step.
func (s *server) passkeyFail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, auth.ErrBadPasskey):
		writeError(w, http.StatusUnauthorized, err.Error())
	case errors.Is(err, auth.ErrPasskeysUnavailable), errors.Is(err, auth.ErrReauthRequired):
		writeJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "reauth": errors.Is(err, auth.ErrReauthRequired)})
	default:
		s.authFail(w, err)
	}
}

func (s *server) passkeyLoginBegin(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		writeError(w, http.StatusForbidden, errForgery.Error())
		return
	}
	ch, err := s.auth.BeginPasskeyLogin(s.base(r), clientOf(r))
	if err != nil {
		s.passkeyFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ch)
}

func (s *server) passkeyLoginFinish(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		writeError(w, http.StatusForbidden, errForgery.Error())
		return
	}
	var a auth.PasskeyAnswer
	if !decodeStrict(w, r, &a, 64<<10) {
		return
	}
	ns, err := s.auth.FinishPasskeyLogin(r.Context(), a, s.base(r), clientOf(r))
	if err != nil {
		s.passkeyFail(w, err)
		return
	}
	auditNoteFrom(r.Context()).actor(ns.User)
	setSessionCookie(w, r, ns.Cookie, ns.ExpiresAt)
	writeJSON(w, http.StatusOK, s.sessionView(ns.User))
}

func (s *server) listPasskeys(w http.ResponseWriter, r *http.Request) {
	keys, err := s.auth.ListPasskeys(r.Context(), principalFrom(r.Context()).User)
	if err != nil {
		s.fail(w, err)
		return
	}
	if keys == nil {
		keys = []state.Passkey{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"passkeys": keys, "available": auth.PasskeysAvailable(s.base(r)) && s.atBase(r),
		"dashboard_url": s.base(r)})
}

func (s *server) passkeyRegisterBegin(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	if p.Token != nil {
		writeError(w, http.StatusForbidden, "add passkeys in the dashboard")
		return
	}
	ch, err := s.auth.BeginPasskeyRegistration(r.Context(), p.User, s.base(r))
	if err != nil {
		s.passkeyFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ch)
}

// AddPasskeyRequest is the body of POST /api/v1/passkeys.
type AddPasskeyRequest struct {
	auth.PasskeyAnswer
	Name string `json:"name"`
}

func (s *server) addPasskey(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	if p.Token != nil {
		writeError(w, http.StatusForbidden, "add passkeys in the dashboard")
		return
	}
	var req AddPasskeyRequest
	if !decodeStrict(w, r, &req, 64<<10) {
		return
	}
	k, err := s.auth.FinishPasskeyRegistration(r.Context(), p.User, req.PasskeyAnswer, req.Name, s.base(r))
	if err != nil {
		s.passkeyFail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, k)
}

func (s *server) removePasskey(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	if p.Token != nil {
		writeError(w, http.StatusForbidden, "remove passkeys in the dashboard")
		return
	}
	if err := s.auth.RemovePasskey(r.Context(), p.User, r.PathValue("id")); err != nil {
		if errors.Is(err, state.ErrNotFound) {
			writeError(w, http.StatusNotFound, "no such passkey")
			return
		}
		s.passkeyFail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// SSOSettings is the body of GET /api/v1/sso.
type SSOSettings struct {
	Providers []auth.SSOProviderView `json:"providers"`
	// CallbackBase is the dashboard URL the callback URLs start with.
	CallbackBase string `json:"callback_base"`
	RequireSSO   bool   `json:"require_sso"`
}

func (s *server) ssoSettings(w http.ResponseWriter, r *http.Request) {
	ps, err := s.auth.ListSSOProviders(r.Context(), s.base(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, SSOSettings{Providers: ps, CallbackBase: s.base(r), RequireSSO: s.auth.RequireSSO()})
}

// SSOProviderRequest is the body of PUT /api/v1/sso/{provider}. An empty
// client_secret keeps the saved one. With PATCH, what is left out stays as it
// is.
type SSOProviderRequest struct {
	Name         string   `json:"name"`
	ClientID     string   `json:"client_id"`
	ClientSecret string   `json:"client_secret"`
	Issuer       string   `json:"issuer"`
	TrustEmail   bool     `json:"trust_email"`
	JoinDomains  []string `json:"join_domains"`
	JoinOrgs     []string `json:"join_orgs"`
	JoinRole     string   `json:"join_role"`
	JoinProjects []string `json:"join_projects"`
}

func (s *server) saveSSOProvider(w http.ResponseWriter, r *http.Request) {
	var req SSOProviderRequest
	var cur state.SSOProvider
	if r.Method == http.MethodPatch {
		list, err := s.auth.ListSSOProviders(r.Context(), s.base(r))
		if err != nil {
			s.fail(w, err)
			return
		}
		i := slices.IndexFunc(list, func(p auth.SSOProviderView) bool { return p.ID == r.PathValue("provider") })
		if i < 0 {
			writeError(w, http.StatusNotFound, "that provider is not set up")
			return
		}
		cur = list[i].SSOProvider
		req = SSOProviderRequest{Name: cur.Name, ClientID: cur.ClientID, Issuer: cur.Issuer, TrustEmail: cur.TrustEmail, JoinRole: cur.JoinRole}
	}
	if !decodeStrict(w, r, &req, 16<<10) {
		return
	}
	for _, l := range []struct{ to, from *[]string }{{&req.JoinDomains, &cur.JoinDomains}, {&req.JoinOrgs, &cur.JoinOrgs}, {&req.JoinProjects, &cur.JoinProjects}} {
		if *l.to == nil {
			*l.to = *l.from
		}
	}
	v, err := s.auth.SaveSSOProvider(r.Context(), principalFrom(r.Context()).User, state.SSOProvider{ID: r.PathValue("provider"),
		Name: req.Name, ClientID: req.ClientID, ClientSecret: req.ClientSecret, Issuer: req.Issuer, TrustEmail: req.TrustEmail,
		JoinDomains: req.JoinDomains, JoinOrgs: req.JoinOrgs, JoinRole: req.JoinRole, JoinProjects: req.JoinProjects},
		s.base(r))
	if err != nil {
		s.memberFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *server) deleteSSOProvider(w http.ResponseWriter, r *http.Request) {
	if err := s.auth.DeleteSSOProvider(r.Context(), principalFrom(r.Context()).User, r.PathValue("provider")); err != nil {
		if errors.Is(err, state.ErrNotFound) {
			writeError(w, http.StatusNotFound, "that provider is not set up")
			return
		}
		s.memberFail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
