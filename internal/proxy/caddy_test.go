package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func decode(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// path walks nested maps and slices: strings index maps, ints index slices.
func path(t *testing.T, v any, keys ...any) any {
	t.Helper()
	for _, k := range keys {
		switch k := k.(type) {
		case string:
			m, ok := v.(map[string]any)
			if !ok {
				t.Fatalf("at %q: not an object: %v", k, v)
			}
			v = m[k]
		case int:
			s, ok := v.([]any)
			if !ok || k >= len(s) {
				t.Fatalf("at %d: not a long enough array: %v", k, v)
			}
			v = s[k]
		}
	}
	return v
}

func TestConfigRoutesAndFallback(t *testing.T) {
	raw, err := Config([]Route{
		{Domain: "www.example.com", Upstream: "default-web:80"},
		{Domain: "api.example.com", Upstream: "default-api:8080"},
	}, Options{AdminSocket: "/run/dokforge/admin.sock"})
	if err != nil {
		t.Fatal(err)
	}
	cfg := decode(t, raw)

	if got := path(t, cfg, "admin", "listen"); got != "unix//run/dokforge/admin.sock|0666" {
		t.Fatalf("admin listen = %v", got)
	}
	server := path(t, cfg, "apps", "http", "servers", "dokforge")
	routes := path(t, server, "routes").([]any)
	if len(routes) != 3 {
		t.Fatalf("routes = %v", routes)
	}
	// Sorted by domain, so the output is stable.
	if got := path(t, routes[0], "match", 0, "host", 0); got != "api.example.com" {
		t.Fatalf("first route host = %v", got)
	}
	if got := path(t, routes[0], "handle", 0, "upstreams", 0, "dial"); got != "default-api:8080" {
		t.Fatalf("first route upstream = %v", got)
	}
	if got := path(t, routes[2], "handle", 0, "status_code"); got != float64(404) {
		t.Fatalf("fallback status = %v", got)
	}
	if _, ok := path(t, cfg, "apps").(map[string]any)["tls"]; ok {
		t.Fatal("tls policies without an ACME email; Caddy's defaults should apply")
	}

	again, _ := Config([]Route{
		{Domain: "api.example.com", Upstream: "default-api:8080"},
		{Domain: "www.example.com", Upstream: "default-web:80"},
	}, Options{AdminSocket: "/run/dokforge/admin.sock"})
	if !bytes.Equal(raw, again) {
		t.Fatal("the same routes in another order render differently")
	}
}

func TestConfigACMEEmailCoversOnlyPublicNames(t *testing.T) {
	raw, err := Config([]Route{
		{Domain: "www.example.com", Upstream: "default-web:80"},
		{Domain: "web.localhost", Upstream: "default-web:80"},
	}, Options{AdminSocket: "/s", ACMEEmail: "ops@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	policy := path(t, decode(t, raw), "apps", "tls", "automation", "policies", 0)
	subjects := path(t, policy, "subjects").([]any)
	if len(subjects) != 1 || subjects[0] != "www.example.com" {
		t.Fatalf("subjects = %v; .localhost names must be left to Caddy's own CA", subjects)
	}
	if got := path(t, policy, "issuers", 1, "ca"); got != zeroSSLCA {
		t.Fatalf("fallback issuer = %v", got)
	}
	if got := path(t, policy, "issuers", 0, "email"); got != "ops@example.com" {
		t.Fatalf("email = %v", got)
	}
}

func TestAdminLoad(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the agent runs on Linux; Unix sockets in temp dirs are unreliable on Windows")
	}
	dir, err := os.MkdirTemp("", "caddy-admin")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "admin.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var got []byte
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/load" || r.Method != http.MethodPost {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		got, _ = io.ReadAll(r.Body)
		if bytes.Contains(got, []byte("bad")) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"loading config: bad"}`)
		}
	})}
	go srv.Serve(l)
	defer srv.Close()

	a := NewAdmin(sock)
	if err := a.Load(context.Background(), []byte(`{"apps":{}}`)); err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"apps":{}}` {
		t.Fatalf("Caddy received %q", got)
	}
	if err := a.Load(context.Background(), []byte(`"bad"`)); err == nil {
		t.Fatal("a refused configuration was not reported")
	}
}

func TestConfigReplicatedRoute(t *testing.T) {
	raw, err := Config([]Route{
		{Domain: "web.example.com", Upstream: "10.240.0.5:80", More: []string{"10.240.16.7:80"}, ACMEPeers: []string{"10.240.16.126"}},
		{Domain: "one.example.com", Upstream: "default-one:80"},
	}, Options{AdminSocket: "/s", ACMEEmail: "ops@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	cfg := decode(t, raw)
	routes := path(t, cfg, "apps", "http", "servers", "dokforge", "routes").([]any)
	web := path(t, routes[1], "handle", 0)
	if got := path(t, web, "upstreams", 1, "dial"); got != "10.240.16.7:80" {
		t.Fatalf("second upstream = %v", got)
	}
	if got := path(t, web, "load_balancing", "selection_policy", "policy"); got != "round_robin" {
		t.Fatalf("policy = %v", got)
	}
	if _, ok := path(t, routes[0], "handle", 0).(map[string]any)["load_balancing"]; ok {
		t.Fatal("a single upstream is balanced")
	}

	http := path(t, cfg, "apps", "http", "servers", "dokforge-http", "routes").([]any)
	if len(http) != 2 {
		t.Fatalf(":80 routes = %v", http)
	}
	// A relayed challenge we cannot answer stops; others go to the peer.
	if got := path(t, http[0], "handle", 0, "status_code"); got != float64(404) {
		t.Fatalf("relayed challenge = %v", got)
	}
	relay := path(t, http[1], "handle", 0)
	if got := path(t, relay, "upstreams", 0, "dial"); got != "10.240.16.126:80" {
		t.Fatalf("peer = %v", got)
	}
	if got := path(t, relay, "handle_response", 0, "routes", 0, "handle", 0, "status_code"); got != float64(404) {
		t.Fatalf("after the last peer = %v", got)
	}

	policies := path(t, cfg, "apps", "tls", "automation", "policies").([]any)
	if len(policies) != 2 || path(t, policies[1], "subjects", 0) != "web.example.com" {
		t.Fatalf("policies = %v", policies)
	}
	if got := path(t, policies[1], "issuers", 0, "challenges", "tls-alpn", "disabled"); got != true {
		t.Fatalf("tls-alpn = %v", got)
	}
	if _, ok := path(t, policies[0], "issuers", 0).(map[string]any)["challenges"]; ok {
		t.Fatal("a single-server name lost TLS-ALPN")
	}
}

func TestConfigWildcardCertificates(t *testing.T) {
	raw, err := Config([]Route{
		{Domain: "web.apps.example.com", Upstream: "a:80"},
		{Domain: "deep.web.apps.example.com", Upstream: "b:80"},
		{Domain: "shop.example.com", Upstream: "c:80"},
	}, Options{AdminSocket: "/run/admin.sock", ACMEEmail: "ops@example.com",
		Certificates: []Certificate{{Names: []string{"*.apps.example.com"}, CertPEM: "CERT", KeyPEM: "KEY"}}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := decode(t, raw)
	skip := path(t, cfg, "apps", "http", "servers", "dokforge", "automatic_https", "skip_certificates").([]any)
	if len(skip) != 1 || skip[0] != "web.apps.example.com" {
		t.Fatalf("skip_certificates %v", skip)
	}
	subjects := path(t, cfg, "apps", "tls", "automation", "policies", 0, "subjects").([]any)
	if len(subjects) != 2 || subjects[0] != "deep.web.apps.example.com" || subjects[1] != "shop.example.com" {
		t.Fatalf("managed subjects %v", subjects)
	}
	if path(t, cfg, "apps", "tls", "certificates", "load_pem", 0, "certificate") != "CERT" ||
		path(t, cfg, "apps", "tls", "certificates", "load_pem", 0, "key") != "KEY" {
		t.Fatalf("load_pem %v", path(t, cfg, "apps", "tls"))
	}
	// Without a route it covers, a certificate is not loaded.
	raw, _ = Config([]Route{{Domain: "shop.example.com", Upstream: "c:80"}}, Options{AdminSocket: "/s",
		Certificates: []Certificate{{Names: []string{"*.apps.example.com"}, CertPEM: "CERT", KeyPEM: "KEY"}}})
	if bytes.Contains(raw, []byte("load_pem")) || bytes.Contains(raw, []byte("skip_certificates")) {
		t.Fatalf("unused certificate loaded:\n%s", raw)
	}
}

// A looked-up route asks the agent's resolver for its upstreams, and dials
// the static ones only when the lookup fails.
func TestConfigLookedUpRoute(t *testing.T) {
	raw, err := Config([]Route{
		{Domain: "a.example.com", Upstream: "web:8080", Lookup: LookupName("web"), Port: 8080},
		{Domain: "b.example.com", Upstream: "shop:80", More: []string{"shop-r2:80"}, Lookup: LookupName("shop"), Port: 80, Balance: true},
	}, Options{AdminSocket: "/s", Resolver: "unix//run/dokforge/dns.sock"})
	if err != nil {
		t.Fatal(err)
	}
	routes := path(t, decode(t, raw), "apps", "http", "servers", "dokforge", "routes").([]any)
	a := path(t, routes[0], "handle", 0)
	for _, c := range []struct {
		keys []any
		want any
	}{
		{[]any{"dynamic_upstreams", "source"}, "a"},
		{[]any{"dynamic_upstreams", "name"}, "web.upstreams.dokforge."},
		{[]any{"dynamic_upstreams", "port"}, "8080"},
		{[]any{"dynamic_upstreams", "refresh"}, "1s"},
		{[]any{"dynamic_upstreams", "versions", "ipv6"}, false},
		{[]any{"dynamic_upstreams", "resolver", "addresses", 0}, "unix//run/dokforge/dns.sock"},
		{[]any{"upstreams", 0, "dial"}, "web:8080"},
	} {
		if got := path(t, a, c.keys...); got != c.want {
			t.Errorf("%v = %v, want %v", c.keys, got, c.want)
		}
	}
	if _, ok := a.(map[string]any)["load_balancing"]; ok {
		t.Error("an unbalanced looked-up route is balanced")
	}
	if got := path(t, routes[1], "handle", 0, "load_balancing", "try_duration"); got != "5s" {
		t.Errorf("balanced route try_duration = %v", got)
	}
}
