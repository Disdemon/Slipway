package proxy

import (
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// visit is a request as a Caddy server of the configuration sees it.
type visit struct {
	from   string // whoever opened the connection
	host   string
	path   string
	header http.Header
}

// answer is what came of it: a response of the proxy's own, or what an
// upstream was told.
type answer struct {
	status   int
	location string
	upstream string
	told     http.Header // the headers the upstream got
	log      map[string]string
	noCache  bool
}

// caddy runs a visit through a server of the configuration, with as much of
// Caddy's behaviour as visitors' addresses depend on. The Docker tests do the
// same with the real one.
type caddy struct {
	t      *testing.T
	v      visit
	client string
	vars   map[string]string
	out    answer
}

func serve(t *testing.T, server map[string]any, v visit) answer {
	t.Helper()
	if v.path == "" {
		v.path = "/"
	}
	if v.header == nil {
		v.header = http.Header{}
	}
	c := &caddy{t: t, v: v, client: v.from, vars: map[string]string{}, out: answer{log: map[string]string{}}}
	// Who the server believes the visitor is.
	if tp, ok := server["trusted_proxies"].(map[string]any); ok && within(t, v.from, tp["ranges"]) {
		for _, name := range server["client_ip_headers"].([]any) {
			said := strings.Split(strings.Join(v.header.Values(name.(string)), ","), ",")
			if server["trusted_proxies_strict"] != nil {
				slices.Reverse(said) // what the last one wrote down comes first
			}
			for _, part := range said {
				if a, err := netip.ParseAddr(strings.TrimSpace(part)); err == nil {
					c.client = a.String()
					break
				}
			}
		}
	}
	c.vars["client_ip"] = c.client
	c.routes(server["routes"].([]any))
	return c.out
}

func within(t *testing.T, addr string, ranges any) bool {
	t.Helper()
	a := netip.MustParseAddr(addr)
	return slices.ContainsFunc(ranges.([]any), func(r any) bool {
		if p, err := netip.ParsePrefix(r.(string)); err == nil {
			return p.Contains(a)
		}
		return netip.MustParseAddr(r.(string)) == a
	})
}

// routes reports whether the visit was answered.
func (c *caddy) routes(list []any) bool {
	for _, r := range list {
		r := r.(map[string]any)
		if m, ok := r["match"].([]any); ok && !slices.ContainsFunc(m, func(s any) bool { return c.matches(s.(map[string]any)) }) {
			continue
		}
		if c.handle(r["handle"].([]any)) {
			return true
		}
		if r["terminal"] == true {
			return true
		}
	}
	return false
}

func (c *caddy) matches(set map[string]any) bool {
	for kind, m := range set {
		ok := false
		switch kind {
		case "host":
			ok = slices.Contains(m.([]any), any(c.v.host))
		case "path":
			ok = slices.ContainsFunc(m.([]any), func(p any) bool {
				prefix, wild := strings.CutSuffix(p.(string), "*")
				return c.v.path == p || wild && strings.HasPrefix(c.v.path, prefix)
			})
		case "remote_ip":
			ok = within(c.t, c.v.from, m.(map[string]any)["ranges"])
		case "client_ip":
			ok = within(c.t, c.client, m.(map[string]any)["ranges"])
		case "not":
			ok = !slices.ContainsFunc(m.([]any), func(s any) bool { return c.matches(s.(map[string]any)) })
		case "header":
			ok = true
			for name, want := range m.(map[string]any) {
				ok = ok && slices.Contains(want.([]any), any(c.v.header.Get(name)))
			}
		case "header_regexp":
			for name, re := range m.(map[string]any) {
				re := re.(map[string]any)
				if found := regexp.MustCompile(re["pattern"].(string)).FindString(c.v.header.Get(name)); found != "" {
					ok, c.vars["regexp."+re["name"].(string)] = true, found
				}
			}
		default:
			c.t.Fatalf("matcher %s", kind)
		}
		if !ok {
			return false
		}
	}
	return true
}

func (c *caddy) value(s string) string {
	switch s {
	case "{http.request.remote.host}":
		return c.v.from
	case "{http.regexp.visitor.0}":
		return c.vars["regexp.visitor"]
	}
	if name, ok := strings.CutPrefix(s, "{http.vars."); ok {
		return c.vars[strings.TrimSuffix(name, "}")]
	}
	return s
}

func (c *caddy) handle(list []any) bool {
	for _, h := range list {
		h := h.(map[string]any)
		switch h["handler"] {
		case "vars":
			for k, v := range h {
				if k != "handler" {
					c.vars[k] = c.value(v.(string))
				}
			}
		case "log_append":
			// Written once the rest has run.
			defer func() { c.out.log[h["key"].(string)] = c.vars[h["value"].(string)] }()
		case "subroute":
			if c.routes(h["routes"].([]any)) {
				return true
			}
		case "headers":
			if set, ok := h["response"].(map[string]any)["set"].(map[string]any); ok && set[noCacheHeader] != nil {
				c.out.noCache = true
			}
		case "rewrite", "authentication":
		case "static_response":
			c.out.status = int(h["status_code"].(float64))
			if hs, ok := h["headers"].(map[string]any); ok && hs["Location"] != nil {
				c.out.location = hs["Location"].([]any)[0].(string)
			}
			return true
		case "reverse_proxy":
			c.out.status, c.out.upstream = 200, h["upstreams"].([]any)[0].(map[string]any)["dial"].(string)
			c.out.told = http.Header{}
			for k, v := range c.v.header {
				c.out.told[k] = v
			}
			// Caddy replaces what a visitor sent, then applies the route's.
			c.out.told.Set("X-Forwarded-For", c.v.from)
			if hs, ok := h["headers"].(map[string]any); ok {
				if set, ok := hs["request"].(map[string]any)["set"].(map[string]any); ok {
					for k, v := range set {
						c.out.told.Set(k, c.value(v.([]any)[0].(string)))
					}
				}
			}
			return true
		default:
			c.t.Fatalf("handler %v", h["handler"])
		}
	}
	return false
}

func servers(t *testing.T, opts Options, routes ...Route) map[string]any {
	t.Helper()
	raw, err := Config(routes, opts)
	if err != nil {
		t.Fatal(err)
	}
	return path(t, decode(t, raw), "apps", "http", "servers").(map[string]any)
}

const (
	visitor    = "198.51.100.7"
	friend     = "203.0.113.9" // on the allowlists
	cloudflare = "172.70.1.2"
)

func named(ip string) http.Header { return http.Header{"Cf-Connecting-Ip": {ip}} }

func TestWhoAVisitorIsBehindCloudflare(t *testing.T) {
	main := servers(t, Options{},
		Route{Domain: "proxied.example.com", Upstream: "a:80", Proxied: true, Paths: []Path{{Path: "/api", To: Route{Upstream: "b:80"}}}},
		Route{Domain: "direct.example.com", Upstream: "a:80"})["dokforge"].(map[string]any)
	for name, tc := range map[string]struct {
		v    visit
		want string
	}{
		"through Cloudflare":               {visit{from: cloudflare, host: "proxied.example.com", header: named(visitor)}, visitor},
		"over IPv6":                        {visit{from: "2606:4700::1", host: "proxied.example.com", header: named("2001:db8::7")}, "2001:db8::7"},
		"to a path's own service":          {visit{from: cloudflare, host: "proxied.example.com", path: "/api/x", header: named(visitor)}, visitor},
		"Cloudflare names nobody":          {visit{from: cloudflare, host: "proxied.example.com"}, cloudflare},
		"Cloudflare names nonsense":        {visit{from: cloudflare, host: "proxied.example.com", header: named("{env.HOME}")}, cloudflare},
		"a visitor past Cloudflare lies":   {visit{from: visitor, host: "proxied.example.com", header: named(friend)}, visitor},
		"somebody's Worker, not proxied":   {visit{from: cloudflare, host: "direct.example.com", header: named(friend)}, cloudflare},
		"a made-up X-Forwarded-For":        {visit{from: visitor, host: "proxied.example.com", header: http.Header{"X-Forwarded-For": {friend}}}, visitor},
		"a made-up one through Cloudflare": {visit{from: cloudflare, host: "proxied.example.com", header: http.Header{"X-Forwarded-For": {friend}, "Cf-Connecting-Ip": {visitor}}}, visitor},
	} {
		got := serve(t, main, tc.v)
		if got.status != 200 || got.told.Get("X-Forwarded-For") != tc.want {
			t.Errorf("%s: the app is told %q, want %q", name, got.told.Get("X-Forwarded-For"), tc.want)
		}
		if tc.v.host == "proxied.example.com" && got.log[VisitorField] != tc.want {
			t.Errorf("%s: the log says %q, want %q", name, got.log[VisitorField], tc.want)
		}
	}
}

// Whoever has a Worker can send any header from Cloudflare's addresses, so an
// allowlist only ever goes by the header on the tunnel's own port.
func TestAnAllowlistIsNotOpenedByAHeader(t *testing.T) {
	down := &Maintenance{Allow: []string{friend}, Gateways: []string{"172.18.0.1"}}
	all := servers(t, Options{Tunnel: []string{"172.30.0.0/16"}},
		Route{Domain: "a.example.com", Upstream: "a:80", Proxied: true, Maintenance: down},
		Route{Domain: "b.example.com", Upstream: "a:80", Paths: []Path{{Path: "/api", To: Route{Upstream: "b:80", Maintenance: down}}}})
	for name, tc := range map[string]struct {
		server string
		v      visit
		in     bool
	}{
		"the friend, directly":              {"dokforge", visit{from: friend, host: "a.example.com"}, true},
		"a Worker that says it is them":     {"dokforge", visit{from: cloudflare, host: "a.example.com", header: named(friend)}, false},
		"a visitor that says so":            {"dokforge", visit{from: visitor, host: "a.example.com", header: named(friend)}, false},
		"a gateway that says so":            {"dokforge", visit{from: "172.18.0.1", host: "a.example.com", header: named(friend)}, false},
		"the friend, through the tunnel":    {tunnelServer, visit{from: "172.30.0.3", host: "a.example.com", header: named(friend)}, true},
		"another, through the tunnel":       {tunnelServer, visit{from: "172.30.0.3", host: "a.example.com", header: named(visitor)}, false},
		"nobody named, through the tunnel":  {tunnelServer, visit{from: "172.30.0.3", host: "a.example.com"}, false},
		"an app on the server, on its port": {tunnelServer, visit{from: "172.18.0.9", host: "a.example.com", header: named(friend)}, false},
		"a path, through the tunnel":        {tunnelServer, visit{from: "172.30.0.3", host: "b.example.com", path: "/api", header: named(friend)}, true},
		"a path, another":                   {tunnelServer, visit{from: "172.30.0.3", host: "b.example.com", path: "/api", header: named(visitor)}, false},
		"a path, a Worker":                  {"dokforge", visit{from: cloudflare, host: "b.example.com", path: "/api", header: named(friend)}, false},
	} {
		if got := serve(t, all[tc.server].(map[string]any), tc.v); (got.status == 200) != tc.in {
			t.Errorf("%s: status %d", name, got.status)
		}
	}
	// Not even when the tunnel's network is on the list.
	down.Allow = []string{"172.16.0.0/12"}
	s := servers(t, Options{Tunnel: []string{"172.30.0.0/16"}}, Route{Domain: "a.example.com", Upstream: "a:80", Maintenance: down})[tunnelServer].(map[string]any)
	if got := serve(t, s, visit{from: "172.30.0.3", host: "a.example.com"}); got.status != 503 {
		t.Errorf("a visitor the tunnel does not name: status %d", got.status)
	}
}

func TestTheTunnelsPort(t *testing.T) {
	routes := []Route{
		{Domain: "a.example.com", Upstream: "a:80", Protected: true, Users: []User{{Name: "ada", Hash: "h"}}},
		{Domain: "dok.example.com", Upstream: "unix//run/dokd/api.sock", NoAccessLog: true},
		{Domain: "a.localhost", Upstream: "a:80"},
	}
	opts := Options{Tunnel: []string{"172.30.0.0/16"}, NoCertificates: []string{"A.example.com"}, AccessLog: "/run/dokforge/access.log", ACMEEmail: "ops@example.com"}
	raw, err := Config(routes, opts)
	if err != nil {
		t.Fatal(err)
	}
	conf := decode(t, raw)
	s := path(t, conf, "apps", "http", "servers", tunnelServer).(map[string]any)
	if asJSON(t, s["listen"]) != `[":8088"]` || asJSON(t, s["automatic_https"]) != `{"disable":true}` {
		t.Errorf("server = %s", asJSON(t, s))
	}
	if got := asJSON(t, path(t, s, "logs", "logger_names")); got != `{"a.example.com":["dokforge"],"a.localhost":["dokforge"]}` {
		t.Errorf("logged = %s", got)
	}
	through := func(host string, h http.Header) answer {
		return serve(t, s, visit{from: "172.30.0.3", host: host, header: h})
	}
	h := named(visitor)
	h.Set("X-Forwarded-Proto", "https")
	if got := through("a.example.com", h); got.upstream != "a:80" || got.told.Get("X-Forwarded-For") != visitor || got.told.Get("X-Forwarded-Proto") != "https" {
		t.Errorf("a visitor: %+v", got)
	}
	// dokd counts sign-ins by the same address.
	if got := through("dok.example.com", h); got.told.Get("X-Forwarded-For") != visitor {
		t.Errorf("the dashboard: %+v", got)
	}
	h.Set("X-Forwarded-Proto", "http")
	if got := through("a.example.com", h); got.status != 308 || got.location != "https://{http.request.host}{http.request.uri}" {
		t.Errorf("over plain HTTP: %+v", got)
	}
	for _, host := range []string{"other.example.com", "a.localhost"} {
		if got := through(host, named(visitor)); got.status != 404 {
			t.Errorf("%s: %+v", host, got)
		}
	}
	// The domain only the tunnel serves gets no certificate; the other does.
	if got := asJSON(t, path(t, conf, "apps", "http", "servers", "dokforge", "automatic_https")); got != `{"skip_certificates":["a.example.com"]}` {
		t.Errorf("automatic_https = %s", got)
	}
	if got := asJSON(t, path(t, conf, "apps", "tls", "automation", "policies", 0, "subjects")); got != `["dok.example.com"]` {
		t.Errorf("certificates for %s", got)
	}
	// Without a tunnel there is no such port.
	opts.Tunnel = nil
	if raw, _ = Config(routes, opts); strings.Contains(string(raw), "8088") {
		t.Error("a port for no tunnel")
	}
}

func TestADomainCloudflareStoresNothingOf(t *testing.T) {
	s := servers(t, Options{}, Route{Domain: "a.example.com", Upstream: "a:80", NoCache: true, Paths: []Path{{Path: "/api", To: Route{Upstream: "b:80"}}}},
		Route{Domain: "b.example.com", Upstream: "a:80"})["dokforge"].(map[string]any)
	for host, want := range map[string]bool{"a.example.com": true, "b.example.com": false} {
		for _, p := range []string{"/", "/api"} {
			if got := serve(t, s, visit{from: visitor, host: host, path: p}); got.noCache != want {
				t.Errorf("%s%s: no-store = %v", host, p, got.noCache)
			}
		}
	}
}

func TestCloudflareRangesAreRanges(t *testing.T) {
	for _, r := range CloudflareRanges {
		if p, err := netip.ParsePrefix(r); err != nil || p.Masked() != p {
			t.Errorf("%s: %v", r, err)
		}
	}
}

func TestFromCloudflare(t *testing.T) {
	for a, want := range map[string]bool{"104.16.0.1": true, "::ffff:104.16.0.1": true, "2606:4700::1": true, "203.0.113.1": false, "2001:db8::1": false} {
		if got := FromCloudflare(netip.MustParseAddr(a)); got != want {
			t.Errorf("%s: %v", a, got)
		}
	}
}
