package proxy

import (
	"net/netip"
	"slices"
	"sync"
)

// Visitors who come through Cloudflare: its proxy, or a tunnel. See
// docs/adr/0087-cloudflare.md.

// CloudflareRanges are the addresses Cloudflare's proxy connects from, as
// published at https://www.cloudflare.com/ips/. Anyone's Worker connects from
// them too, so they say where a request came from, not that what it claims is
// true.
var CloudflareRanges = []string{
	"173.245.48.0/20", "103.21.244.0/22", "103.22.200.0/22", "103.31.4.0/22", "141.101.64.0/18",
	"108.162.192.0/18", "190.93.240.0/20", "188.114.96.0/20", "197.234.240.0/22", "198.41.128.0/17",
	"162.158.0.0/15", "104.16.0.0/13", "104.24.0.0/14", "172.64.0.0/13", "131.0.72.0/22",
	"2400:cb00::/32", "2606:4700::/32", "2803:f800::/32", "2405:b500::/32", "2405:8100::/32",
	"2a06:98c0::/29", "2c0f:f248::/32",
}

var cloudflareRanges = sync.OnceValue(func() []netip.Prefix {
	out := make([]netip.Prefix, len(CloudflareRanges))
	for i, r := range CloudflareRanges {
		out[i] = netip.MustParsePrefix(r)
	}
	return out
})

// FromCloudflare reports whether an address is one of Cloudflare's proxy.
func FromCloudflare(a netip.Addr) bool {
	a = a.Unmap()
	return slices.ContainsFunc(cloudflareRanges(), func(p netip.Prefix) bool { return p.Contains(a) })
}

const (
	// visitorHeader is where Cloudflare puts the visitor's address.
	visitorHeader = "Cf-Connecting-Ip"
	// visitorVar holds, for a proxied domain's request, the address of whoever
	// it says it is from. Nothing may be allowed because of it.
	visitorVar = "dokforge_visitor"
	// VisitorField is the request log's field for it.
	VisitorField = "visitor"
	// noCacheHeader is for Cloudflare alone, which does not pass it on.
	noCacheHeader = "Cloudflare-CDN-Cache-Control"
)

// TunnelPort is the port of the proxy container that the tunnel leads to. It
// is never published on the server.
const TunnelPort = 8088

// tunnelServer is the name of the Caddy server on TunnelPort.
const tunnelServer = "dokforge-tunnel"

// visitorOf finds out who a proxied domain's request is from: whom Cloudflare
// names if it comes from there, and whoever connected otherwise. Behind
// another platform's proxy, that one knows who connected.
func visitorOf(beside bool) []any {
	who, from := "{http.request.remote.host}", "remote_ip"
	if beside {
		who, from = "{http.vars.client_ip}", "client_ip"
	}
	return []any{
		map[string]any{"handler": "vars", visitorVar: who},
		subroute(map[string]any{
			"match": []any{map[string]any{
				from: map[string]any{"ranges": CloudflareRanges},
				// Only what looks like an address: it ends up in logs and apps.
				"header_regexp": map[string]any{visitorHeader: map[string]any{"name": "visitor", "pattern": `^[0-9a-fA-F:.]{2,45}$`}},
			}},
			"handle": []any{map[string]any{"handler": "vars", visitorVar: "{http.regexp.visitor.0}"}},
		}),
		map[string]any{"handler": "log_append", "key": VisitorField, "value": visitorVar},
	}
}

// noCache asks Cloudflare not to store the answers, whatever the app says.
func noCache() map[string]any {
	return map[string]any{"handler": "headers", "response": map[string]any{
		"deferred": true, "set": map[string]any{noCacheHeader: []string{"no-store"}},
	}}
}

// tunnelled is the Caddy server that a tunnel leads to, for the routes. Only
// from the tunnel's own network, from, does it believe who a visitor is.
func tunnelled(routes []Route, from []string, resolver string) map[string]any {
	// Cloudflare takes requests over plain HTTP too, and says so.
	out := []any{map[string]any{
		"match": []any{map[string]any{"header": map[string]any{"X-Forwarded-Proto": []string{"http"}}}},
		"handle": []any{map[string]any{"handler": "static_response", "status_code": 308,
			"headers": map[string]any{"Location": []string{"https://{http.request.host}{http.request.uri}"}}}},
		"terminal": true,
	}}
	for _, r := range routes {
		if Internal(r.Domain) {
			continue
		}
		r.tunnel = from
		out = append(out, map[string]any{
			"match":    []any{map[string]any{"host": []string{r.Domain}}},
			"handle":   handlers(r, resolver),
			"terminal": true,
		})
	}
	return map[string]any{
		"listen":            []string{":" + portString(TunnelPort)},
		"automatic_https":   map[string]any{"disable": true},
		"trusted_proxies":   map[string]any{"source": "static", "ranges": from},
		"client_ip_headers": []string{visitorHeader},
		"routes":            append(out, noSuchDomain()),
	}
}
