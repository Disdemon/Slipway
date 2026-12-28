package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/Slipway/internal/state"
)

const origin = "https://slip.example.com"

func aiOwner(t *testing.T, s *Service) state.User {
	t.Helper()
	u, err := s.CreateUser(context.Background(), "me@example.com", pw, true)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func oauthCode(err error) string {
	var oe *OAuthError
	if errors.As(err, &oe) {
		return oe.Code
	}
	return ""
}

const verifier = "a-verifier-of-forty-three-characters-or-more-0"

func challenge() string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func request(id, redirect string) AIRequest {
	return AIRequest{ClientID: id, RedirectURI: redirect, ResponseType: "code", CodeChallenge: challenge(), CodeChallengeMethod: "S256", Resource: origin + "/mcp", State: "s1"}
}

// signIn says yes and returns the code.
func signIn(t *testing.T, s *Service, u state.User, r AIRequest, spec TokenSpec) string {
	t.Helper()
	to, _, err := s.AnswerAISignIn(context.Background(), u, r, origin, true, spec)
	if err != nil {
		t.Fatal(err)
	}
	back, err := url.Parse(to)
	if err != nil || !strings.HasPrefix(to, r.RedirectURI) || back.Query().Get("state") != "s1" || back.Query().Get("iss") != origin {
		t.Fatalf("sent to %s: %v", to, err)
	}
	return back.Query().Get("code")
}

func TestAIToolSignsIn(t *testing.T) {
	ctx := context.Background()
	s, now := newService(t)
	u := aiOwner(t, s)
	tool, err := s.RegisterAITool("  Claude\x00 Code\n", []string{"http://localhost/callback"})
	if err != nil || tool.Name != "Claude Code" {
		t.Fatalf("%+v %v", tool, err)
	}
	// The port may differ on the person's own computer.
	r := request(tool.ID(), "http://localhost:49152/callback")
	in, err := s.CheckAISignIn(ctx, r, origin)
	if err != nil || in.Tool.Name != "Claude Code" || in.Tool.Site != "" || in.ReturnsTo != "" {
		t.Fatalf("%+v %v", in, err)
	}
	code := signIn(t, s, u, r, TokenSpec{ReadOnly: true})
	trade := AITrade{GrantType: "authorization_code", ClientID: tool.ID(), Code: code, RedirectURI: r.RedirectURI, CodeVerifier: verifier, Resource: r.Resource}

	for name, change := range map[string]func(*AITrade){
		"another verifier": func(t *AITrade) { t.CodeVerifier = verifier + "x" },
		"no verifier":      func(t *AITrade) { t.CodeVerifier = "" },
		"another tool":     func(t *AITrade) { t.ClientID = "app.x" },
		"another address":  func(t *AITrade) { t.RedirectURI = "http://localhost:1/callback" },
		"no code":          func(t *AITrade) { t.Code = "" },
	} {
		wrong := trade
		change(&wrong)
		if _, err := s.TradeAI(ctx, wrong, origin); oauthCode(err) != "invalid_grant" {
			t.Errorf("%s: %v", name, err)
		}
	}
	elsewhere := trade
	elsewhere.Resource = "https://other.example.com/mcp"
	if _, err := s.TradeAI(ctx, elsewhere, origin); oauthCode(err) != "invalid_target" {
		t.Errorf("another server: %v", err)
	}
	first, err := s.TradeAI(ctx, trade, origin)
	if err != nil || first.TokenType != "Bearer" || first.ExpiresIn != 3600 {
		t.Fatalf("%+v %v", first, err)
	}
	_, tok, err := s.FromToken(ctx, first.AccessToken)
	if err != nil || !tok.App || !tok.ReadOnly || tok.Name != "Claude Code" {
		t.Fatalf("%+v %v", tok, err)
	}

	// It renews: the old token and key stop, and a repeat within a minute
	// gets the same answer.
	*now = now.Add(2 * time.Hour)
	if _, _, err := s.FromToken(ctx, first.AccessToken); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("after an hour: %v", err)
	}
	renew := AITrade{GrantType: "refresh_token", ClientID: tool.ID(), RefreshToken: first.RefreshToken}
	other := renew
	other.ClientID = "app.x"
	if _, err := s.TradeAI(ctx, other, origin); oauthCode(err) != "invalid_grant" {
		t.Fatalf("another tool's key: %v", err)
	}
	second, err := s.TradeAI(ctx, renew, origin)
	if err != nil || second.AccessToken == first.AccessToken || second.RefreshToken == first.RefreshToken {
		t.Fatalf("%+v %v", second, err)
	}
	if again, err := s.TradeAI(ctx, renew, origin); err != nil || again != second {
		t.Fatalf("asked again at once: %+v %v", again, err)
	}
	if _, now2, err := s.FromToken(ctx, second.AccessToken); err != nil || now2.ID != tok.ID || !now2.ReadOnly {
		t.Fatalf("%+v %v", now2, err)
	}

	// A repeat that names no tool harms nobody.
	probe := renew
	probe.ClientID = ""
	if _, err := s.TradeAI(ctx, probe, origin); oauthCode(err) != "invalid_grant" {
		t.Fatalf("a repeat with no tool: %v", err)
	}
	if _, _, err := s.FromToken(ctx, second.AccessToken); err != nil {
		t.Fatalf("after a repeat with no tool: %v", err)
	}

	// An old key turning up later means there is a copy, however often it was
	// renewed since: signed out.
	*now = now.Add(5 * time.Minute)
	if second, err = s.TradeAI(ctx, AITrade{GrantType: "refresh_token", ClientID: tool.ID(), RefreshToken: second.RefreshToken}, origin); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TradeAI(ctx, renew, origin); oauthCode(err) != "invalid_grant" {
		t.Fatalf("an old key: %v", err)
	}
	if _, _, err := s.FromToken(ctx, second.AccessToken); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("after a copy was used: %v", err)
	}
}

