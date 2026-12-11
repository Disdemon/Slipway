package api

import (
	"net"
	"net/http"
	"strings"
)

// BehindProxy wraps the handler slipd serves on its Unix socket, which only
// the node's Caddy edge proxy reaches (docs/adr/0015-install.md). Every
// request there comes from the same socket, so the client's address is taken
// from X-Forwarded-For: Caddy puts the address it saw last. Rate limits on
// sign-ins count per address, so without this every visitor would share one
// count. Never wrap a TCP listener with it: a client there could set the
// header itself.
func BehindProxy(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = "proxy:0"
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			if ip := net.ParseIP(strings.TrimSpace(parts[len(parts)-1])); ip != nil {
				r.RemoteAddr = net.JoinHostPort(ip.String(), "0")
			}
		}
		h.ServeHTTP(w, r)
	})
}
