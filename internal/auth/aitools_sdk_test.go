package auth_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"github.com/Disdemon/DokForge/internal/api"
	"github.com/Disdemon/DokForge/internal/auth"
	"github.com/Disdemon/DokForge/internal/mcpserver"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/state/statetest"
)

// audits is a control plane that only keeps the audit log.
type audits struct {
	api.ControlPlane
	mu   sync.Mutex
	list []state.AuditEntry
}

func (a *audits) RecordAudit(_ context.Context, e state.AuditEntry) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.list = append(a.list, e)
}

func (a *audits) Brand(context.Context) (state.Brand, error) { return state.Brand{}, nil }

func (a *audits) StatusDomains(context.Context) ([]string, error) { return nil, nil }

// The sign-in an AI tool goes through, with the protocol's own client: it
// asks /mcp, learns how to sign in, registers, sends a person to /connect,
// and calls a tool with what it got.
func TestMCPClientSignsIn(t *testing.T) {
	const password = "correct horse battery"
	ctx := context.Background()
	s, err := auth.New(ctx, statetest.Open(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateUser(ctx, "me@example.com", password, true); err != nil {
		t.Fatal(err)
	}
	cp := &audits{}
	h := api.NewHandler(cp, api.Options{Auth: s})
	mux := http.NewServeMux()
	mux.Handle(mcpserver.Path, mcpserver.HTTPHandler(h, nil, mcpserver.Options{}))
	mux.Handle("/", h)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// The person's browser, signed in.
	jar, _ := cookiejar.New(nil)
	person := &http.Client{Jar: jar}
	post := func(path string, body, out any) int {
		t.Helper()
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(string(raw)))
		req.Header.Set(api.RequestHeader, "1")
		res, err := person.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if out != nil {
			_ = json.NewDecoder(res.Body).Decode(out)
		}
		return res.StatusCode
	}
	if code := post("/api/v1/auth/login", map[string]string{"email": "me@example.com", "password": password}, nil); code != http.StatusOK {
		t.Fatalf("sign in: %d", code)
	}

	allow := func(_ context.Context, args *sdkauth.AuthorizationArgs) (*sdkauth.AuthorizationResult, error) {
		u, err := url.Parse(args.URL)
		if err != nil || u.Path != "/connect" {
			t.Fatalf("sent to %s: %v", args.URL, err)
		}
		req := map[string]string{}
		for _, k := range []string{"client_id", "redirect_uri", "response_type", "code_challenge", "code_challenge_method", "resource", "state"} {
			req[k] = u.Query().Get(k)
		}
		var in auth.AISignIn
		if code := post("/api/v1/auth/connect/check", req, &in); code != http.StatusOK || in.Tool.Name != "Test tool" {
			t.Fatalf("check: %d %+v", code, in)
		}
		var out map[string]string
		if code := post("/api/v1/auth/connect", map[string]any{"request": req, "allow": true, "read_only": true}, &out); code != http.StatusOK {
			t.Fatalf("allow: %d %v", code, out)
		}
		back, err := url.Parse(out["redirect"])
		if err != nil {
			return nil, err
		}
		q := back.Query()
		return &sdkauth.AuthorizationResult{Code: q.Get("code"), State: q.Get("state"), Iss: q.Get("iss")}, nil
	}
	oauth, err := sdkauth.NewAuthorizationCodeHandler(&sdkauth.AuthorizationCodeHandlerConfig{
		RedirectURL: "http://localhost:3118/callback",
		DynamicClientRegistrationConfig: &sdkauth.DynamicClientRegistrationConfig{Metadata: &oauthex.ClientRegistrationMetadata{
			ClientName: "Test tool", RedirectURIs: []string{"http://localhost:3118/callback"}, TokenEndpointAuthMethod: "none"}},
		AuthorizationCodeFetcher: allow,
	})
	if err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx,
		&mcp.StreamableClientTransport{Endpoint: srv.URL + mcpserver.Path, OAuthHandler: oauth, MaxRetries: -1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	tools, err := cs.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) == 0 {
		t.Fatalf("tools: %+v %v", tools, err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == "restart_service" {
			t.Error("a tool that may only look can restart")
		}
	}

	// Its token opens nothing but the MCP server.
	src, err := oauth.TokenSource(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := src.Token()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/v1/projects", "/api/v1/auth/session"} {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusForbidden {
			t.Errorf("%s with a tool's token: %d", path, res.StatusCode)
		}
	}

	cp.mu.Lock()
	defer cp.mu.Unlock()
	last := cp.list[len(cp.list)-1]
	if last.Action != "auth.connect" || last.Actor != "me@example.com" || !strings.Contains(string(last.Details), "Test tool") || strings.Contains(string(last.Details), "code_challenge") {
		t.Errorf("audit: %+v %s", last, last.Details)
	}
}
