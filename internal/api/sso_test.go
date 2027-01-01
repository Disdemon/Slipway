package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/Slipway/internal/auth"
	"github.com/Disdemon/Slipway/internal/state"
)

// ssoFake is the single sign-on and passkey half of fakeAuth.
type ssoFake struct {
	requireSSO bool
	buttons    []auth.SSOButton
	saved      []state.SSOProvider
	deleted    []string
	// finish answers FinishSSO; nil signs the owner in when the cookie
	// names the state.
	finish   func(id, flow, cookie, code string) (auth.NewSession, string, auth.SSOResult, error)
	passkeys []state.Passkey
	bases    []string
	// passkeyAt is the only address the account's passkey works at.
	passkeyAt string
}

func (f *ssoFake) RequireSSO() bool { return f.requireSSO }

func (f *ssoFake) SSOButtons(context.Context) ([]auth.SSOButton, error) { return f.buttons, nil }

func (f *ssoFake) ListSSOProviders(_ context.Context, base string) ([]auth.SSOProviderView, error) {
	out := []auth.SSOProviderView{}
	for _, p := range f.saved {
		out = append(out, auth.SSOProviderView{SSOProvider: p, HasSecret: true, CallbackURL: auth.CallbackURL(base, p.ID)})
	}
	return out, nil
}

func (f *ssoFake) SaveSSOProvider(_ context.Context, actor state.User, p state.SSOProvider, base string) (auth.SSOProviderView, error) {
	if p.ID == "okta" {
		return auth.SSOProviderView{}, state.ErrInvalid
	}
	f.saved = append(f.saved, p)
	return auth.SSOProviderView{SSOProvider: p, CallbackURL: auth.CallbackURL(base, p.ID)}, nil
}

func (f *ssoFake) DeleteSSOProvider(_ context.Context, _ state.User, id string) error {
	if id != "github" {
		return state.ErrNotFound
	}
	f.deleted = append(f.deleted, id)
	return nil
}

func (f *ssoFake) StartSSO(_ context.Context, id, base, next string, _ auth.Client) (string, string, error) {
	if id != "github" {
		return "", "", auth.ErrSSOFailed
	}
	f.bases = append(f.bases, base)
	return "https://github.example/login/oauth/authorize?state=flow-1&next=" + next, "flow-1", nil
}

func (f *ssoFake) FinishSSO(_ context.Context, id, base, flow, cookie, code string, _ auth.Client) (auth.NewSession, string, auth.SSOResult, error) {
	if f.finish != nil {
		return f.finish(id, flow, cookie, code)
	}
	if flow == "" || cookie != flow {
		return auth.NewSession{}, "", auth.SSOResult{Provider: id}, auth.ErrSSOFailed
	}
	return auth.NewSession{User: owner, Cookie: "cookie-sso", ExpiresAt: time.Now().Add(time.Hour)}, "/projects/shop",
		auth.SSOResult{Provider: id, Email: owner.Email}, nil
}

func (f *ssoFake) BeginPasskeyLogin(base string, _ auth.Client) (auth.PasskeyChallenge, error) {
	if !auth.PasskeysAvailable(base) {
		return auth.PasskeyChallenge{}, auth.ErrPasskeysUnavailable
	}
	return auth.PasskeyChallenge{Challenge: "ch-1", Options: map[string]any{"publicKey": map[string]any{}}}, nil
}

