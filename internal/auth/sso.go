package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/Disdemon/DokForge/internal/netguard"
	"github.com/Disdemon/DokForge/internal/state"
)

var (
	// ErrSSORequired is returned for a password sign-in by a member other
	// than the owner when the team requires single sign-on.
	ErrSSORequired = errors.New("this team signs in with single sign-on or a passkey, not a password")
	// ErrSSOFailed is returned when a sign-in at a provider did not work.
	ErrSSOFailed = errors.New("single sign-on did not work")
	// ErrNotMember is returned when nobody with a provider account's
	// verified email is a member, and it may not join.
	ErrNotMember = errors.New("not a member")
)

// NotMemberError names the email nobody is a member with.
type NotMemberError struct{ Email string }

func (e *NotMemberError) Error() string {
	return fmt.Sprintf("no member has the email %s; ask an Admin to add you", e.Email)
}

func (e *NotMemberError) Unwrap() error { return ErrNotMember }

// Where Google and GitHub are; tests point these at stand-ins.
const (
	googleIssuer = "https://accounts.google.com"
	githubWeb    = "https://github.com"
	githubAPI    = "https://api.github.com"
)

// ssoFlowTTL is how long a sign-in at a provider may take.
const ssoFlowTTL = 10 * time.Minute

// ssoState is the sign-ins at providers in progress and the OpenID Connect
// providers' discovered settings.
type ssoState struct {
	mu        sync.Mutex
	flows     map[string]ssoFlow
	providers map[string]cachedOIDC
}

type ssoFlow struct {
	from                            string // the network it was begun from
	provider, verifier, nonce, next string
	expires                         time.Time
}

type cachedOIDC struct {
	p  *oidc.Provider
	at time.Time
}

// SSOButton is a provider on the sign-in page.
type SSOButton struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// SSOProviderView is a provider as Admins see it.
type SSOProviderView struct {
	state.SSOProvider
	HasSecret bool `json:"has_secret"`
	// CallbackURL is what to register at the provider as the redirect URL.
	CallbackURL string `json:"callback_url"`
}

// SSOResult says what a sign-in at a provider did, for the audit log.
type SSOResult struct {
	Provider string
	// Email is the provider account's email, even when the sign-in failed.
	Email string
	// Joined is set when the sign-in made a new member.
	Joined bool
}

// CallbackURL is where a provider sends people back to.
func CallbackURL(base, provider string) string {
	return strings.TrimSuffix(base, "/") + "/api/v1/auth/sso/" + provider + "/callback"
}

func providerName(p state.SSOProvider) string {
	switch p.ID {
	case state.SSOGoogle:
		return "Google"
	case state.SSOGitHub:
		return "GitHub"
	}
	if p.Name != "" {
		return p.Name
	}
	return "Single sign-on"
}

// ssoClient reaches providers, which may run on this server.
var ssoClient = &http.Client{Timeout: 20 * time.Second, Transport: netguard.Transport(netguard.NoMetadata), CheckRedirect: netguard.StayHTTPS}

func (s *Service) httpClient() *http.Client {
	if s.HTTP != nil {
		return s.HTTP
	}
	return ssoClient
}

// SSOButtons lists the providers members can sign in with.
func (s *Service) SSOButtons(ctx context.Context) ([]SSOButton, error) {
	ps, err := s.store.SSOProviders(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]SSOButton, 0, len(ps))
	for _, p := range ps {
		out = append(out, SSOButton{ID: p.ID, Name: providerName(p)})
	}
	return out, nil
}

// ListSSOProviders lists the providers for an Admin, without secrets.
func (s *Service) ListSSOProviders(ctx context.Context, base string) ([]SSOProviderView, error) {
	ps, err := s.store.SSOProviders(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]SSOProviderView, 0, len(ps))
	for _, p := range ps {
		out = append(out, ssoView(p, base))
	}
	return out, nil
}

