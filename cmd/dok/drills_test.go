package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDrillsCLI(t *testing.T) {
	var sent map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /api/v1/projects/shop/services/db":
			_, _ = io.WriteString(w, `{"name":"db","drill":{"schedule":"daily","at":"04:00","check":"SELECT 1"},
				"last_drill":{"number":5,"status":"failed","backup":4,"verified":"2026-12-12T04:05:00Z"}}`)
		case "GET /api/v1/projects/shop/services/db/backups":
			_, _ = io.WriteString(w, `{"backups":[{"number":5,"kind":"drill","status":"failed","trigger":"schedule","restore_of":4,
				"message":"the restored copy has no rows; the backup had 120","counts":{"objects":3,"rows":0},"created_at":"2026-12-13T04:00:00Z"},
				{"number":4,"kind":"backup","status":"succeeded","trigger":"schedule","created_at":"2026-12-13T03:00:00Z"}]}`)
		case "POST /api/v1/projects/shop/services/db/drills":
			sent = nil
			_ = json.NewDecoder(r.Body).Decode(&sent)
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"number":6,"kind":"drill","restore_of":4}`)
		case "PUT /api/v1/projects/shop/services/db/drill":
			sent = nil
			_ = json.NewDecoder(r.Body).Decode(&sent)
			b, _ := json.Marshal(map[string]any{"name": "db", "drill": sent})
			_, _ = w.Write(b)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	out, code := runCLI(t, srv, "drills", "--project", "shop", "db")
	if code != 0 || !strings.Contains(out, "Last verified restore:") || !strings.Contains(out, "3 / 0") || !strings.Contains(out, "no rows") ||
		strings.Contains(out, "#4\t") {
		t.Fatalf("list: %d %s", code, out)
	}
	if out, code = runCLI(t, srv, "drills", "now", "--project", "shop", "db"); code != 0 || !strings.Contains(out, "Drill #6 restores backup #4") || len(sent) != 0 {
		t.Fatalf("now: %d %s %v", code, out, sent)
	}
	if out, code = runCLI(t, srv, "drills", "now", "--project", "shop", "db", "#3"); code != 0 || sent["backup"] != float64(3) {
		t.Fatalf("now #3: %d %s %v", code, out, sent)
	}
	out, code = runCLI(t, srv, "drills", "schedule", "--project", "shop", "--at", "02:30", "db")
	if code != 0 || sent["schedule"] != "daily" || sent["at"] != "02:30" || sent["check"] != "SELECT 1" ||
		!strings.Contains(out, "drilled daily from 02:30 UTC") || !strings.Contains(out, "Each drill also runs: SELECT 1") {
		t.Fatalf("schedule: %d %s %v", code, out, sent)
	}
	if out, code = runCLI(t, srv, "drills", "schedule", "--project", "shop", "--every", "off", "--check", "-", "db"); code != 0 ||
		sent["check"] != "" || !strings.Contains(out, "only when asked") {
		t.Fatalf("off: %d %s %v", code, out, sent)
	}
}

func TestPITRCLI(t *testing.T) {
	var sent map[string]any
	on := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /api/v1/projects/shop/services/db/pitr":
			if !on {
				_, _ = io.WriteString(w, `{"on":false,"keep":0,"segments":0,"bytes":0,"pending":0}`)
				return
			}
			_, _ = io.WriteString(w, `{"on":true,"keep":7,"from":"2026-12-10T00:00:00Z","until":"2026-12-13T09:00:00Z","gaps":[{"from":"2026-12-11T00:00:00Z","until":"2026-12-11T02:00:00Z"},{"from":"2026-12-13T09:00:00Z"}],"segments":120,
				"bytes":2048,"pending":2,"oldest_pending":"2026-12-13T09:01:00Z","error":"storage answered 403 Forbidden"}`)
		case "PUT /api/v1/projects/shop/services/db/pitr":
			sent = nil
			_ = json.NewDecoder(r.Body).Decode(&sent)
			_, _ = io.WriteString(w, `{"name":"db"}`)
		case "POST /api/v1/projects/shop/services/db/pitr/restore":
			sent = nil
			_ = json.NewDecoder(r.Body).Decode(&sent)
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"name":"db-1213-0941"}`)
		case "POST /api/v1/projects/shop/services/db-1213-0941/switch":
			_, _ = io.WriteString(w, `{"switched":["web","worker"]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	out, code := runCLI(t, srv, "pitr", "--project", "shop", "db")
	if code != 0 || !strings.Contains(out, "keeping 7 days") || !strings.Contains(out, "120 segments, 2.0 KiB") ||
		!strings.Contains(out, "Waiting to ship: 2 segments") || strings.Count(out, "is missing") != 2 || !strings.Contains(out, "Shipping failed: storage answered 403") {
		t.Fatalf("status: %d %s", code, out)
	}
	if out, code = runCLI(t, srv, "pitr", "on", "--project", "shop", "--keep", "14", "db"); code != 0 || sent["on"] != true || sent["keep"] != float64(14) {
		t.Fatalf("on: %d %s %v", code, out, sent)
	}
	if out, code = runCLI(t, srv, "pitr", "off", "--project", "shop", "db"); code != 0 || sent["on"] != false || sent["keep"] != nil {
		t.Fatalf("off: %d %s %v", code, out, sent)
	}
	on = false
	if out, code = runCLI(t, srv, "pitr", "--project", "shop", "db"); code != 0 || !strings.Contains(out, "is off") {
		t.Fatalf("status off: %d %s", code, out)
	}
	if out, code = runCLI(t, srv, "pitr", "restore", "--project", "shop", "--to", "2026-12-13T10:41:00+01:00", "db"); code != 0 ||
		sent["time"] != "2026-12-13T09:41:00Z" || !strings.Contains(out, "into a new database db-1213-0941") {
		t.Fatalf("restore: %d %s %v", code, out, sent)
	}
	if out, code = runCLI(t, srv, "pitr", "restore", "--project", "shop", "--to", "yesterday", "db"); code == 0 || !strings.Contains(out, "RFC 3339") {
		t.Fatalf("bad time: %d %s", code, out)
	}
	if out, code = runCLI(t, srv, "pitr", "switch", "--project", "shop", "db-1213-0941"); code == 0 || !strings.Contains(out, "--yes") {
		t.Fatalf("switch without --yes: %d %s", code, out)
	}
	if out, code = runCLI(t, srv, "pitr", "switch", "--yes", "--project", "shop", "db-1213-0941"); code != 0 || !strings.Contains(out, "redeploying: web, worker") {
		t.Fatalf("switch: %d %s", code, out)
	}
}
