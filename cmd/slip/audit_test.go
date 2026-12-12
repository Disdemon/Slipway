package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAuditCommand(t *testing.T) {
	var gotQuery, gotRetention string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/audit":
			gotQuery = r.URL.RawQuery
			_, _ = io.WriteString(w, `{"entries":[
				{"seq":7,"at":"2026-12-12T10:00:00Z","actor_kind":"token","actor":"ada@example.com","token":"ci","address":"203.0.113.7",
				 "action":"service.env.set","project":"shop","target":"web","status":200},
				{"seq":6,"at":"2026-12-12T09:00:00Z","actor_kind":"system","actor":"slipd","action":"build.push","project":"shop","environment":"staging","target":"web"},
				{"seq":5,"at":"2026-12-12T08:00:00Z","actor_kind":"anonymous","actor":"eve@example.com","action":"auth.login","status":401}],"next":5}`)
		case "GET /api/v1/audit/export":
			gotQuery = r.URL.RawQuery
			_, _ = io.WriteString(w, "seq,at\n7,2026-12-12T10:00:00Z\n")
		case "GET /api/v1/audit/verify":
			_, _ = io.WriteString(w, `{"ok":false,"checked":4,"from":1,"head":7,"broken_at":5,"problem":"entry 5 was changed"}`)
		case "GET /api/v1/audit/settings":
			_, _ = io.WriteString(w, `{"retention_days":365}`)
		case "PUT /api/v1/audit/settings":
			b, _ := io.ReadAll(r.Body)
			gotRetention = string(b)
			_, _ = io.WriteString(w, string(b))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	out, code := runCLI(t, srv, "audit", "--project", "shop", "--action", "service.", "--since", "24h")
	if code != 0 || !strings.Contains(out, "ada@example.com (token ci)") || !strings.Contains(out, "shop/staging/web") ||
		!strings.Contains(out, "eve@example.com (not signed in)") || !strings.Contains(out, "More with --limit") {
		t.Fatalf("audit (%d):\n%s", code, out)
	}
	if !strings.Contains(gotQuery, "project=shop") || !strings.Contains(gotQuery, "action=service.") || !strings.Contains(gotQuery, "since=") ||
		!strings.Contains(gotQuery, "limit=50") {
		t.Errorf("query %s", gotQuery)
	}

	file := filepath.Join(t.TempDir(), "audit.csv")
	if out, code := runCLI(t, srv, "audit", "export", "--actor", "ada", "-o", file); code != 0 {
		t.Fatalf("export (%d): %s", code, out)
	}
	if b, _ := os.ReadFile(file); !strings.HasPrefix(string(b), "seq,at\n7,") || !strings.Contains(gotQuery, "format=csv") ||
		!strings.Contains(gotQuery, "actor=ada") {
		t.Errorf("export %q, query %s", b, gotQuery)
	}

	if out, code := runCLI(t, srv, "audit", "verify"); code == 0 || !strings.Contains(out, "at entry 5: entry 5 was changed") {
		t.Errorf("verify (%d): %s", code, out)
	}
	if out, _ := runCLI(t, srv, "audit", "retention"); !strings.Contains(out, "kept for 365 days") {
		t.Errorf("retention: %s", out)
	}
	if out, code := runCLI(t, srv, "audit", "retention", "90"); code != 0 || gotRetention != `{"retention_days":90}` {
		t.Errorf("set retention (%d): %s, sent %s", code, out, gotRetention)
	}
}

func TestAuditTime(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Time{
		"24h":                  now.Add(-24 * time.Hour),
		"7d":                   now.AddDate(0, 0, -7),
		"2026-12-01T00:00:00Z": time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
	} {
		if got, err := auditTime(in, now); err != nil || !got.Equal(want) {
			t.Errorf("%s: %v, %v", in, got, err)
		}
	}
	if _, err := auditTime("yesterday", now); err == nil {
		t.Error("yesterday was taken")
	}
}
