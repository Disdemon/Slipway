package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"github.com/Disdemon/Slipway/internal/state"
)

// AI tools sign in with a member's account (ADR-106). slipd is the OAuth 2.1
// authorization server of its own MCP server: a tool sends the member's
// browser to the dashboard's /connect page, the member says yes, and the
// tool trades the code it gets for a token that lasts an hour and a key that
// renews it. There are no client secrets: PKCE ties a code to the tool that
// asked for it.
const (
	aiCodeTTL   = 5 * time.Minute
	aiTokenTTL  = time.Hour
	aiRenewTTL  = 30 * 24 * time.Hour
	aiRepeatTTL = time.Minute
	aiPageTTL   = time.Hour

	maxAIName   = 80
	maxAIPage   = 16 << 10
	maxClientID = 2000
	// clientPrefix starts the client IDs slipd gives out.
	clientPrefix = "app."
	renewPrefix  = "slipr_"
)

// OAuthError is an answer to a tool, with a code from the OAuth standards.
type OAuthError struct {
	Code   string
	Reason string
}

func (e *OAuthError) Error() string { return e.Reason }

func oauthErr(code, format string, a ...any) error {
	return &OAuthError{Code: code, Reason: fmt.Sprintf(format, a...)}
}

// AITool is a tool that asks to sign in.
type AITool struct {
	// Name is what it calls itself.
	Name string `json:"name"`
	// Site is the domain that says so, when the tool's client ID is a page
	// there. Without one nobody vouches for the name.
	Site string `json:"site,omitempty"`

	id        string
	redirects []string
}

// aiCode is a code a member's yes made, until the tool trades it.
type aiCode struct {
	tool, redirect, challenge, resource, name string
	user                                      state.User
	spec                                      TokenSpec
	expires                                   time.Time
	// used is the token it was traded for.
	used string
}

type aiState struct {
	mu    sync.Mutex
	codes map[string]*aiCode
	pages map[string]aiPage
	// renewing runs one renewal at a time, and recent holds its answers for
	// a minute: a tool whose answer got lost, or two windows of one tool,
	// ask again with the same key and are no thieves.
	renewing sync.Mutex
	recent   map[string]aiRecent
}

type aiPage struct {
	tool    AITool
	expires time.Time
}

type aiRecent struct {
	tool    string
	tokens  AITokens
	expires time.Time
}

// RegisterAITool gives a tool that has no page of its own a client ID. The
// ID holds the tool's name and addresses, so nothing is stored: anyone may
// register, and a flood of registrations fills nothing.
func (s *Service) RegisterAITool(name string, redirects []string) (AITool, error) {
	name = cleanName(name)
	if name == "" {
		name = "An AI tool"
	}
	if len(redirects) == 0 || len(redirects) > 10 {
		return AITool{}, oauthErr("invalid_redirect_uri", "give 1 to 10 redirect_uris")
	}
	for _, u := range redirects {
		if err := checkRedirect(u); err != nil {
			return AITool{}, err
		}
	}
	raw, err := json.Marshal(registered{Name: name, Redirects: redirects})
	if err != nil {
		return AITool{}, err
	}
	t := AITool{Name: name, id: clientPrefix + base64.RawURLEncoding.EncodeToString(raw), redirects: redirects}
	if len(t.id) > maxClientID {
		return AITool{}, oauthErr("invalid_client_metadata", "the redirect_uris are too long")
	}
	return t, nil
}

// ID is the tool's OAuth client ID.
func (t AITool) ID() string { return t.id }

type registered struct {
	Name      string   `json:"n"`
	Redirects []string `json:"r"`
}