func ssoView(p state.SSOProvider, base string) SSOProviderView {
	p.Name = providerName(p)
	v := SSOProviderView{SSOProvider: p, HasSecret: p.ClientSecret != "", CallbackURL: CallbackURL(base, p.ID)}
	v.ClientSecret = ""
	return v
}

// SaveSSOProvider adds or changes a provider. An OpenID Connect issuer
// must answer discovery.
func (s *Service) SaveSSOProvider(ctx context.Context, actor state.User, p state.SSOProvider, base string) (SSOProviderView, error) {
	if state.RoleRank(actor.Role) < state.RoleRank(state.RoleAdmin) {
		return SSOProviderView{}, ErrForbidden
	}
	if err := s.checkSSOProvider(ctx, &p); err != nil {
		return SSOProviderView{}, err
	}
	if err := s.mayNameIssuer(ctx, actor, p); err != nil {
		return SSOProviderView{}, err
	}
	p.UpdatedAt = s.now()
	if err := s.store.SaveSSOProvider(ctx, p); err != nil {
		return SSOProviderView{}, err
	}
	s.log.Info("single sign-on provider saved", "provider", p.ID, "by", actor.Email)
	saved, err := s.store.SSOProvider(ctx, p.ID)
	return ssoView(saved, base), err
}

// mayNameIssuer lets only the Owner say which OpenID Connect provider is
// believed. Whoever runs it decides who anyone is, the Owner included, so an
// Admin who could name their own could sign in as the Owner. Google and
// GitHub are believed about emails they have checked, whoever adds them.
func (s *Service) mayNameIssuer(ctx context.Context, actor state.User, p state.SSOProvider) error {
	if p.ID != state.SSOOIDC || actor.Role == state.RoleOwner {
		return nil
	}
	cur, err := s.store.SSOProvider(ctx, p.ID)
	if err != nil && !errors.Is(err, state.ErrNotFound) {
		return err
	}
	if err == nil && cur.Issuer == p.Issuer && (cur.TrustEmail || !p.TrustEmail) {
		return nil
	}
	return fmt.Errorf("%w: only the Owner can add an OpenID Connect provider, or change its issuer or whether its emails are trusted, because it decides who signs in as whom", ErrForbidden)
}

func (s *Service) checkSSOProvider(ctx context.Context, p *state.SSOProvider) error {
	bad := func(format string, a ...any) error {
		return fmt.Errorf("%w: "+format, append([]any{state.ErrInvalid}, a...)...)
	}
	p.ClientID, p.ClientSecret, p.Name = strings.TrimSpace(p.ClientID), strings.TrimSpace(p.ClientSecret), strings.TrimSpace(p.Name)
	switch p.ID {
	case state.SSOGoogle, state.SSOGitHub:
		p.Name, p.Issuer, p.TrustEmail = "", "", false
	case state.SSOOIDC:
		if len(p.Name) > 40 {
			return bad("the name is at most 40 characters")
		}
		p.Issuer = strings.TrimSuffix(strings.TrimSpace(p.Issuer), "/")
		u, err := url.Parse(p.Issuer)
		if err != nil || u.Host == "" || (u.Scheme != "https" && !(u.Scheme == "http" && loopback(u.Hostname()))) {
			return bad("the issuer is the provider's https:// URL, such as https://auth.example.com/application/o/dokforge")
		}
		if _, err := s.oidcProvider(ctx, p.Issuer, true); err != nil {
			return bad("%s does not answer OpenID Connect discovery: %v", p.Issuer, err)
		}
	default:
		return bad("%q is not a provider; use google, github or oidc", p.ID)
	}
	if p.ID != state.SSOGitHub && len(p.JoinOrgs) > 0 {
		return bad("only GitHub sign-ins can join by organisation")
	}
	if p.ClientID == "" || len(p.ClientID) > 300 || len(p.ClientSecret) > 500 {
		return bad("give the client ID and secret of the OAuth app made at the provider")
	}
	if p.JoinRole == "" {
		p.JoinRole = state.RoleViewer
	}
	if p.JoinRole != state.RoleDeveloper && p.JoinRole != state.RoleViewer {
		return bad("people who join are Developers or Viewers")
	}
	domains := []string{}
	for _, d := range p.JoinDomains {
		d = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(d), "@"))
		if d == "" {
			continue
		}
		if !strings.Contains(d, ".") || strings.ContainsAny(d, "@/ :") || len(d) > 253 {
			return bad("%q is not an email domain such as example.com", d)
		}
		if !slices.Contains(domains, d) {
			domains = append(domains, d)
		}
	}
	orgs := []string{}
	for _, o := range p.JoinOrgs {
		o = strings.TrimSpace(o)
		if o == "" {
			continue
		}
		if strings.ContainsAny(o, "/ @") || len(o) > 39 {
			return bad("%q is not a GitHub organisation name", o)
		}
		if !slices.ContainsFunc(orgs, func(x string) bool { return strings.EqualFold(x, o) }) {
			orgs = append(orgs, o)
		}
	}
	projects := []string{}
	for _, n := range p.JoinProjects {
		if n = strings.TrimSpace(n); n != "" && !slices.Contains(projects, n) {
			projects = append(projects, n)
		}
	}
	p.JoinDomains, p.JoinOrgs, p.JoinProjects = domains, orgs, projects
	return nil
}

