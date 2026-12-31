package proxy

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestBesideAnotherProxy(t *testing.T) {
	const other = "10.0.1.5"
	opts := Options{Beside: &Beside{From: []string{"10.0.1.0/24"}, Token: "tok"}}
	routes := []Route{
		{Domain: "a.example.com", Upstream: "a:80", Paths: []Path{{Path: "/api", To: Route{Upstream: "b:80"}}}},
		{Domain: "proxied.example.com", Upstream: "a:80", Proxied: true},
		{Domain: "office.example.com", Upstream: "a:80", Maintenance: &Maintenance{Allow: []string{friend}, Gateways: []string{"10.0.1.1"}}},
	}
	all := servers(t, opts, routes...)
	if len(all) != 1 {
		t.Fatalf("servers = %v, want only the one the other proxy reaches", all)
	}
	s := all[besideName].(map[string]any)
	if !slices.Equal(s["listen"].([]any), []any{":8089"}) || path(t, s, "automatic_https", "disable") != true {
		t.Errorf("server = %v", s)
	}
	from := func(ips ...string) http.Header { return http.Header{"X-Forwarded-For": {strings.Join(ips, ", ")}} }
	cf := from(cloudflare)
	cf.Set("Cf-Connecting-Ip", visitor)
	lie := from(visitor)
	lie.Set("Cf-Connecting-Ip", friend)
	for name, tc := range map[string]struct {
		v      visit
		status int
		told   string
	}{
		"a visitor":                      {visit{from: other, host: "a.example.com", header: from(visitor)}, 200, visitor},
		"to a path's own service":        {visit{from: other, host: "a.example.com", path: "/api/x", header: from(visitor)}, 200, visitor},
		"a visitor who lies":             {visit{from: other, host: "a.example.com", header: from(friend, visitor)}, 200, visitor},
		"through Cloudflare":             {visit{from: other, host: "proxied.example.com", header: cf}, 200, visitor},
		"past Cloudflare, with its name": {visit{from: other, host: "proxied.example.com", header: lie}, 200, visitor},
		"on the allowlist":               {visit{from: other, host: "office.example.com", header: from(friend)}, 200, friend},
		"not on it":                      {visit{from: other, host: "office.example.com", header: from(visitor)}, 503, ""},
		"not on it, and lying":           {visit{from: other, host: "office.example.com", header: from(friend, visitor)}, 503, ""},
		"a gateway of the server":        {visit{from: other, host: "office.example.com", header: from("10.0.1.1")}, 503, ""},
		"another domain":                 {visit{from: other, host: "nobody.example.com", header: from(visitor)}, 404, ""},
		"the check":                      {visit{from: other, host: "a.example.com", path: BesideCheck}, 200, ""},
	} {
		got := serve(t, s, tc.v)
		if got.status != tc.status || got.told.Get("X-Forwarded-For") != tc.told {
			t.Errorf("%s: %d, the app is told %q; want %d, %q", name, got.status, got.told.Get("X-Forwarded-For"), tc.status, tc.told)
		}
	}

	// It asks for no certificates, and believes nobody before it knows the
	// other proxy's network.
	raw, err := Config(routes, opts)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "acme") {
		t.Errorf("certificates asked for:\n%s", raw)
	}
	opts.Beside.From = nil
	raw, err = Config(routes, opts)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "a.example.com") {
		t.Errorf("served to an unknown network:\n%s", raw)
	}
}