// aiTool finds a tool by its client ID: one slipd gave out, or the address
// of the page where the tool describes itself.
func (s *Service) aiTool(ctx context.Context, id string) (AITool, error) {
	if len(id) > maxClientID {
		return AITool{}, oauthErr("invalid_client", "the client_id is too long")
	}
	if enc, ok := strings.CutPrefix(id, clientPrefix); ok {
		var r registered
		raw, err := base64.RawURLEncoding.DecodeString(enc)
		if err == nil {
			err = json.Unmarshal(raw, &r)
		}
		if err != nil {
			return AITool{}, oauthErr("invalid_client", "Slipway did not give out this client_id")
		}
		// Checked again: anyone can write such an ID.
		t, err := s.RegisterAITool(r.Name, r.Redirects)
		t.id = id
		return t, err
	}
	u, err := url.Parse(id)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" || strings.Trim(u.Path, "/") == "" || !ascii(u.Host) ||
		slices.ContainsFunc(strings.Split(u.Path, "/"), func(p string) bool { return p == "." || p == ".." }) {
		return AITool{}, oauthErr("invalid_client", "Slipway does not know this client_id")
	}
	s.ai.mu.Lock()
	p, ok := s.ai.pages[id]
	s.ai.mu.Unlock()
	if ok && s.now().Before(p.expires) {
		return p.tool, nil
	}
	t, err := s.fetchAITool(ctx, id, u.Hostname())
	if err != nil {
		return AITool{}, err
	}
	s.ai.mu.Lock()
	defer s.ai.mu.Unlock()
	if s.ai.pages == nil || len(s.ai.pages) >= 200 {
		s.ai.pages = map[string]aiPage{}
	}
	s.ai.pages[id] = aiPage{tool: t, expires: s.now().Add(aiPageTTL)}
	return t, nil
}

func (s *Service) fetchAITool(ctx context.Context, id, site string) (AITool, error) {
	bad := func(why string) error {
		return oauthErr("invalid_client", "the page that describes this tool, on %s, %s", site, why)
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, id, nil)
	if err != nil {
		return AITool{}, bad("has no valid address")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "slipway")
	client := s.AITools
	if client == nil {
		client = publicOnly
	}
	resp, err := client.Do(req)
	if err != nil {
		s.log.Warn("AI tool's page did not load", "site", site, "err", err)
		return AITool{}, bad("did not load")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return AITool{}, bad(fmt.Sprintf("answered %d", resp.StatusCode))
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAIPage+1))
	if err != nil || len(raw) > maxAIPage {
		return AITool{}, bad("is too long or broke off")
	}
	var doc struct {
		ClientID     string   `json:"client_id"`
		ClientName   string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return AITool{}, bad("is not JSON")
	}
	name := cleanName(doc.ClientName)
	switch {
	case doc.ClientID != id:
		return AITool{}, bad("describes another tool")
	case name == "" || len(doc.RedirectURIs) == 0:
		return AITool{}, bad("has no name or redirect_uris")
	}
	return AITool{Name: name, Site: site, id: id, redirects: doc.RedirectURIs}, nil
}

// publicOnly reaches public addresses and follows no redirects: the address
// comes from whoever made the sign-in link, and slipd stands where private
// networks and cloud metadata are in reach. The address is checked as it is
// dialed, after the name was looked up.
var publicOnly = &http.Client{
	Timeout:       8 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Transport: &http.Transport{
		DialContext: (&net.Dialer{Timeout: 5 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return err
			}
			if !publicAddr(ap.Addr()) {
				return errors.New("not a public address")
			}
			return nil
		}}).DialContext,
		TLSHandshakeTimeout: 5 * time.Second,
		DisableKeepAlives:   true,
	},
}

// notPublic are ranges besides those netip knows that lead somewhere else
// than the internet, or to an IPv4 address inside an IPv6 one.
var notPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/16"), netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("2001::/32"),
}

func publicAddr(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsGlobalUnicast() && !a.IsPrivate() && !slices.ContainsFunc(notPublic, func(p netip.Prefix) bool { return p.Contains(a) })
}

// cleanName keeps what a tool calls itself to one short line.
func cleanName(name string) string {
	name = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, name)), " ")
	return strings.TrimSpace(truncate(name, maxAIName))
}

// editors are the apps on a person's computer that open their own kind of
// address. Others must use one named after a domain, such as com.example.app.
var editors = []string{"cursor", "vscode", "vscode-insiders", "windsurf"}

// ascii reports whether a host has only plain letters. Others can look like a
// domain people know; a real tool writes them as xn--, and so are they shown.
func ascii(host string) bool {
	return !strings.ContainsFunc(host, func(r rune) bool { return r > unicode.MaxASCII })
}