func TestAIToolCodeAndKeyEnd(t *testing.T) {
	ctx := context.Background()
	s, now := newService(t)
	u := aiOwner(t, s)
	tool, err := s.RegisterAITool("", []string{"https://claude.ai/api/mcp/auth_callback"})
	if err != nil {
		t.Fatal(err)
	}
	r := request(tool.ID(), "https://claude.ai/api/mcp/auth_callback")
	if in, err := s.CheckAISignIn(ctx, r, origin); err != nil || in.ReturnsTo != "claude.ai" {
		t.Fatalf("%+v %v", in, err)
	}
	trade := AITrade{GrantType: "authorization_code", ClientID: tool.ID(), RedirectURI: r.RedirectURI, CodeVerifier: verifier}

	// A code used twice ends what it gave.
	trade.Code = signIn(t, s, u, r, TokenSpec{})
	got, err := s.TradeAI(ctx, trade, origin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.TradeAI(ctx, trade, origin); oauthCode(err) != "invalid_grant" {
		t.Fatalf("a code twice: %v", err)
	}
	if _, _, err := s.FromToken(ctx, got.AccessToken); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("after a code was used twice: %v", err)
	}

	trade.Code = signIn(t, s, u, r, TokenSpec{})
	*now = now.Add(6 * time.Minute)
	if _, err := s.TradeAI(ctx, trade, origin); oauthCode(err) != "invalid_grant" {
		t.Fatalf("an old code: %v", err)
	}

	// Nor does a code outlive the password.
	trade.Code = signIn(t, s, u, r, TokenSpec{})
	if _, err := s.SetPassword(ctx, u.Email, pw+"2"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TradeAI(ctx, trade, origin); oauthCode(err) != "invalid_grant" {
		t.Fatalf("a code from before a new password: %v", err)
	}
	if u, err = s.store.UserByEmail(ctx, u.Email); err != nil {
		t.Fatal(err)
	}

	// A month without use signs it out.
	trade.Code = signIn(t, s, u, r, TokenSpec{})
	if got, err = s.TradeAI(ctx, trade, origin); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.ListTokens(ctx, u); len(list) != 1 || !list[0].App {
		t.Fatalf("%+v", list)
	}
	*now = now.Add(31 * 24 * time.Hour)
	if _, err := s.TradeAI(ctx, AITrade{GrantType: "refresh_token", ClientID: tool.ID(), RefreshToken: got.RefreshToken}, origin); oauthCode(err) != "invalid_grant" {
		t.Fatalf("after a month: %v", err)
	}
	if list, _ := s.ListTokens(ctx, u); len(list) != 0 {
		t.Fatalf("%+v", list)
	}

	// No is an answer too.
	to, name, err := s.AnswerAISignIn(ctx, u, r, origin, false, TokenSpec{})
	if err != nil || name != "An AI tool" || !strings.Contains(to, "error=access_denied") || strings.Contains(to, "code=") {
		t.Fatalf("%s %v", to, err)
	}
}

func TestAIRequestsRefused(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	const back = "https://claude.ai/back"
	tool, err := s.RegisterAITool("Claude", []string{back})
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		change func(*AIRequest)
		code   string
	}{
		"another address":                {func(r *AIRequest) { r.RedirectURI = "https://claude.ai.evil.example/back" }, "invalid_request"},
		"an address below":               {func(r *AIRequest) { r.RedirectURI = back + "/x" }, "invalid_request"},
		"no PKCE":                        {func(r *AIRequest) { r.CodeChallenge = "" }, "invalid_request"},
		"plain PKCE":                     {func(r *AIRequest) { r.CodeChallengeMethod = "plain" }, "invalid_request"},
		"token in the URL":               {func(r *AIRequest) { r.ResponseType = "token" }, "unsupported_response_type"},
		"another server":                 {func(r *AIRequest) { r.Resource = "https://other.example.com/mcp" }, "invalid_target"},
		"an unknown ID":                  {func(r *AIRequest) { r.ClientID = "claude" }, "invalid_client"},
		"a broken ID":                    {func(r *AIRequest) { r.ClientID = "app.%%" }, "invalid_client"},
		"an ID over HTTP":                {func(r *AIRequest) { r.ClientID = "http://claude.ai/tool" }, "invalid_client"},
		"a look-alike ID":                {func(r *AIRequest) { r.ClientID = "https://сlaude.ai/tool" }, "invalid_client"},
		"an ID with no path":             {func(r *AIRequest) { r.ClientID = "https://claude.ai/" }, "invalid_client"},
		"an ID on this server's network": {func(r *AIRequest) { r.ClientID = "https://127.0.0.1/tool.json" }, "invalid_client"},
	} {
		r := request(tool.ID(), back)
		c.change(&r)
		if _, err := s.CheckAISignIn(ctx, r, origin); oauthCode(err) != c.code {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, bad := range []string{"", "http://example.com/x", "javascript:alert(1)", "javascript://x/%0aalert(1)", "data:text/html,x", "file:///etc/passwd", "ms-msdt://x", "https://me@example.com/", "https://example.com/#x", "https://сlaude.ai/cb", "https://%D1%81laude.ai/cb"} {
		if _, err := s.RegisterAITool("x", []string{bad}); oauthCode(err) != "invalid_redirect_uri" {
			t.Errorf("%q: %v", bad, err)
		}
	}
	for _, good := range []string{"http://127.0.0.1:33418/", "http://[::1]/x", "https://vscode.dev/redirect", "cursor://anysphere.cursor-mcp/oauth/callback", "com.example.app://back"} {
		if _, err := s.RegisterAITool("x", []string{good}); err != nil {
			t.Errorf("%q: %v", good, err)
		}
	}
	for a, want := range map[string]bool{"8.8.8.8": true, "2606:4700::1": true, "10.0.0.1": false, "127.0.0.1": false, "169.254.169.254": false, "100.64.1.1": false,
		"::1": false, "fd00::1": false, "fe80::1": false, "::ffff:10.0.0.1": false, "64:ff9b::a00:1": false, "2002:a00:1::": false, "0.0.0.0": false} {
		if got := publicAddr(netip.MustParseAddr(a)); got != want {
			t.Errorf("%s: public %v", a, got)
		}
	}
}

// A tool may describe itself on a page of its own, whose domain vouches for
// it.
func TestAIToolWithAPage(t *testing.T) {
	ctx := context.Background()
	s, _ := newService(t)
	var doc string
	loads := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/tool.json" {
			http.Redirect(w, r, "/.well-known/tool.json", http.StatusFound)
			return
		}
		loads++
		_, _ = w.Write([]byte(strings.ReplaceAll(doc, "HERE", "https://"+r.Host+r.URL.Path)))
	}))
	defer srv.Close()
	s.AITools = srv.Client()
	s.AITools.CheckRedirect = publicOnly.CheckRedirect
	r := request(srv.URL+"/.well-known/tool.json", "http://127.0.0.1:5000/callback")

	for _, bad := range []string{"<html>", `{"client_id":"https://claude.ai/other","client_name":"Claude","redirect_uris":["http://127.0.0.1/callback"]}`,
		`{"client_id":"HERE","redirect_uris":["http://127.0.0.1/callback"]}`, `{"client_id":"HERE","client_name":"` + strings.Repeat("x", maxAIPage) + `"}`} {
		doc = bad
		if _, err := s.CheckAISignIn(ctx, r, origin); oauthCode(err) != "invalid_client" {
			t.Errorf("%.60s: %v", bad, err)
		}
	}
	moved := r
	moved.ClientID = srv.URL + "/moved.json"
	doc, loads = `{"client_id":"HERE","client_name":"Claude Code","redirect_uris":["http://localhost/callback","http://127.0.0.1/callback"]}`, 0
	if _, err := s.CheckAISignIn(ctx, moved, origin); oauthCode(err) != "invalid_client" || loads != 0 {
		t.Errorf("a page that moved: %v, %d loads", err, loads)
	}
	for range 2 {
		in, err := s.CheckAISignIn(ctx, r, origin)
		if err != nil || in.Tool.Name != "Claude Code" || in.Tool.Site != "127.0.0.1" {
			t.Fatalf("%+v %v", in, err)
		}
	}
	if loads != 1 {
		t.Errorf("loaded %d times", loads)
	}
	r.RedirectURI = "http://127.0.0.1:5000/other"
	if _, err := s.CheckAISignIn(ctx, r, origin); oauthCode(err) != "invalid_request" {
		t.Errorf("an address it did not name: %v", err)
	}
}
