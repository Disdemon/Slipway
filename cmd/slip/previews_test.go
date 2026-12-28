package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// previewSlipd keeps one project's preview settings like slipd does.
type previewSlipd struct {
	mu       sync.Mutex
	settings *previewSettings
	removed  string
	listed   string
}

func (f *previewSlipd) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects":
		_ = json.NewEncoder(w).Encode(map[string]any{"projects": []map[string]any{{"name": "shop", "previews": f.settings}}})
	case r.Method == http.MethodPut && r.URL.Path == "/api/v1/projects/shop/previews":
		var s previewSettings
		_ = json.NewDecoder(r.Body).Decode(&s)
		if s.TTLSeconds == 0 {
			s.TTLSeconds = 72 * 3600
		}
		if s.Max == 0 {
			s.Max = 5
		}
		f.settings = &s
		_ = json.NewEncoder(w).Encode(map[string]any{"name": "shop", "previews": s})
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/projects/shop/previews":
		fmt.Fprint(w, `{"preview":{"project":"shop","environment":"cart","kind":"branch","branch":"feature/cart","expires_at":"2026-12-12T12:00:00Z"},
			"created":true,"building":["web"],"notes":["db's secrets (PASSWORD) are not copied"]}`)
	case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/projects/shop/previews":
		f.settings = nil
		fmt.Fprint(w, `{"name":"shop"}`)
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/previews"):
		f.listed = r.URL.Path
		fmt.Fprint(w, `{"previews":[{"project":"shop","environment":"pr-12","repository":"acme/shop","pr":12,
			"title":"Add a cart","commit":"0123456789abcdef0123456789abcdef01234567","expires_at":"2026-12-12T12:00:00Z"}]}`)
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/projects/shop/previews/"):
		f.removed = strings.TrimPrefix(r.URL.Path, "/api/v1/projects/shop/previews/")
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `{"error":"unexpected %s %s"}`, r.Method, r.URL.Path)
	}
}

func TestPreviewsCommands(t *testing.T) {
	f := &previewSlipd{}
	srv := httptest.NewServer(f)
	defer srv.Close()

	if out, code := runCLI(t, srv, "previews", "env", "--project", "shop"); code != 1 || !strings.Contains(out, "previews are off for shop") {
		t.Fatalf("env while off: %d %s", code, out)
	}
	if out, code := runCLI(t, srv, "previews", "enable", "--project", "shop"); code != 1 || !strings.Contains(out, "needs --domain") {
		t.Fatalf("enable without a domain: %d %s", code, out)
	}
	out, code := runCLI(t, srv, "previews", "enable", "--project", "shop", "--domain", "preview.example.com", "--ttl", "24h")
	if code != 0 || f.settings.TTLSeconds != 86400 || f.settings.Max != 5 ||
		!strings.Contains(out, "<service>-shop-pr-<N>.preview.example.com") || !strings.Contains(out, "for 24h after") ||
		!strings.Contains(out, "a copy of production") || !strings.Contains(out, "not its secrets") {
		t.Fatalf("enable: %d %s %+v", code, out, f.settings)
	}

	if out, code := runCLI(t, srv, "previews", "env", "set", "--project", "shop", "DATABASE_URL=postgres://staging", "DEBUG=1"); code != 0 {
		t.Fatalf("env set: %d %s", code, out)
	}
	if out, code := runCLI(t, srv, "previews", "env", "unset", "--project", "shop", "DEBUG"); code != 0 || f.settings.TTLSeconds != 86400 {
		t.Fatalf("env unset: %d %s %+v", code, out, f.settings)
	}
	if out, _ := runCLI(t, srv, "previews", "env", "--project", "shop"); out != "DATABASE_URL=postgres://staging\n" {
		t.Fatalf("env = %q", out)
	}
	// Enabling again keeps the overrides, and warns no more.
	out, code = runCLI(t, srv, "previews", "enable", "--project", "shop", "--max", "3")
	if code != 0 || f.settings.Domain != "preview.example.com" || f.settings.Max != 3 || f.settings.Env["DATABASE_URL"] == "" {
		t.Fatalf("enable again: %d %s %+v", code, out, f.settings)
	}

	out, code = runCLI(t, srv, "previews")
	if code != 0 || f.listed != "/api/v1/previews" || !strings.Contains(out, "shop/pr-12") || !strings.Contains(out, "acme/shop#12 Add a cart") ||
		!strings.Contains(out, "0123456789ab ") {
		t.Fatalf("list: %d %s", code, out)
	}
	if runCLI(t, srv, "previews", "--project", "shop"); f.listed != "/api/v1/projects/shop/previews" {
		t.Fatalf("listed %q", f.listed)
	}
	if out, code := runCLI(t, srv, "previews", "create", "--project", "shop", "--branch", "feature/cart", "web"); code != 0 ||
		!strings.Contains(out, "Preview shop/cart of branch feature/cart created") || !strings.Contains(out, "Building web.") {
		t.Fatalf("create: %d %s", code, out)
	}
	if _, code := runCLI(t, srv, "previews", "create", "--project", "shop", "web"); code != 1 {
		t.Fatalf("create of nothing: %d", code)
	}
	if out, code := runCLI(t, srv, "previews", "rm", "--project", "shop", "pr-12"); code != 0 || f.removed != "pr-12" {
		t.Fatalf("rm: %d %s", code, out)
	}
	f.removed = ""
	if out, code := runCLI(t, srv, "previews", "rm", "shop/pr-12"); code != 0 || f.removed != "pr-12" {
		t.Fatalf("rm as listed: %d %s", code, out)
	}
	if out, code := runCLI(t, srv, "previews", "disable", "--project", "shop"); code != 0 || f.settings != nil {
		t.Fatalf("disable: %d %s", code, out)
	}
	if _, code := runCLI(t, srv, "previews", "bogus"); code != 1 {
		t.Fatalf("unknown subcommand: %d", code)
	}
}

func TestShortDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{72 * time.Hour: "72h", 90 * time.Minute: "1h30m", 45 * time.Second: "45s", 90 * time.Second: "1m30s", time.Hour + 30*time.Second: "1h0m30s", 0: "0s"} {
		if got := shortDuration(d); got != want {
			t.Errorf("%v: %q", d, got)
		}
	}
}