// checkRedirect checks an address a tool wants the browser sent back to:
// a website over HTTPS, an app listening on this computer, or an app that
// opens its own kind of address.
func checkRedirect(raw string) error {
	u, err := url.Parse(raw)
	switch {
	case err != nil || len(raw) > 500 || u.Fragment != "" || u.User != nil || u.Opaque != "" || !ascii(u.Host):
	case u.Scheme == "https" && u.Host != "":
		return nil
	case u.Scheme == "http" && loopback(u.Hostname()):
		return nil
	case slices.Contains(editors, u.Scheme), strings.Contains(u.Scheme, "."):
		return nil
	}
	return oauthErr("invalid_redirect_uri", "a redirect_uri must be an https address, http on localhost, or an app's own scheme")
}

// mayReturnTo reports whether the tool named the address. An app on this
// computer listens on a port that is free at the time, so for those the port
// may differ (RFC 8252).
func (t AITool) mayReturnTo(redirect string) bool {
	if checkRedirect(redirect) != nil {
		return false
	}
	if slices.Contains(t.redirects, redirect) {
		return true
	}
	u, _ := url.Parse(redirect)
	if u.Scheme != "http" || !loopback(u.Hostname()) {
		return false
	}
	return slices.ContainsFunc(t.redirects, func(r string) bool {
		v, err := url.Parse(r)
		return err == nil && v.Scheme == "http" && v.Hostname() == u.Hostname() && v.EscapedPath() == u.EscapedPath() && v.RawQuery == u.RawQuery
	})
}

// AIRequest is what a tool put in the address of the /connect page.
type AIRequest struct {
	ClientID            string `json:"client_id"`
	RedirectURI         string `json:"redirect_uri"`
	ResponseType        string `json:"response_type"`
	CodeChallenge       string `json:"code_challenge"`
	CodeChallengeMethod string `json:"code_challenge_method"`
	Resource            string `json:"resource,omitempty"`
	State               string `json:"state,omitempty"`
}

// AISignIn is what a member is asked to allow.
type AISignIn struct {
	Tool AITool `json:"tool"`
	// ReturnsTo is the site the browser goes to next. It is empty when that
	// is an app on the member's own computer.
	ReturnsTo string `json:"returns_to,omitempty"`
}

// mcpAt is the address of the MCP server, which the tokens are for.
func mcpAt(origin string) string { return origin + "/mcp" }

func rightResource(resource, origin string) bool {
	return resource == "" || strings.EqualFold(strings.TrimSuffix(resource, "/"), mcpAt(origin)) || strings.EqualFold(strings.TrimSuffix(resource, "/"), origin)
}

// CheckAISignIn checks a tool's request, for the page that asks the member.
// origin is where the dashboard is, as https://slip.example.com.
func (s *Service) CheckAISignIn(ctx context.Context, r AIRequest, origin string) (AISignIn, error) {
	t, err := s.aiTool(ctx, r.ClientID)
	if err != nil {
		return AISignIn{}, err
	}
	switch {
	case !t.mayReturnTo(r.RedirectURI):
		return AISignIn{}, oauthErr("invalid_request", "%s asks to be sent to an address it did not name before", t.Name)
	case r.ResponseType != "code":
		return AISignIn{}, oauthErr("unsupported_response_type", "%s asks for a kind of sign-in Slipway does not have", t.Name)
	case r.CodeChallengeMethod != "S256" || len(r.CodeChallenge) != 43:
		return AISignIn{}, oauthErr("invalid_request", "%s does not protect its sign-in with PKCE (S256)", t.Name)
	case len(r.State) > 2000:
		return AISignIn{}, oauthErr("invalid_request", "the state is too long")
	case !rightResource(r.Resource, origin):
		return AISignIn{}, oauthErr("invalid_target", "%s asks for access to %s, and this is %s", t.Name, r.Resource, origin)
	}
	out := AISignIn{Tool: t}
	if u, err := url.Parse(r.RedirectURI); err == nil && u.Scheme == "https" {
		out.ReturnsTo = u.Host
	}
	return out, nil
}

