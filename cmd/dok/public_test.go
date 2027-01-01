package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDBPublic(t *testing.T) {
	var sent map[string]any
	public := `{"name":"db","database":{"engine":"postgres"},"public":{"port":20001,"allow":["203.0.113.7/32"],"host":"198.51.100.4",
		"cert":"-----BEGIN CERTIFICATE-----\n","url":"postgresql://app:PASSWORD@198.51.100.4:20001/app?sslmode=require","password_secret":"POSTGRES_PASSWORD"}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.RequestURI() {
		case "PUT /api/v1/projects/shop/services/db/public":
			sent = nil
			_ = json.NewDecoder(r.Body).Decode(&sent)
			if sent["enabled"] == true {
				_, _ = io.WriteString(w, public)
				return
			}
			_, _ = io.WriteString(w, `{"name":"db","database":{"engine":"postgres"}}`)
		case "GET /api/v1/projects/shop/services/db":
			_, _ = io.WriteString(w, public)
		case "GET /api/v1/projects/shop/services/web":
			_, _ = io.WriteString(w, `{"name":"web"}`)
		default:
			http.Error(w, `{"error":"unexpected `+r.Method+" "+r.URL.RequestURI()+`"}`, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	out, code := runCLI(t, srv, "db", "public", "on", "--project", "shop", "--allow", "203.0.113.7, ", "db")
	if code != 0 || sent["enabled"] != true || len(sent["allow"].([]any)) != 1 ||
		!strings.Contains(out, "public on 198.51.100.4:20001") || !strings.Contains(out, "Only these may connect: 203.0.113.7/32") ||
		!strings.Contains(out, "sslmode=require") || !strings.Contains(out, "secret POSTGRES_PASSWORD") {
		t.Fatalf("on: %d %v\n%s", code, sent, out)
	}
	cert := filepath.Join(t.TempDir(), "db.crt")
	if out, code := runCLI(t, srv, "db", "public", "--project", "shop", "--cert-out", cert, "db"); code != 0 || !strings.Contains(out, "Saved its TLS certificate") {
		t.Fatalf("show: %d\n%s", code, out)
	}
	if b, err := os.ReadFile(cert); err != nil || !strings.HasPrefix(string(b), "-----BEGIN CERTIFICATE-----") {
		t.Fatalf("cert file %q %v", b, err)
	}
	if out, code := runCLI(t, srv, "db", "public", "off", "--project", "shop", "db"); code != 0 || sent["enabled"] != false || !strings.Contains(out, "has no public port") {
		t.Fatalf("off: %d %v\n%s", code, sent, out)
	}
	if out, code := runCLI(t, srv, "db", "public", "--project", "shop", "web"); code == 0 || !strings.Contains(out, "not a database") {
		t.Fatalf("web: %d\n%s", code, out)
	}
	if out, code := runCLI(t, srv, "db", "public", "off", "--allow", "1.2.3.4", "db"); code == 0 || !strings.Contains(out, "--allow goes with") {
		t.Fatalf("off --allow: %d\n%s", code, out)
	}
}
