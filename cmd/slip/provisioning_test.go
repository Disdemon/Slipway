package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProvisioningCLI(t *testing.T) {
	var calls []string
	var body map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		calls = append(calls, r.Method+" "+r.URL.RequestURI())
		body = nil
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/cloud":
			_, _ = io.WriteString(w, `{"providers":[{"id":"hetzner","title":"Hetzner","configured":true},{"id":"digitalocean","title":"DigitalOcean"}],
				"servers":[{"id":"cs_1","provider":"hetzner","name":"web-1","region":"fsn1","size":"cx22","monthly":4.51,"currency":"EUR",
				"ipv4":"203.0.113.20","status":"booting","message":"Installing Docker and slip-agent"}]}`)
		case "GET /api/v1/cloud/providers/hetzner/options":
			_, _ = io.WriteString(w, `{"regions":[{"id":"fsn1","name":"Falkenstein"},{"id":"ash","name":"Ashburn"}],
				"sizes":[{"id":"cx22","cpus":2,"memory_mb":4096,"disk_gb":40,"arch":"amd64","monthly":4.51,"currency":"EUR","regions":["fsn1"],"prices":{"fsn1":4.51}},
				{"id":"cpx11","cpus":2,"memory_mb":2048,"disk_gb":40,"arch":"amd64","monthly":5.18,"currency":"EUR","regions":["ash"]}],
				"images":[{"id":"ubuntu-24.04","name":"Ubuntu 24.04"}]}`)
		case "POST /api/v1/cloud/servers":
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"name":"web-2","provider":"hetzner","region":"fsn1","size":"cx22","monthly":4.51,"currency":"EUR"}`)
		case "GET /api/v1/dns":
			_, _ = io.WriteString(w, `{"configured":true,"zones":[{"name":"example.com"}],"hosts":[
				{"host":"shop.example.com","project":"shop","service":"web","proxied":true,"state":"managed","records":["A 203.0.113.20"]},
				{"host":"taken.example.com","project":"shop","service":"web","state":"conflict","message":"Cloudflare already has A 192.0.2.1"}]}`)
		case "GET /api/v1/certificates":
			_, _ = io.WriteString(w, `{"certificates":[{"name":"*.preview.example.com","auto":true,"status":"issued","not_after":"2027-03-01T00:00:00Z"}]}`)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()

	out, code := runCLI(t, srv, "cloud")
	if code != 0 || !strings.Contains(out, "Hetzner        token set") || !strings.Contains(out, "4.51 EUR") || !strings.Contains(out, "web-1: Installing") {
		t.Fatalf("cloud: %d\n%s", code, out)
	}
	if out, code = runCLI(t, srv, "cloud", "options", "--region", "fsn1", "hetzner"); code != 0 || !strings.Contains(out, "cx22") || strings.Contains(out, "cpx11") {
		t.Fatalf("options: %d\n%s", code, out)
	}
	stdin = strings.NewReader("htok\n")
	if out, code = runCLI(t, srv, "cloud", "token", "set", "hetzner"); code != 0 || body["token"] != "htok" {
		t.Fatalf("token set: %d %v\n%s", code, body, out)
	}
	stdin = strings.NewReader("")
	if _, code = runCLI(t, srv, "cloud", "token", "set", "hetzner"); code == 0 {
		t.Fatal("token set without a token")
	}
	if out, code = runCLI(t, srv, "cloud", "create", "--provider", "hetzner", "--region", "fsn1", "--size", "cx22", "web-2"); code != 0 ||
		body["name"] != "web-2" || !strings.Contains(out, "4.51 EUR a month") {
		t.Fatalf("create: %d %v\n%s", code, body, out)
	}
	if _, code = runCLI(t, srv, "nodes", "remove", "--keep", "n1"); code != 0 || calls[len(calls)-1] != "DELETE /api/v1/nodes/n1?keep=true" {
		t.Fatalf("remove --keep: %v", calls)
	}
	if out, code = runCLI(t, srv, "dns"); code != 0 || !strings.Contains(out, "managed (proxied)") || !strings.Contains(out, "taken.example.com: Cloudflare already") {
		t.Fatalf("dns: %d\n%s", code, out)
	}
	stdin = strings.NewReader("cftok")
	if _, code = runCLI(t, srv, "dns", "token", "set"); code != 0 || body["token"] != "cftok" {
		t.Fatalf("dns token: %d %v", code, body)
	}
	if out, code = runCLI(t, srv, "certs"); code != 0 || !strings.Contains(out, "*.preview.example.com") || !strings.Contains(out, "for previews") {
		t.Fatalf("certs: %d\n%s", code, out)
	}
	if _, code = runCLI(t, srv, "certs", "renew", "*.apps.example.com"); code != 0 || !strings.HasSuffix(calls[len(calls)-1], "/renew") {
		t.Fatalf("renew: %v", calls)
	}
}
