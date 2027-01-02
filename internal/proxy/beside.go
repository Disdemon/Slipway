package proxy

// Requests that another platform's proxy, which has the server's ports, hands
// on. See docs/adr/0120-beside-another-platform.md.

const (
	// BesidePort is the port of the proxy container the other proxy sends
	// requests to. It is never published on the server.
	BesidePort = 8089
	// BesideCheck is the path that answers with Beside.Token at every domain,
	// so that the agent can see its requests arrive.
	BesideCheck = "/.well-known/dokforge-beside"
	// besideName is the name of the Caddy server on BesidePort.
	besideName = "dokforge-beside"
)

// Beside is the other platform's proxy.
type Beside struct {
	// From is the network, such as 10.0.1.0/24, its requests come from.
	From []string
	// Token is what BesideCheck answers.
	Token string
}

// besideServer is the Caddy server the other proxy hands requests to. That one
// has the certificates and sends visitors from http to https. It writes down
// who connected to it as the last of X-Forwarded-For; what comes before it is
// whatever the visitor said, and not believed.
func besideServer(routes []Route, b Beside, resolver string) map[string]any {
	out := []any{map[string]any{
		"match":    []any{map[string]any{"path": []string{BesideCheck}}},
		"handle":   []any{textResponse(200, b.Token)},
		"terminal": true,
	}}
	for _, r := range routes {
		r.tunnel, r.beside = b.From, true
		out = append(out, map[string]any{
			"match":    []any{map[string]any{"host": []string{r.Domain}}},
			"handle":   handlers(r, resolver),
			"terminal": true,
		})
	}
	return map[string]any{
		"listen":                 []string{":" + portString(BesidePort)},
		"automatic_https":        map[string]any{"disable": true},
		"trusted_proxies":        map[string]any{"source": "static", "ranges": b.From},
		"trusted_proxies_strict": 1,
		"client_ip_headers":      []string{"X-Forwarded-For"},
		"routes":                 append(out, noSuchDomain()),
	}
}