func loopback(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// DeleteSSOProvider removes a provider and unlinks the accounts there. The
// last one stays while the team requires single sign-on.
func (s *Service) DeleteSSOProvider(ctx context.Context, actor state.User, id string) error {
	if state.RoleRank(actor.Role) < state.RoleRank(state.RoleAdmin) {
		return ErrForbidden
	}
	if s.RequireSSO() {
		ps, err := s.store.SSOProviders(ctx)
		if err != nil {
			return err
		}
		if len(ps) == 1 && ps[0].ID == id {
			return fmt.Errorf("%w: the team requires single sign-on; turn that off first", state.ErrConflict)
		}
	}
	if err := s.store.DeleteSSOProvider(ctx, id); err != nil {
		return err
	}
	s.log.Info("single sign-on provider removed", "provider", id, "by", actor.Email)
	return nil
}

// oidcProvider discovers an OpenID Connect provider, keeping what it found
// for an hour.
func (s *Service) oidcProvider(ctx context.Context, issuer string, fresh bool) (*oidc.Provider, error) {
	s.sso.mu.Lock()
	c, ok := s.sso.providers[issuer]
	s.sso.mu.Unlock()
	if ok && !fresh && s.now().Sub(c.at) < time.Hour {
		return c.p, nil
	}
	p, err := oidc.NewProvider(oidc.ClientContext(ctx, s.httpClient()), issuer)
	if err != nil {
		return nil, err
	}
	s.sso.mu.Lock()
	if s.sso.providers == nil {
		s.sso.providers = map[string]cachedOIDC{}
	}
	s.sso.providers[issuer] = cachedOIDC{p: p, at: s.now()}
	s.sso.mu.Unlock()
	return p, nil
}

func (s *Service) issuer(p state.SSOProvider) string {
	if p.ID == state.SSOGoogle {
		return cmpOr(s.GoogleIssuer, googleIssuer)
	}
	return p.Issuer
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// oauthConfig is a provider's OAuth settings, and its OpenID Connect
// provider unless it is GitHub.
func (s *Service) oauthConfig(ctx context.Context, p state.SSOProvider, base string) (*oauth2.Config, *oidc.Provider, error) {
	cfg := &oauth2.Config{ClientID: p.ClientID, ClientSecret: p.ClientSecret, RedirectURL: CallbackURL(base, p.ID)}
	if p.ID == state.SSOGitHub {
		web := cmpOr(s.GitHubURL, githubWeb)
		cfg.Endpoint = oauth2.Endpoint{AuthURL: web + "/login/oauth/authorize", TokenURL: web + "/login/oauth/access_token"}
		cfg.Scopes = []string{"read:user", "user:email"}
		if len(p.JoinOrgs) > 0 {
			cfg.Scopes = append(cfg.Scopes, "read:org")
		}
		return cfg, nil, nil
	}
	op, err := s.oidcProvider(ctx, s.issuer(p), false)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: cannot reach %s: %v", ErrSSOFailed, providerName(p), err)
	}
	cfg.Endpoint = op.Endpoint()
	cfg.Scopes = []string{oidc.ScopeOpenID, "email", "profile"}
	return cfg, op, nil
}

// StartSSO begins a sign-in at a provider. It returns where to send the
// browser, and the flow's ID, which the browser keeps in a cookie and
// FinishSSO checks. next is where to go after, a path on this site.
func (s *Service) StartSSO(ctx context.Context, id, base, next string, c Client) (authURL, flowID string, err error) {
	p, err := s.store.SSOProvider(ctx, id)
	if errors.Is(err, state.ErrNotFound) {
		return "", "", fmt.Errorf("%w: %s sign-in is not set up", ErrSSOFailed, id)
	}
	if err != nil {
		return "", "", err
	}
	cfg, _, err := s.oauthConfig(ctx, p, base)
	if err != nil {
		return "", "", err
	}
	if flowID, err = newSecret(); err != nil {
		return "", "", err
	}
	nonce, err := newSecret()
	if err != nil {
		return "", "", err
	}
	f := ssoFlow{from: Network(c.Address), provider: id, verifier: oauth2.GenerateVerifier(), nonce: nonce, next: SafeNext(next), expires: s.now().Add(ssoFlowTTL)}
	s.sso.mu.Lock()
	if s.sso.flows == nil {
		s.sso.flows = map[string]ssoFlow{}
	}
	makeRoom(s.sso.flows, s.now(), f.from, func(f ssoFlow) (string, time.Time) { return f.from, f.expires })
	s.sso.flows[flowID] = f
	s.sso.mu.Unlock()
	opts := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(f.verifier)}
	if p.ID != state.SSOGitHub {
		opts = append(opts, oidc.Nonce(nonce))
	}
	if p.ID == state.SSOGoogle {
		opts = append(opts, oauth2.SetAuthURLParam("prompt", "select_account"))
	}
	return cfg.AuthCodeURL(flowID, opts...), flowID, nil
}

