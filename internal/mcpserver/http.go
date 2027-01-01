package mcpserver

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Path is where slipd serves MCP.
const Path = "/mcp"

// HTTPHandler serves MCP over Streamable HTTP at /mcp, for agents that
// reach slipd over the network. Each request carries a token as
// "Authorization: Bearer": one a tool got by signing in with a member's
// account (ADR-106), or an API token. Its tools call api, slipd's own API handler, in
// process with that token, so the token's scope and the member's role apply
// as they do anywhere else. Requests without a token get 401.
//
// Sessions are stateless: every request makes a fresh server for its token.
func HTTPHandler(api http.Handler, log *slog.Logger, opts Options) http.Handler {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	type ctxKey struct{}
	streamable := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		s, _ := r.Context().Value(ctxKey{}).(*mcp.Server)
		return s
	}, &mcp.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
		Logger:       log,
		// The browser attacks this guards against (DNS rebinding) ride on
		// a browser's own cookies; /mcp takes only a bearer token, and on an
		// installed server the request reaches slipd from Caddy with the
		// dashboard's host, which the check would refuse.
		DisableLocalhostProtection: true,
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		token = strings.TrimSpace(token)
		if !ok || token == "" {
			unauthorized(w, r, "", "sign in with your Slipway account, or send an API token as Authorization: Bearer <token>")
			return
		}
		client := &API{
			Base:      "http://slipd",
			Token:     token,
			UserAgent: "mcp/" + r.UserAgent(),
			HTTP:      &http.Client{Transport: HandlerTransport{Handler: api, From: r.RemoteAddr}},
		}
		who, err := client.WhoAmI(r.Context())
		if err != nil {
			var apiErr *APIError
			if errors.As(err, &apiErr) && apiErr.Status == http.StatusUnauthorized {
				unauthorized(w, r, "invalid_token", "Slipway did not accept the token")
				return
			}
			log.Error("mcp: who am I", "err", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		// A member's request may take its time to arrive: see api.NewServer.
		_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
		o := opts
		if o.DashboardURL == "" && r.Host != "" {
			o.DashboardURL = Origin(r)
		}
		srv := New(client, who, o)
		streamable.ServeHTTP(w, r.WithContext(withValue(r, ctxKey{}, srv)))
	})
}

// Origin is the address a request came to, as https://slip.example.com.
func Origin(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	return scheme + "://" + strings.ToLower(r.Host)
}

// unauthorized answers 401, and says where a tool learns how to sign in
// (RFC 9728, ADR-106).
func unauthorized(w http.ResponseWriter, r *http.Request, code, msg string) {
	challenge := `Bearer realm="slipway", resource_metadata="` + Origin(r) + "/.well-known/oauth-protected-resource" + Path + `"`
	if code != "" {
		challenge += `, error="` + code + `"`
	}
	w.Header().Set("WWW-Authenticate", challenge)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte(`{"error":` + quote(msg) + `}`))
}
