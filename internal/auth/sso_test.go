package auth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/state/statetest"
)

// fakeIdP stands in for an OpenID Connect provider and for GitHub: it
// remembers what each code the test hands out says about who signed in.
type fakeIdP struct {
	t     *testing.T
	srv   *httptest.Server
	key   *rsa.PrivateKey
	mu    sync.Mutex
	codes map[string]idpCode
}

type idpCode struct {
	challenge, clientID string
	claims              map[string]any
	// GitHub's answers for the token the code becomes.
	ghUser   int64
	ghEmails []githubEmail
	ghOrgs   []string
}

func newFakeIdP(t *testing.T) *fakeIdP {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeIdP{t: t, key: key, codes: map[string]idpCode{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		writeTestJSON(w, map[string]any{"issuer": f.srv.URL, "authorization_endpoint": f.srv.URL + "/authorize",
			"token_endpoint": f.srv.URL + "/token", "jwks_uri": f.srv.URL + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, r *http.Request) {
		writeTestJSON(w, map[string]any{"keys": []map[string]string{{"kty": "RSA", "kid": "k1", "alg": "RS256", "use": "sig",
			"n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes())}}})
	})
	token := func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.mu.Lock()
		c, ok := f.codes[r.Form.Get("code")]
		delete(f.codes, r.Form.Get("code"))
		f.mu.Unlock()
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		id, secret, _ := r.BasicAuth()
		if id == "" {
			id, secret = r.Form.Get("client_id"), r.Form.Get("client_secret")
		}
		if !ok || b64(sum[:]) != c.challenge || id != c.clientID || secret != "shh" {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		out := map[string]any{"access_token": "at-" + r.Form.Get("code"), "token_type": "Bearer", "expires_in": 3600}
		if c.claims != nil {
			out["id_token"] = f.sign(c.claims)
		} else {
			f.mu.Lock()
			f.codes["at-"+r.Form.Get("code")] = c
			f.mu.Unlock()
		}
		writeTestJSON(w, out)
	}
	mux.HandleFunc("POST /token", token)
	mux.HandleFunc("POST /login/oauth/access_token", token)
	github := func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		c, ok := f.codes[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		f.mu.Unlock()
		if !ok {
			http.Error(w, "bad credentials", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/user":
			writeTestJSON(w, map[string]any{"id": c.ghUser, "login": "someone"})
		case "/user/emails":
			writeTestJSON(w, c.ghEmails)
		case "/user/memberships/orgs":
			var ms []map[string]any
			for _, o := range c.ghOrgs {
				ms = append(ms, map[string]any{"organization": map[string]string{"login": o}})
			}
			writeTestJSON(w, ms)
		}
	}
	for _, p := range []string{"GET /user", "GET /user/emails", "GET /user/memberships/orgs"} {
		mux.HandleFunc(p, github)
	}
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func writeTestJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func (f *fakeIdP) sign(claims map[string]any) string {
	head, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": "k1", "typ": "JWT"})
	body, _ := json.Marshal(claims)
	signed := b64(head) + "." + b64(body)
	sum := sha256.Sum256([]byte(signed))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, sum[:])
	if err != nil {
		f.t.Fatal(err)
	}
	return signed + "." + b64(sig)
}

// visit plays the browser at the provider: it reads where StartSSO sent
// it and hands back a code that says what c says.
func (f *fakeIdP) visit(authURL string, c idpCode) (code, state, nonce string) {
	u, err := url.Parse(authURL)
	if err != nil {
		f.t.Fatal(err)
	}
	q := u.Query()
	c.challenge, c.clientID = q.Get("code_challenge"), q.Get("client_id")
	if redirect := q.Get("redirect_uri"); q.Get("code_challenge_method") != "S256" ||
		!strings.HasPrefix(redirect, testBase+"/api/v1/auth/sso/") || !strings.HasSuffix(redirect, "/callback") {
		f.t.Fatalf("auth URL %s", authURL)
	}
	if c.claims != nil {
		if _, ok := c.claims["nonce"]; !ok {
			c.claims["nonce"] = q.Get("nonce")
		}
		c.claims["iss"], c.claims["aud"] = f.srv.URL, c.clientID
		c.claims["iat"], c.claims["exp"] = time.Now().Unix(), time.Now().Add(time.Hour).Unix()
	}
	code = "code-" + q.Get("state")[:8]
	f.mu.Lock()
	f.codes[code] = c
	f.mu.Unlock()
	return code, q.Get("state"), q.Get("nonce")
}

const testBase = "https://dok.example.com"

func TestSSO(t *testing.T) {
	ctx := context.Background()
	idp := newFakeIdP(t)
	store := statetest.Open(t)
	s, err := New(ctx, store, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.HTTP, s.GoogleIssuer, s.GitHubURL, s.GitHubAPI = idp.srv.Client(), idp.srv.URL, idp.srv.URL, idp.srv.URL
	c := Client{Address: "10.0.0.7"}
	owner, err := s.CreateUser(ctx, "owner@example.com", pw, true)
	if err != nil {
		t.Fatal(err)
	}
	owner.SignInMethod = state.SignInPassword

	// Members need a password until a provider is set up.
	if _, err := s.AddMember(ctx, owner, NewMember{Email: "nopass@example.com", Role: state.RoleViewer}); !errors.Is(err, state.ErrInvalid) {
		t.Fatalf("a member without a password before SSO: %v", err)
	}
	if _, err := store.CreateProject(ctx, "shop", s.now()); err != nil {
		t.Fatal(err)
	}
	dev, err := s.AddMember(ctx, owner, NewMember{Email: "dev@example.com", Password: "temporary one 1", Role: state.RoleDeveloper, AllProjects: true})
	if err != nil {
		t.Fatal(err)
	}

	// Providers are checked as they are saved.
	for _, bad := range []state.SSOProvider{
		{ID: "okta", ClientID: "x", ClientSecret: "shh"},
		{ID: state.SSOOIDC, ClientID: "x", ClientSecret: "shh", Issuer: "http://auth.example.com"},
		{ID: state.SSOOIDC, ClientID: "x", ClientSecret: "shh", Issuer: idp.srv.URL + "/nope"},
		{ID: state.SSOGoogle, ClientID: "x"},
		{ID: state.SSOGoogle, ClientID: "x", ClientSecret: "shh", JoinOrgs: []string{"acme"}},
		{ID: state.SSOGoogle, ClientID: "x", ClientSecret: "shh", JoinRole: state.RoleAdmin},
		{ID: state.SSOGoogle, ClientID: "x", ClientSecret: "shh", JoinDomains: []string{"not a domain"}},
	} {
		if _, err := s.SaveSSOProvider(ctx, owner, bad, testBase); !errors.Is(err, state.ErrInvalid) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	if _, err := s.SaveSSOProvider(ctx, dev, state.SSOProvider{ID: state.SSOGoogle, ClientID: "x", ClientSecret: "shh"}, testBase); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a Developer set up SSO: %v", err)
	}
	v, err := s.SaveSSOProvider(ctx, owner, state.SSOProvider{ID: state.SSOOIDC, Name: "Authentik", ClientID: "dokforge", ClientSecret: "shh",
		Issuer: idp.srv.URL + "/", JoinDomains: []string{"@Example.org", "example.org"}, JoinProjects: []string{"shop", " shop"}}, testBase)
	if err != nil || v.HasSecret != true || v.ClientSecret != "" || v.CallbackURL != testBase+"/api/v1/auth/sso/oidc/callback" ||
		v.Issuer != idp.srv.URL || len(v.JoinDomains) != 1 || v.JoinRole != state.RoleViewer {
		t.Fatalf("save oidc: %+v %v", v, err)
	}
	// Saving again without the secret keeps it.
	if _, err := s.SaveSSOProvider(ctx, owner, state.SSOProvider{ID: state.SSOOIDC, Name: "Authentik", ClientID: "dokforge",
		Issuer: idp.srv.URL, JoinDomains: []string{"example.org"}, JoinProjects: []string{"shop"}}, testBase); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveSSOProvider(ctx, owner, state.SSOProvider{ID: state.SSOGitHub, ClientID: "Iv1.gh", ClientSecret: "shh",
		JoinOrgs: []string{"acme", "ACME"}, JoinRole: state.RoleDeveloper}, testBase); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveSSOProvider(ctx, owner, state.SSOProvider{ID: state.SSOGoogle, ClientID: "g.apps", ClientSecret: "shh"}, testBase); err != nil {
		t.Fatal(err)
	}
	buttons, err := s.SSOButtons(ctx)
	if err != nil || len(buttons) != 3 || buttons[0] != (SSOButton{ID: "google", Name: "Google"}) || buttons[2].Name != "Authentik" {
		t.Fatalf("buttons %+v %v", buttons, err)
	}

	signIn := func(provider string, c2 idpCode) (NewSession, SSOResult, error) {
		t.Helper()
		to, flow, err := s.StartSSO(ctx, provider, testBase, "/projects/shop", Client{})
		if err != nil {
			t.Fatal(err)
		}
		code, st, _ := idp.visit(to, c2)
		ns, next, res, err := s.FinishSSO(ctx, provider, testBase, st, flow, code, c)
		if err == nil && next != "/projects/shop" {
			t.Fatalf("next %q", next)
		}
		return ns, res, err
	}

	// A verified email finds the member and links the account; the next
	// sign-in finds them by subject, whatever the email says now.
	ns, res, err := signIn(state.SSOOIDC, idpCode{claims: map[string]any{"sub": "u-1", "email": "Dev@Example.com", "email_verified": true}})
	if err != nil || ns.User.ID != dev.ID || res.Joined || ns.User.SignInMethod != "sso:oidc" || s.Gate(ns.User) != nil {
		t.Fatalf("oidc sign-in %+v %+v %v", ns.User, res, err)
	}
	u, err := s.FromSession(ctx, ns.Cookie)
	if err != nil || u.SignInMethod != "sso:oidc" || len(u.SSO) != 1 || u.SSO[0] != "oidc" {
		t.Fatalf("session %+v %v", u, err)
	}
	if ns, _, err := signIn(state.SSOOIDC, idpCode{claims: map[string]any{"sub": "u-1", "email": "renamed@example.net", "email_verified": "true"}}); err != nil || ns.User.ID != dev.ID {
		t.Fatalf("second sign-in %+v %v", ns.User, err)
	}

	// Unverified emails, the wrong nonce, and a code for another browser
	// all fail; so does someone who is no member and may not join.
	if _, _, err := signIn(state.SSOOIDC, idpCode{claims: map[string]any{"sub": "u-2", "email": "owner@example.com", "email_verified": false}}); !errors.Is(err, ErrSSOFailed) ||
		!strings.Contains(err.Error(), "not verified") {
		t.Fatalf("unverified: %v", err)
	}
	if _, _, err := signIn(state.SSOOIDC, idpCode{claims: map[string]any{"sub": "u-2", "email": "owner@example.com"}}); !errors.Is(err, ErrSSOFailed) {
		t.Fatalf("no email_verified without trust_email: %v", err)
	}
	if _, _, err := signIn(state.SSOOIDC, idpCode{claims: map[string]any{"sub": "u-2", "email": "owner@example.com", "email_verified": true, "nonce": "other"}}); !errors.Is(err, ErrSSOFailed) {
		t.Fatalf("wrong nonce: %v", err)
	}
	if _, _, err := signIn(state.SSOOIDC, idpCode{claims: map[string]any{"sub": "u-3", "email": "who@example.net", "email_verified": true}}); !errors.Is(err, ErrNotMember) ||
		!strings.Contains(err.Error(), "who@example.net") {
		t.Fatalf("not a member: %v", err)
	}
	to, flow, err := s.StartSSO(ctx, state.SSOOIDC, testBase, "https://evil.example/", Client{})
	if err != nil {
		t.Fatal(err)
	}
	code, st, _ := idp.visit(to, idpCode{claims: map[string]any{"sub": "u-1", "email": "dev@example.com", "email_verified": true}})
	if _, _, _, err := s.FinishSSO(ctx, state.SSOOIDC, testBase, st, "another-browser", code, c); !errors.Is(err, ErrSSOFailed) {
		t.Fatalf("another browser's cookie: %v", err)
	}
	if _, _, _, err := s.FinishSSO(ctx, state.SSOOIDC, testBase, st, flow, code, c); !errors.Is(err, ErrSSOFailed) {
		t.Fatalf("a flow used twice: %v", err)
	}
	if SafeNext("https://evil.example/") != "/" || SafeNext("//evil.example") != "/" || SafeNext("/\\evil") != "/" || SafeNext("/ok?x=1") != "/ok?x=1" {
		t.Fatal("SafeNext")
	}

	// Someone at an allowed domain joins as a Viewer with no password.
	ns, res, err = signIn(state.SSOOIDC, idpCode{claims: map[string]any{"sub": "u-4", "email": "new@example.org", "email_verified": true}})
	if err != nil || !res.Joined || ns.User.Role != state.RoleViewer || ns.User.HasPassword || ns.User.MustChangePassword || ns.User.AllProjects ||
		!ns.User.CanReach("shop") || ns.User.CanReach("default") {
		t.Fatalf("join %+v %+v %v", ns.User, res, err)
	}
	if _, err := s.Login(ctx, "new@example.org", "", "", c); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("password sign-in with no password: %v", err)
	}
	if _, err := s.ChangePassword(ctx, ns.User, "", "a new password", ns.Cookie, c); !errors.Is(err, state.ErrInvalid) {
		t.Fatalf("change a password there is none of: %v", err)
	}

	// GitHub: the primary verified email first, and members of an allowed
	// organisation join as Developers.
	ghn, res, err := signIn(state.SSOGitHub, idpCode{ghUser: 7, ghOrgs: []string{"Acme"}, ghEmails: []githubEmail{
		{Email: "7+someone@users.noreply.github.com", Verified: true},
		{Email: "side@example.net", Verified: true},
		{Email: "octo@example.net", Verified: true, Primary: true},
	}})
	if err != nil || !res.Joined || ghn.User.Email != "octo@example.net" || ghn.User.Role != state.RoleDeveloper || !ghn.User.AllProjects {
		t.Fatalf("github join %+v %+v %v", ghn.User, res, err)
	}
	if _, _, err := signIn(state.SSOGitHub, idpCode{ghUser: 8, ghEmails: []githubEmail{{Email: "x@example.net", Verified: false, Primary: true}}}); !errors.Is(err, ErrSSOFailed) {
		t.Fatalf("github unverified: %v", err)
	}
	// Google finds the owner by email; owners may use SSO too.
	if gn, _, err := signIn(state.SSOGoogle, idpCode{claims: map[string]any{"sub": "g-1", "email": "owner@example.com", "email_verified": true}}); err != nil || gn.User.ID != owner.ID {
		t.Fatalf("google %+v %v", gn.User, err)
	}

	// The team requires two-factor sign-in: an SSO session meets it, a
	// password session without a second factor does not.
	pwSess, err := s.Login(ctx, "dev@example.com", "temporary one 1", "", c)
	if err != nil {
		t.Fatal(err)
	}
	owner, _ = s.store.UserByID(ctx, owner.ID)
	owner.SignInMethod = "sso:google"
	if _, err := s.SetTeamSettings(ctx, owner, state.TeamSettings{RequireTOTP: true}); err != nil {
		t.Fatalf("require 2FA from an SSO session: %v", err)
	}
	if u, _ := s.FromSession(ctx, ns.Cookie); s.Gate(u) != nil {
		t.Fatalf("an SSO session is gated: %v", s.Gate(u))
	}
	if u, _ := s.FromSession(ctx, pwSess.Cookie); !errors.Is(s.Gate(u), ErrMustChangePassword) {
		t.Fatalf("a password session is not gated: %v", s.Gate(u))
	}
	if _, err := s.SetTeamSettings(ctx, owner, state.TeamSettings{}); err != nil {
		t.Fatal(err)
	}

	// Requiring SSO: Admins must have a way in first; then passwords stop
	// working, and their sessions end, for everyone but the owner.
	admin, err := s.AddMember(ctx, owner, NewMember{Email: "admin@example.com", Password: "temporary one 1", Role: state.RoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetTeamSettings(ctx, admin, state.TeamSettings{RequireSSO: true}); !errors.Is(err, state.ErrInvalid) {
		t.Fatalf("an Admin with no SSO account required SSO: %v", err)
	}
	if _, err := s.SetTeamSettings(ctx, owner, state.TeamSettings{RequireSSO: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FromSession(ctx, pwSess.Cookie); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("a password session survived: %v", err)
	}
	if _, err := s.FromSession(ctx, ns.Cookie); err != nil {
		t.Fatalf("an SSO session ended: %v", err)
	}
	if _, err := s.Login(ctx, "dev@example.com", "temporary one 1", "", c); !errors.Is(err, ErrSSORequired) {
		t.Fatalf("password sign-in while SSO is required: %v", err)
	}
	if _, err := s.TokenForPassword(ctx, "dev@example.com", "temporary one 1", "", "cli", c); !errors.Is(err, ErrSSORequired) {
		t.Fatalf("dok login while SSO is required: %v", err)
	}
	if _, err := s.Login(ctx, "owner@example.com", pw, "", c); err != nil {
		t.Fatalf("the owner's password: %v", err)
	}
	if _, err := s.Login(ctx, "dev@example.com", "wrong password!", "", c); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("a wrong password says SSO is required: %v", err)
	}
	// The last provider stays while SSO is required.
	for _, id := range []string{state.SSOGoogle, state.SSOGitHub} {
		if err := s.DeleteSSOProvider(ctx, owner, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeleteSSOProvider(ctx, owner, state.SSOOIDC); !errors.Is(err, state.ErrConflict) {
		t.Fatalf("delete the last provider: %v", err)
	}
	if u, _ := s.store.UserByID(ctx, owner.ID); len(u.SSO) != 0 {
		t.Fatalf("the Google link outlived Google: %v", u.SSO)
	}
	// A new issuer unlinks the accounts at the old one.
	idp2 := newFakeIdP(t)
	p2 := state.SSOProvider{ID: state.SSOOIDC, ClientID: "dokforge", Issuer: idp2.srv.URL}
	if _, err := s.SaveSSOProvider(ctx, owner, p2, testBase); !errors.Is(err, state.ErrInvalid) || !strings.Contains(err.Error(), "secret again") {
		t.Fatalf("the old issuer's secret went to the new one: %v", err)
	}
	p2.ClientSecret = "shh2"
	// Whoever runs the issuer can be anyone, so an Admin cannot name one.
	boss := state.User{ID: "a", Email: "admin@example.com", Role: state.RoleAdmin}
	if _, err := s.SaveSSOProvider(ctx, boss, p2, testBase); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an Admin named an issuer: %v", err)
	}
	if _, err := s.SaveSSOProvider(ctx, owner, p2, testBase); err != nil {
		t.Fatal(err)
	}
	p2.Name, p2.ClientSecret = "Ours", ""
	if _, err := s.SaveSSOProvider(ctx, boss, p2, testBase); err != nil {
		t.Fatalf("an Admin renames it: %v", err)
	}
	p2.TrustEmail = true
	if _, err := s.SaveSSOProvider(ctx, boss, p2, testBase); !errors.Is(err, ErrForbidden) {
		t.Fatalf("an Admin trusts its emails: %v", err)
	}
	if _, err := s.SaveSSOProvider(ctx, owner, p2, testBase); err != nil {
		t.Fatal(err)
	}
	if u, _ := s.store.UserByID(ctx, dev.ID); len(u.SSO) != 0 {
		t.Fatalf("links kept across issuers: %v", u.SSO)
	}
	// A restart keeps the rule.
	s2, err := New(ctx, store, nil)
	if err != nil || !s2.RequireSSO() {
		t.Fatalf("restart %v", err)
	}
}