// SafeNext keeps a path on this site to go to after signing in, or "/".
func SafeNext(next string) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.ContainsAny(next, "\\\r\n") || len(next) > 6000 {
		return "/"
	}
	return next
}

// ssoAccount is who a provider says signed in.
type ssoAccount struct {
	Subject string
	// Emails are the verified ones, the primary first.
	Emails []string
	// Unverified is the email when the provider has not verified it.
	Unverified string
	Orgs       []string
}

// FinishSSO completes a sign-in at a provider: it checks the flow the
// browser's cookie names is the one the provider sent back, swaps the code
// for who signed in, finds or makes the member, and starts a session.
// next is where to go after.
func (s *Service) FinishSSO(ctx context.Context, id, base, flowID, cookie, code string, c Client) (ns NewSession, next string, res SSOResult, err error) {
	res.Provider = id
	undo, err := s.attempt(addressLimit(c))
	if err != nil {
		return NewSession{}, "", res, err
	}
	defer func() {
		if err == nil {
			undo()
		}
	}()
	s.sso.mu.Lock()
	f, ok := s.sso.flows[flowID]
	delete(s.sso.flows, flowID)
	s.sso.mu.Unlock()
	if flowID == "" || !ok || cookie != flowID || f.provider != id || !s.now().Before(f.expires) {
		return NewSession{}, "", res, fmt.Errorf("%w: the sign-in was started in another browser or took too long; try again", ErrSSOFailed)
	}
	next = f.next
	p, err := s.store.SSOProvider(ctx, id)
	if err != nil {
		return NewSession{}, next, res, err
	}
	cfg, op, err := s.oauthConfig(ctx, p, base)
	if err != nil {
		return NewSession{}, next, res, err
	}
	hctx := context.WithValue(ctx, oauth2.HTTPClient, s.httpClient())
	tok, err := cfg.Exchange(hctx, code, oauth2.VerifierOption(f.verifier))
	if err != nil {
		s.log.Warn("single sign-on code exchange failed", "provider", id, "err", err)
		return NewSession{}, next, res, fmt.Errorf("%w: %s did not accept the sign-in", ErrSSOFailed, providerName(p))
	}
	var acct ssoAccount
	if op != nil {
		acct, err = s.oidcAccount(ctx, p, op, tok, f.nonce)
	} else {
		acct, err = s.githubAccount(hctx, tok, len(p.JoinOrgs) > 0)
	}
	if err != nil {
		return NewSession{}, next, res, err
	}
	res.Email = cmpOr(firstOf(acct.Emails), acct.Unverified)
	u, joined, err := s.ssoMember(ctx, p, acct)
	if err != nil {
		return NewSession{}, next, res, err
	}
	res.Joined, res.Email = joined, u.Email
	ns, err = s.startSession(ctx, u, c, state.SignInSSO(id))
	if err == nil {
		s.log.Info("signed in", "email", u.Email, "provider", id, "address", c.Address, "joined", joined)
	}
	return ns, next, res, err
}

