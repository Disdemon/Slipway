package mcpserver

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Path is where slipd serves MCP.
const Path = "/mcp"

// HTTPHandler serves MCP over Streamable HTTP at /mcp, for agents that
// reach slipd over the network. Each request carries an API token as
// "Authorization: Bearer"; its tools call api, slipd's own API handler, in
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
			unauthorized(w, "send a Slipway API token as Authorization: Bearer <token>; make one with slip tokens create or in Settings")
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
				unauthorized(w, "Slipway did not accept the token")
				return
			}
			log.Error("mcp: who am I", "err", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		o := opts
		if o.DashboardURL == "" && r.Host != "" {
			scheme := "http"
			if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
				scheme = "https"
			}
			o.DashboardURL = scheme + "://" + r.Host
		}
		srv := New(client, who, o)
		streamable.ServeHTTP(w, r.WithContext(withValue(r, ctxKey{}, srv)))
	})
}

func unauthorized(w http.ResponseWriter, msg string) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="slipway"`)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte(`{"error":` + quote(msg) + `}`))
}