// AnswerAISignIn makes the address to send the browser back to, with a code
// when the member said yes, within spec, and with a refusal otherwise. It
// also returns the tool's name.
func (s *Service) AnswerAISignIn(ctx context.Context, u state.User, r AIRequest, origin string, allow bool, spec TokenSpec) (to, tool string, err error) {
	in, err := s.CheckAISignIn(ctx, r, origin)
	if err != nil {
		return "", "", err
	}
	back, err := url.Parse(r.RedirectURI)
	if err != nil {
		return "", "", err
	}
	q := back.Query()
	q.Set("iss", origin)
	if r.State != "" {
		q.Set("state", r.State)
	}
	if !allow {
		q.Set("error", "access_denied")
		q.Set("error_description", "the person did not allow it")
		back.RawQuery = q.Encode()
		return back.String(), in.Tool.Name, nil
	}
	for _, p := range spec.Projects {
		if !u.CanReach(p) {
			return "", "", fmt.Errorf("%w: project %s does not exist", state.ErrInvalid, p)
		}
	}
	code, err := newSecret()
	if err != nil {
		return "", "", err
	}
	s.ai.mu.Lock()
	defer s.ai.mu.Unlock()
	if s.ai.codes == nil {
		s.ai.codes = map[string]*aiCode{}
	}
	for k, c := range s.ai.codes {
		if !s.now().Before(c.expires) {
			delete(s.ai.codes, k)
		}
	}
	if len(s.ai.codes) >= 10_000 {
		return "", "", fmt.Errorf("%w: too many sign-ins at once; try again in a few minutes", ErrRateLimited)
	}
	s.ai.codes[code] = &aiCode{tool: r.ClientID, redirect: r.RedirectURI, challenge: r.CodeChallenge, resource: origin, name: in.Tool.Name,
		user: u, spec: spec, expires: s.now().Add(aiCodeTTL)}
	q.Set("code", code)
	back.RawQuery = q.Encode()
	return back.String(), in.Tool.Name, nil
}

// AITokens is the answer that gives a tool its access.
type AITokens struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
}

// AITrade is what a tool sends to get or renew a token.
type AITrade struct {
	GrantType, ClientID, Resource   string
	Code, RedirectURI, CodeVerifier string
	RefreshToken                    string
}

var errGrant = oauthErr("invalid_grant", "this code or refresh token does not work, or no longer; sign in again")

// TradeAI gives a tool a token for its code, or for its renewal key.
func (s *Service) TradeAI(ctx context.Context, t AITrade, origin string) (AITokens, error) {
	if !rightResource(t.Resource, origin) {
		return AITokens{}, oauthErr("invalid_target", "tokens from here work only for %s", mcpAt(origin))
	}
	switch t.GrantType {
	case "authorization_code":
		return s.tradeCode(ctx, t, origin)
	case "refresh_token":
		return s.renewAI(ctx, t)
	}
	return AITokens{}, oauthErr("unsupported_grant_type", "grant_type is authorization_code or refresh_token")
}

