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
	}, Options{AdminSocket: "/run/slipway/admin.sock"})
	if err != nil {
		t.Fatal(err)
	}
	cfg := decode(t, raw)

	if got := path(t, cfg, "admin", "listen"); got != "unix//run/slipway/admin.sock|0666" {
		t.Fatalf("admin listen = %v", got)
	}
	server := path(t, cfg, "apps", "http", "servers", "slipway")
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
	}, Options{AdminSocket: "/run/slipway/admin.sock"})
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
