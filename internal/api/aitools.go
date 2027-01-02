package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"github.com/Disdemon/DokForge/internal/auth"
	"github.com/Disdemon/DokForge/internal/mcpserver"
	"github.com/Disdemon/DokForge/internal/state"
)

// AIAuthenticator signs AI tools in with a member's account (ADR-106).
type AIAuthenticator interface {
	RegisterAITool(name string, redirects []string) (auth.AITool, error)
	CheckAISignIn(ctx context.Context, r auth.AIRequest, origin string) (auth.AISignIn, error)
	AnswerAISignIn(ctx context.Context, u state.User, r auth.AIRequest, origin string, allow bool, spec auth.TokenSpec) (to, tool string, err error)
	TradeAI(ctx context.Context, t auth.AITrade, origin string) (auth.AITokens, error)
}

// connectPath is the dashboard's page that asks the member. The browser
// arrives there from the tool, so it carries no session: the page then asks
// the API, which sees it.
const connectPath = "/connect"

func (s *server) aiToolRoutes(mux *http.ServeMux, view func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", s.aiResource)
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", s.aiServer)
	// The dashboard would answer other paths with its page.
	mux.HandleFunc("/.well-known/", s.nothingKnown)
	mux.HandleFunc("POST /oauth/register", s.aiRegister)
	mux.HandleFunc("POST /oauth/token", s.aiToken)
	mux.HandleFunc("POST /api/v1/auth/connect/check", view(s.aiCheck))
	mux.HandleFunc("POST /api/v1/auth/connect", view(s.aiAnswer))
}

func (s *server) nothingKnown(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }

// aiResource says who signs people in to the MCP server (RFC 9728): dokd
// itself, at the address the tool used.
func (s *server) aiResource(w http.ResponseWriter, r *http.Request) {
	origin := mcpserver.Origin(r)
	writeJSON(w, http.StatusOK, oauthex.ProtectedResourceMetadata{
		Resource: origin + mcpserver.Path, AuthorizationServers: []string{origin}, BearerMethodsSupported: []string{"header"}, ResourceName: "DokForge",
	})
}

// aiServer says how to sign in (RFC 8414).
func (s *server) aiServer(w http.ResponseWriter, r *http.Request) {
	origin := mcpserver.Origin(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                         origin,
		"authorization_endpoint":                         origin + connectPath,
		"token_endpoint":                                 origin + "/oauth/token",
		"registration_endpoint":                          origin + "/oauth/register",
		"response_types_supported":                       []string{"code"},
		"response_modes_supported":                       []string{"query"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"code_challenge_methods_supported":               []string{"S256"},
		"client_id_metadata_document_supported":          true,
		"authorization_response_iss_parameter_supported": true,
	})
}

// aiRegister gives a tool a client ID (RFC 7591).
func (s *server) aiRegister(w http.ResponseWriter, r *http.Request) {
	var meta struct {
		ClientName   string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&meta); err != nil {
		s.oauthFail(w, &auth.OAuthError{Code: "invalid_client_metadata", Reason: "the body is not JSON"})
		return
	}
	t, err := s.auth.RegisterAITool(meta.ClientName, meta.RedirectURIs)
	if err != nil {
		s.oauthFail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  t.ID(),
		"client_id_issued_at":        time.Now().Unix(),
		"client_name":                t.Name,
		"redirect_uris":              meta.RedirectURIs,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
}

// aiToken trades a code or a refresh token for a token.
func (s *server) aiToken(w http.ResponseWriter, r *http.Request) {
	if kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); kind != "application/x-www-form-urlencoded" {
		s.oauthFail(w, &auth.OAuthError{Code: "invalid_request", Reason: "send application/x-www-form-urlencoded"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		s.oauthFail(w, &auth.OAuthError{Code: "invalid_request", Reason: "the form does not parse"})
		return
	}
	f := r.PostForm
	out, err := s.auth.TradeAI(r.Context(), auth.AITrade{GrantType: f.Get("grant_type"), ClientID: f.Get("client_id"), Resource: f.Get("resource"),
		Code: f.Get("code"), RedirectURI: f.Get("redirect_uri"), CodeVerifier: f.Get("code_verifier"), RefreshToken: f.Get("refresh_token")}, mcpserver.Origin(r))
	if err != nil {
		s.oauthFail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

// oauthFail answers a tool as the OAuth standards say.
func (s *server) oauthFail(w http.ResponseWriter, err error) {
	var oe *auth.OAuthError
	if !errors.As(err, &oe) {
		s.fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": oe.Code, "error_description": oe.Reason})
}

// fromBrowser refuses a token: only the person in front of the dashboard
// may let a tool in, never another tool.
func (s *server) fromBrowser(w http.ResponseWriter, r *http.Request) bool {
	if principalFrom(r.Context()).Cookie == "" {
		writeError(w, http.StatusForbidden, "only a person signed in to the dashboard can do this")
		return false
	}
	return true
}

func (s *server) aiCheck(w http.ResponseWriter, r *http.Request) {
	var req auth.AIRequest
	if !s.fromBrowser(w, r) || !decodeStrict(w, r, &req, 16<<10) {
		return
	}
	out, err := s.auth.CheckAISignIn(r.Context(), req, mcpserver.Origin(r))
	if err != nil {
		s.connectFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// ConnectRequest is a member's answer to an AI tool that asks to sign in.
type ConnectRequest struct {
	Request  auth.AIRequest `json:"request"`
	Allow    bool           `json:"allow"`
	ReadOnly bool           `json:"read_only,omitempty"`
	Projects []string       `json:"projects,omitempty"`
}

func (s *server) aiAnswer(w http.ResponseWriter, r *http.Request) {
	var req ConnectRequest
	if !s.fromBrowser(w, r) || !decodeStrict(w, r, &req, 32<<10) {
		return
	}
	to, tool, err := s.auth.AnswerAISignIn(r.Context(), principalFrom(r.Context()).User, req.Request, mcpserver.Origin(r), req.Allow,
		auth.TokenSpec{ReadOnly: req.ReadOnly, Projects: req.Projects})
	if err != nil {
		s.connectFail(w, err)
		return
	}
	auditNoteFrom(r.Context()).details = map[string]any{"tool": tool}
	writeJSON(w, http.StatusOK, map[string]string{"redirect": to})
}

func (s *server) connectFail(w http.ResponseWriter, err error) {
	var oe *auth.OAuthError
	if errors.As(err, &oe) {
		writeError(w, http.StatusBadRequest, oe.Reason)
		return
	}
	s.authFail(w, err)
}