func (s *Service) tradeCode(ctx context.Context, t AITrade, origin string) (AITokens, error) {
	ctx, cancel := finish(ctx)
	defer cancel()
	s.ai.mu.Lock()
	defer s.ai.mu.Unlock()
	c := s.ai.codes[t.Code]
	if c == nil || t.Code == "" || !s.now().Before(c.expires) {
		return AITokens{}, errGrant
	}
	if c.used != "" {
		// Two hold this code, and one of them stole it: neither keeps access.
		delete(s.ai.codes, t.Code)
		s.log.Warn("an AI tool's sign-in code was used twice; its access was ended", "email", c.user.Email, "tool", c.name)
		if err := s.store.DeleteAPIToken(ctx, c.user.ID, c.used); err != nil && !errors.Is(err, state.ErrNotFound) {
			return AITokens{}, err
		}
		return AITokens{}, errGrant
	}
	sum := sha256.Sum256([]byte(t.CodeVerifier))
	proof := base64.RawURLEncoding.EncodeToString(sum[:])
	if c.tool != t.ClientID || c.redirect != t.RedirectURI || c.resource != origin || subtle.ConstantTimeCompare([]byte(proof), []byte(c.challenge)) != 1 {
		return AITokens{}, errGrant
	}
	// Nor does a code outlive the password the member had when they said yes.
	u, err := s.store.UserByEmail(ctx, c.user.Email)
	if errors.Is(err, state.ErrNotFound) || err == nil && (u.ID != c.user.ID || u.PasswordHash != c.user.PasswordHash) {
		return AITokens{}, errGrant
	}
	if err != nil {
		return AITokens{}, err
	}
	family, err := newSecret()
	if err != nil {
		return AITokens{}, err
	}
	out, next, err := s.newAITokens(family)
	if err != nil {
		return AITokens{}, err
	}
	tok, err := s.store.CreateAPIToken(ctx, state.APIToken{FamilyHash: digest(family), UserID: c.user.ID, Name: c.name, Hash: next.Hash, Prefix: next.Prefix, CreatedAt: s.now(),
		ReadOnly: c.spec.ReadOnly, Projects: c.spec.Projects, ExpiresAt: &next.ExpiresAt, Client: c.tool, RenewHash: next.RenewHash, RenewBy: &next.RenewBy})
	if errors.Is(err, state.ErrInvalid) || errors.Is(err, state.ErrConflict) {
		return AITokens{}, oauthErr("invalid_grant", "%s", err)
	}
	if err != nil {
		return AITokens{}, err
	}
	c.used = tok.ID
	s.log.Info("AI tool signed in", "email", c.user.Email, "token", tok.ID, "tool", c.name)
	return out, nil
}

func (s *Service) renewAI(ctx context.Context, t AITrade) (AITokens, error) {
	family, _, ok := strings.Cut(strings.TrimPrefix(t.RefreshToken, renewPrefix), ".")
	if !ok || !strings.HasPrefix(t.RefreshToken, renewPrefix) || len(t.RefreshToken) > 200 {
		return AITokens{}, errGrant
	}
	ctx, cancel := finish(ctx)
	defer cancel()
	s.ai.renewing.Lock()
	defer s.ai.renewing.Unlock()
	key := digest(t.RefreshToken)
	for k, r := range s.ai.recent {
		if !s.now().Before(r.expires) {
			delete(s.ai.recent, k)
		}
	}
	if r, ok := s.ai.recent[string(key)]; ok {
		if r.tool != t.ClientID {
			return AITokens{}, errGrant
		}
		return r.tokens, nil
	}
	out, next, err := s.newAITokens(family)
	if err != nil {
		return AITokens{}, err
	}
	_, err = s.store.RenewAPIToken(ctx, key, digest(family), t.ClientID, next, s.now())
	if errors.Is(err, state.ErrConflict) {
		s.log.Warn("an AI tool's old refresh token was used again; its access was ended")
		return AITokens{}, errGrant
	}
	if errors.Is(err, state.ErrNotFound) {
		return AITokens{}, errGrant
	}
	if err != nil {
		return AITokens{}, err
	}
	if s.ai.recent == nil {
		s.ai.recent = map[string]aiRecent{}
	}
	s.ai.recent[string(key)] = aiRecent{tool: t.ClientID, tokens: out, expires: s.now().Add(aiRepeatTTL)}
	return out, nil
}

// finish lets a trade run to its end when the tool hangs up: one that is
// half done would look like a stolen key when the tool asks again.
func finish(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
}

func (s *Service) newAITokens(family string) (AITokens, state.Renewal, error) {
	a, err := newSecret()
	if err != nil {
		return AITokens{}, state.Renewal{}, err
	}
	r, err := newSecret()
	if err != nil {
		return AITokens{}, state.Renewal{}, err
	}
	out := AITokens{AccessToken: TokenPrefix + a, TokenType: "Bearer", ExpiresIn: int(aiTokenTTL / time.Second), RefreshToken: renewPrefix + family + "." + r}
	return out, state.Renewal{Hash: digest(out.AccessToken), Prefix: out.AccessToken[:len(TokenPrefix)+6], RenewHash: digest(out.RefreshToken),
		ExpiresAt: s.now().Add(aiTokenTTL), RenewBy: s.now().Add(aiRenewTTL)}, nil
}