func (f *ssoFake) FinishPasskeyLogin(_ context.Context, a auth.PasskeyAnswer, _ string, _ auth.Client) (auth.NewSession, error) {
	if a.Challenge != "ch-1" {
		return auth.NewSession{}, auth.ErrBadPasskey
	}
	return auth.NewSession{User: owner, Cookie: "cookie-pk", ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (f *ssoFake) PasskeyHome(context.Context, *auth.SecondFactorError, []string) string {
	return f.passkeyAt
}

func (f *ssoFake) BeginSecondFactorPasskey(_ context.Context, _ *auth.SecondFactorError, base string) (auth.PasskeyChallenge, error) {
	if f.passkeyAt != "" && f.passkeyAt != base {
		return auth.PasskeyChallenge{}, auth.ErrPasskeyElsewhere
	}
	return auth.PasskeyChallenge{Challenge: "ch-2", Options: map[string]any{}}, nil
}

func (f *ssoFake) LoginWithPasskey(_ context.Context, email, password string, a auth.PasskeyAnswer, _ string, _ auth.Client) (auth.NewSession, error) {
	if email != owner.Email || password != testPass {
		return auth.NewSession{}, auth.ErrInvalidCredentials
	}
	if a.Challenge != "ch-2" {
		return auth.NewSession{}, auth.ErrBadPasskey
	}
	return auth.NewSession{User: owner, Cookie: "cookie-2fa", ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (f *ssoFake) BeginPasskeyRegistration(_ context.Context, u state.User, _ string) (auth.PasskeyChallenge, error) {
	return auth.PasskeyChallenge{Challenge: "ch-3", Options: map[string]any{}}, nil
}

func (f *ssoFake) FinishPasskeyRegistration(_ context.Context, u state.User, a auth.PasskeyAnswer, name, _ string) (state.Passkey, error) {
	k := state.Passkey{Key: "a2V5", Name: name}
	f.passkeys = append(f.passkeys, k)
	return k, nil
}

func (f *ssoFake) ListPasskeys(context.Context, state.User) ([]state.Passkey, error) {
	return f.passkeys, nil
}

func (f *ssoFake) RemovePasskey(_ context.Context, _ state.User, key string) error {
	if key != "a2V5" {
		return state.ErrNotFound
	}
	return auth.ErrReauthRequired
}

func TestSSORoutes(t *testing.T) {
	f := newFakeAuth()
	f.buttons = []auth.SSOButton{{ID: "github", Name: "GitHub"}}
	cp := &fakeControlPlane{}
	h := NewHandler(cp, Options{Auth: f, PublicURL: "https://slip.example.com/"})
	serve := func(req *http.Request) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	at := func(method, host, path, body string) *http.Request {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Host = host
		return req
	}

	// The sign-in page learns the other ways in, and that they work only at
	// the dashboard's own address.
	var sess SessionResponse
	rec := serve(at(http.MethodGet, "slip.example.com", "/api/v1/auth/session", ""))
	if err := json.Unmarshal(rec.Body.Bytes(), &sess); err != nil || sess.SignIn == nil || len(sess.SignIn.SSO) != 1 ||
		!sess.SignIn.Passkeys || sess.SignIn.DashboardURL != "" {
		t.Fatalf("session at the dashboard: %s", rec.Body)
	}
	sess = SessionResponse{}
	rec = serve(at(http.MethodGet, "203.0.113.5:7070", "/api/v1/auth/session", ""))
	if json.Unmarshal(rec.Body.Bytes(), &sess); sess.SignIn.Passkeys || sess.SignIn.DashboardURL != "https://slip.example.com" {
		t.Fatalf("session elsewhere: %s", rec.Body)
	}

	// Starting elsewhere moves to the dashboard first, so the way back
	// finds the cookie.
	rec = serve(at(http.MethodGet, "203.0.113.5:7070", "/api/v1/auth/sso/github/start?next=/x", ""))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "https://slip.example.com/api/v1/auth/sso/github/start?next=/x" {
		t.Fatalf("start elsewhere: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	rec = serve(at(http.MethodGet, "slip.example.com", "/api/v1/auth/sso/github/start?next=/projects/shop", ""))
	cookies := rec.Result().Cookies()
	if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), "https://github.example/") ||
		len(cookies) != 1 || cookies[0].Name != ssoCookie || cookies[0].Value != "flow-1" || cookies[0].SameSite != http.SameSiteLaxMode ||
		!cookies[0].HttpOnly || f.bases[0] != "https://slip.example.com" {
		t.Fatalf("start: %d %s %+v", rec.Code, rec.Header().Get("Location"), cookies)
	}
	if rec := serve(at(http.MethodGet, "slip.example.com", "/api/v1/auth/sso/okta/start", "")); rec.Code != http.StatusBadRequest ||
		!strings.Contains(rec.Body.String(), "/login?sso_error=") {
		t.Fatalf("start at an unknown provider: %d %s", rec.Code, rec.Body)
	}

	// The way back signs in, then moves on from this site so the Strict
	// session cookie goes with the next request.
	req := at(http.MethodGet, "slip.example.com", "/api/v1/auth/sso/github/callback?code=c0de&state=flow-1", "")
	req.AddCookie(&http.Cookie{Name: ssoCookie, Value: "flow-1"})
	rec = serve(req)
	var session *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == SessionCookie {
			session = c
		}
	}
	if rec.Code != http.StatusOK || session == nil || session.Value != "cookie-sso" || session.SameSite != http.SameSiteStrictMode ||
		!strings.Contains(rec.Body.String(), `url=/projects/shop`) || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("callback: %d %+v %s", rec.Code, session, rec.Body)
	}
	// Without the cookie, as when another site sends a code: refused.
	rec = serve(at(http.MethodGet, "slip.example.com", "/api/v1/auth/sso/github/callback?code=c0de&state=flow-1", ""))
	if rec.Code != http.StatusUnauthorized || strings.Contains(rec.Header().Get("Set-Cookie"), SessionCookie+"=c") ||
		!strings.Contains(rec.Body.String(), "sso_error=") {
		t.Fatalf("callback without the cookie: %d %s", rec.Code, rec.Body)
	}
	f.finish = func(id, flow, cookie, code string) (auth.NewSession, string, auth.SSOResult, error) {
		return auth.NewSession{}, "/", auth.SSOResult{Provider: id, Email: "stranger@example.org"}, &auth.NotMemberError{Email: "stranger@example.org"}
	}
	if rec := serve(at(http.MethodGet, "slip.example.com", "/api/v1/auth/sso/github/callback?code=c&state=s", "")); rec.Code != http.StatusForbidden ||
		!strings.Contains(rec.Body.String(), "sso_error=no&#43;member&#43;has") {
		t.Fatalf("not a member: %d %s", rec.Code, rec.Body)
	}
	if rec := serve(at(http.MethodGet, "slip.example.com", "/api/v1/auth/sso/github/callback?error=access_denied&state=s", "")); rec.Code != http.StatusUnauthorized ||
		!strings.Contains(rec.Body.String(), "cancelled") {
		t.Fatalf("cancelled: %d %s", rec.Code, rec.Body)
	}
	cp.auditMu.Lock()
	var ssoAudits []state.AuditEntry
	for _, e := range cp.audits {
		if e.Action == "auth.sso" {
			ssoAudits = append(ssoAudits, e)
		}
	}
	cp.auditMu.Unlock()
	if len(ssoAudits) != 4 || ssoAudits[0].Actor != owner.Email || ssoAudits[0].ActorKind != state.ActorUser ||
		ssoAudits[0].ActorID != owner.ID || ssoAudits[2].Actor != "stranger@example.org" ||
		ssoAudits[2].ActorKind != state.ActorAnonymous || ssoAudits[2].Status != http.StatusForbidden ||
		strings.Contains(string(ssoAudits[0].Details), "c0de") {
		t.Fatalf("audit: %+v", ssoAudits)
	}

	// A passkey alone signs in, and the audit names who.
	signIn := func(path, body string) *httptest.ResponseRecorder {
		req := at(http.MethodPost, "slip.example.com", path, body)
		req.Header.Set(RequestHeader, "1")
		return serve(req)
	}
	if rec := serve(at(http.MethodPost, "slip.example.com", "/api/v1/auth/passkey/begin", "")); rec.Code != http.StatusForbidden {
		t.Fatalf("passkey begin without the header: %d", rec.Code)
	}
	if rec := signIn("/api/v1/auth/passkey/begin", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"challenge":"ch-1"`) {
		t.Fatalf("passkey begin: %d %s", rec.Code, rec.Body)
	}
	if rec := signIn("/api/v1/auth/passkey/finish", `{"challenge":"ch-x","credential":{}}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong passkey: %d %s", rec.Code, rec.Body)
	}
	if rec := signIn("/api/v1/auth/passkey/finish", `{"challenge":"ch-1","credential":{"id":"x"}}`); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Header().Get("Set-Cookie"), "cookie-pk") {
		t.Fatalf("passkey finish: %d %s", rec.Code, rec.Body)
	}
	cp.auditMu.Lock()
	last := cp.audits[len(cp.audits)-1]
	cp.auditMu.Unlock()
	if last.Action != "auth.passkey" || last.Actor != owner.Email || last.ActorKind != state.ActorUser || strings.Contains(string(last.Details), `"x"`) {
		t.Fatalf("passkey audit: %+v %s", last, last.Details)
	}

	// A password sign-in an account confirms with a passkey gets the
	// challenge with the 401, then finishes with the answer.
	f.totp = true
	rec = signIn("/api/v1/auth/login", `{"email":"me@example.com","password":"`+testPass+`"}`)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), `"totp_required":true`) {
		t.Fatalf("login wanting a code: %d %s", rec.Code, rec.Body)
	}
	rec = signIn("/api/v1/auth/login", `{"email":"me@example.com","password":"`+testPass+`","passkey":{"challenge":"ch-2","credential":{}}}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Set-Cookie"), "cookie-2fa") {
		t.Fatalf("login with a passkey: %d %s", rec.Code, rec.Body)
	}

	// Members manage their own passkeys, in the dashboard only.
	owned := func(method, path, body, cookie string) *httptest.ResponseRecorder {
		return browser(t, h, method, path, body, cookie, true)
	}
	if rec := owned(http.MethodPost, "/api/v1/passkeys", `{"challenge":"ch-3","credential":{},"name":"Laptop"}`, testCookie); rec.Code != http.StatusCreated ||
		!strings.Contains(rec.Body.String(), `"name":"Laptop"`) {
		t.Fatalf("add passkey: %d %s", rec.Code, rec.Body)
	}
	if rec := owned(http.MethodDelete, "/api/v1/passkeys/a2V5", "", testCookie); rec.Code != http.StatusConflict ||
		!strings.Contains(rec.Body.String(), `"reauth":true`) {
		t.Fatalf("remove passkey long after signing in: %d %s", rec.Code, rec.Body)
	}
	if rec := owned(http.MethodDelete, "/api/v1/passkeys/bm9wZQ", "", testCookie); rec.Code != http.StatusNotFound {
		t.Fatalf("remove a missing passkey: %d", rec.Code)
	}
	tokenReq := httptest.NewRequest(http.MethodPost, "/api/v1/passkeys/begin", nil)
	tokenReq.Header.Set("Authorization", "Bearer "+testToken)
	if rec := serve(tokenReq); rec.Code != http.StatusForbidden {
		t.Fatalf("passkey with a token: %d", rec.Code)
	}

	// Changing one team rule leaves the other alone.
	f.requireSSO = true
	if rec := owned(http.MethodPut, "/api/v1/team", `{"require_totp":false}`, testCookie); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `"require_sso":true`) || !f.requireSSO {
		t.Fatalf("team rules: %d %s", rec.Code, rec.Body)
	}
	f.requireSSO = false
	if rec := owned(http.MethodPut, "/api/v1/team", `{"require_sso":true}`, testCookie); rec.Code != http.StatusOK ||
		!f.requireSSO || f.requireTOTP {
		t.Fatalf("team rules: %d %s", rec.Code, rec.Body)
	}

	// Admins set providers up.
	if rec := owned(http.MethodPut, "/api/v1/sso/github", `{"client_id":"Iv1","client_secret":"s3cret","join_orgs":["acme"]}`, testCookie); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), "/api/v1/auth/sso/github/callback") {
		t.Fatalf("save provider: %d %s", rec.Code, rec.Body)
	}
	if rec := owned(http.MethodPut, "/api/v1/sso/okta", `{"client_id":"x"}`, testCookie); rec.Code != http.StatusBadRequest {
		t.Fatalf("save a bad provider: %d %s", rec.Code, rec.Body)
	}
	if rec := owned(http.MethodGet, "/api/v1/sso", "", testCookie); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "s3cret") {
		t.Fatalf("list providers: %d %s", rec.Code, rec.Body)
	}
	if rec := owned(http.MethodDelete, "/api/v1/sso/google", "", testCookie); rec.Code != http.StatusNotFound {
		t.Fatalf("delete missing provider: %d", rec.Code)
	}
	if rec := owned(http.MethodDelete, "/api/v1/sso/github", "", testCookie); rec.Code != http.StatusNoContent {
		t.Fatalf("delete provider: %d", rec.Code)
	}
	cp.auditMu.Lock()
	defer cp.auditMu.Unlock()
	for _, e := range cp.audits {
		if e.Action == "sso.provider.set" && strings.Contains(string(e.Details), "s3cret") {
			t.Fatalf("audit kept the client secret: %s", e.Details)
		}
	}
}

func TestSSORequiredAnswer(t *testing.T) {
	rec := httptest.NewRecorder()
	(&server{}).authFail(rec, auth.ErrSSORequired)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"sso_required":true`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	(&server{}).authFail(rec, &auth.SecondFactorError{Passkey: true})
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), `"totp_required":false`) ||
		!strings.Contains(rec.Body.String(), `"passkey_required":true`) || !errors.Is(&auth.SecondFactorError{}, auth.ErrCodeRequired) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}