func firstOf(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}

func (s *Service) oidcAccount(ctx context.Context, p state.SSOProvider, op *oidc.Provider, tok *oauth2.Token, nonce string) (ssoAccount, error) {
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		return ssoAccount{}, fmt.Errorf("%w: %s sent no ID token", ErrSSOFailed, providerName(p))
	}
	idt, err := op.Verifier(&oidc.Config{ClientID: p.ClientID, Now: s.now}).Verify(oidc.ClientContext(ctx, s.httpClient()), raw)
	if err != nil {
		s.log.Warn("single sign-on ID token refused", "provider", p.ID, "err", err)
		return ssoAccount{}, fmt.Errorf("%w: %s sent an ID token that does not check out", ErrSSOFailed, providerName(p))
	}
	if idt.Nonce != nonce {
		return ssoAccount{}, fmt.Errorf("%w: the ID token is for another sign-in", ErrSSOFailed)
	}
	var claims struct {
		Email         string `json:"email"`
		EmailVerified any    `json:"email_verified"`
	}
	if err := idt.Claims(&claims); err != nil {
		return ssoAccount{}, fmt.Errorf("%w: %v", ErrSSOFailed, err)
	}
	acct := ssoAccount{Subject: idt.Subject}
	email := strings.TrimSpace(claims.Email)
	if email == "" {
		return ssoAccount{}, fmt.Errorf("%w: %s sent no email address; allow the email scope", ErrSSOFailed, providerName(p))
	}
	verified := false
	switch v := claims.EmailVerified.(type) {
	case bool:
		verified = v
	case string: // some providers send "true"
		verified = v == "true"
	case nil:
		verified = p.ID == state.SSOOIDC && p.TrustEmail
	}
	if verified {
		acct.Emails = []string{email}
	} else {
		acct.Unverified = email
	}
	return acct, nil
}

func (s *Service) githubAccount(ctx context.Context, tok *oauth2.Token, orgs bool) (ssoAccount, error) {
	api := cmpOr(s.GitHubAPI, githubAPI)
	get := func(path string, v any) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, api+path, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		tok.SetAuthHeader(req)
		resp, err := s.httpClient().Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("GitHub answered %s for %s", resp.Status, path)
		}
		return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(v)
	}
	var user struct {
		ID int64 `json:"id"`
	}
	var emails []githubEmail
	if err := get("/user", &user); err != nil || user.ID == 0 {
		return ssoAccount{}, fmt.Errorf("%w: cannot read your GitHub account: %v", ErrSSOFailed, err)
	}
	if err := get("/user/emails", &emails); err != nil {
		return ssoAccount{}, fmt.Errorf("%w: cannot read your GitHub email addresses: %v", ErrSSOFailed, err)
	}
	acct := ssoAccount{Subject: strconv.FormatInt(user.ID, 10)}
	// The primary email first.
	slices.SortStableFunc(emails, func(a, b githubEmail) int {
		switch {
		case a.Primary == b.Primary:
			return 0
		case a.Primary:
			return -1
		}
		return 1
	})
	for _, e := range emails {
		switch {
		case e.Verified && !strings.HasSuffix(e.Email, "@users.noreply.github.com"):
			acct.Emails = append(acct.Emails, e.Email)
		case acct.Unverified == "":
			acct.Unverified = e.Email
		}
	}
	if orgs {
		var ms []struct {
			Organization struct {
				Login string `json:"login"`
			} `json:"organization"`
		}
		if err := get("/user/memberships/orgs?state=active&per_page=100", &ms); err != nil {
			s.log.Warn("cannot list GitHub organisations", "err", err)
		}
		for _, m := range ms {
			acct.Orgs = append(acct.Orgs, m.Organization.Login)
		}
	}
	return acct, nil
}

