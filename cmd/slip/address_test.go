package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestAddressCLI(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		calls = append(calls, r.Method+" "+r.URL.RequestURI())
		list := []map[string]any{
			{"url": "https://203-0-113-10.sslip.io", "domain": "203-0-113-10.sslip.io", "installed": true, "main": true},
			{"url": "https://slip.example.com", "domain": "slip.example.com", "state": "waiting", "message": "The name has no address yet."},
			{"url": "https://slip.acme.dev", "domain": "slip.acme.dev", "state": "waiting", "dns": map[string]any{"state": "managed", "zone": "acme.dev"}},
			{"url": "https://panel.acme.dev", "domain": "panel.acme.dev", "state": "working"},
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"addresses": list, "server": "203.0.113.10"})
	}))
	defer srv.Close()
	out, code := runCLI(t, srv, "address")
	for _, want := range []string{"203-0-113-10.sslip.io  yes   always works", "slip.example.com: add this DNS record: A slip.example.com 203.0.113.10\n  The name has no address yet.", "slip.acme.dev: its DNS is set at Cloudflare"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("address lacks %q (exit %d):\n%s", want, code, out)
		}
	}
	if strings.Contains(out, "panel.acme.dev:") {
		t.Errorf("one that works needs nothing:\n%s", out)
	}
	calls = nil
	for _, args := range [][]string{{"add", "https://Slip.Example.com/"}, {"main", "slip.example.com"}, {"rm", "slip.example.com"}} {
		if out, code := runCLI(t, srv, append([]string{"address"}, args...)...); code != 0 || !strings.Contains(out, "slip.example.com") {
			t.Errorf("%v: %d\n%s", args, code, out)
		}
	}
	if want := []string{"PUT /api/v1/addresses/slip.example.com", "POST /api/v1/addresses/slip.example.com/main", "DELETE /api/v1/addresses/slip.example.com"}; !slices.Equal(calls, want) {
		t.Errorf("calls %q, want %q", calls, want)
	}
	for _, args := range [][]string{{"add"}, {"help"}, {"main", "a", "b"}, {"use", "slip.example.com"}} {
		if out, code := runCLI(t, srv, append([]string{"address"}, args...)...); code == 0 || !strings.Contains(out, "slip address add <domain>") {
			t.Errorf("%v: %d\n%s", args, code, out)
		}
	}
}

func TestDNSCheckCLI(t *testing.T) {
	var call string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call = r.Method + " " + r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"configured":true,"zones":[{"name":"example.com"}],"hosts":[],"tunnels":false}`)
	}))
	defer srv.Close()
	if out, code := runCLI(t, srv, "dns", "check"); code != 0 || call != "POST /api/v1/dns/check" || !strings.Contains(out, "may not make tunnels") {
		t.Errorf("%s: %d\n%s", call, code, out)
	}
}