type githubEmail struct {
	Email    string `json:"email"`
	Verified bool   `json:"verified"`
	Primary  bool   `json:"primary"`
}

// ssoMember finds the member a provider account belongs to: the one it is
// linked to, else the member with one of its verified emails, linking it.
// Else, if the provider lets its domain or organisation join, it makes a
// member.
func (s *Service) ssoMember(ctx context.Context, p state.SSOProvider, acct ssoAccount) (state.User, bool, error) {
	now := s.now()
	email := firstOf(acct.Emails)
	u, err := s.store.UserByIdentity(ctx, p.ID, acct.Subject, cmpOr(email, acct.Unverified), now)
	if err == nil {
		return u, false, nil
	}
	if !errors.Is(err, state.ErrNotFound) {
		return state.User{}, false, err
	}
	if email == "" {
		what := "has no verified email address"
		if acct.Unverified != "" {
			what = "email " + acct.Unverified + " is not verified there"
		}
		return state.User{}, false, fmt.Errorf("%w: your %s account's %s", ErrSSOFailed, providerName(p), what)
	}
	link := func(u state.User) error {
		return s.store.LinkIdentity(ctx, state.Identity{Provider: p.ID, Subject: acct.Subject, UserID: u.ID, Email: email, CreatedAt: now})
	}
	for _, e := range acct.Emails {
		u, err := s.store.UserByEmail(ctx, e)
		if errors.Is(err, state.ErrNotFound) {
			continue
		}
		if err != nil {
			return state.User{}, false, err
		}
		if err := link(u); err != nil {
			return state.User{}, false, err
		}
		s.log.Info("single sign-on account linked", "email", u.Email, "provider", p.ID)
		u, err = s.store.UserByID(ctx, u.ID)
		return u, false, err
	}
	if !mayJoin(p, acct) {
		return state.User{}, false, &NotMemberError{Email: email}
	}
	u, err = s.store.CreateUser(ctx, state.User{Email: email, Role: p.JoinRole, AllProjects: len(p.JoinProjects) == 0,
		Projects: p.JoinProjects, CreatedAt: now}, false)
	if err != nil {
		return state.User{}, false, err
	}
	if err := link(u); err != nil {
		return state.User{}, false, err
	}
	s.log.Info("member joined by single sign-on", "email", u.Email, "provider", p.ID, "role", u.Role)
	u, err = s.store.UserByID(ctx, u.ID)
	return u, true, err
}

// mayJoin reports whether a provider lets someone who is not a member join:
// their verified email's domain, or one of their GitHub organisations, is
// one it names.
func mayJoin(p state.SSOProvider, acct ssoAccount) bool {
	for _, e := range acct.Emails {
		if _, domain, ok := strings.Cut(e, "@"); ok && slices.Contains(p.JoinDomains, strings.ToLower(domain)) {
			return true
		}
	}
	for _, o := range acct.Orgs {
		if slices.ContainsFunc(p.JoinOrgs, func(x string) bool { return strings.EqualFold(x, o) }) {
			return true
		}
	}
	return false
}
