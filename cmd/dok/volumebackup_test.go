package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestVolumeBackupCLI(t *testing.T) {
	var sent map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.RequestURI() {
		case "PUT /api/v1/projects/shop/services/app/volume-backup":
			sent = nil
			_ = json.NewDecoder(r.Body).Decode(&sent)
			if sent["schedule"] == "" {
				_, _ = io.WriteString(w, `{"name":"app"}`)
				return
			}
			_, _ = io.WriteString(w, `{"name":"app","volume_backup":{"schedule":"daily","keep":7,"stop":true}}`)
		case "POST /api/v1/projects/shop/services/app/backups/1/restore":
			_, _ = io.WriteString(w, `{"number":3,"kind":"restore","restore_of":1,"after":2}`)
		case "GET /api/v1/projects/shop/services/app/backups":
			_, _ = io.WriteString(w, `{"backups":[{"number":2,"kind":"backup","trigger":"before-restore","status":"queued","created_at":"2026-12-12T10:00:00Z"}]}`)
		default:
			http.Error(w, `{"error":"unexpected `+r.Method+" "+r.URL.RequestURI()+`"}`, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	out, code := runCLI(t, srv, "backups", "schedule", "--project", "shop", "--every", "daily", "--stop", "app")
	if code != 0 || sent["schedule"] != "daily" || sent["stop"] != true || !strings.Contains(out, "backed up daily, keeping the last 7") ||
		!strings.Contains(out, "stopped while they are copied") {
		t.Fatalf("schedule: %d %v\n%s", code, sent, out)
	}
	if out, code = runCLI(t, srv, "backups", "schedule", "--project", "shop", "--every", "off", "app"); code != 0 || sent["schedule"] != "" ||
		!strings.Contains(out, "only when asked") {
		t.Fatalf("off: %d %v\n%s", code, sent, out)
	}
	if out, code = runCLI(t, srv, "backups", "schedule", "--project", "shop", "app"); code == 0 || !strings.Contains(out, "--every") {
		t.Fatalf("no --every: %d\n%s", code, out)
	}
	if out, code = runCLI(t, srv, "backups", "restore", "--yes", "--project", "shop", "app", "1"); code != 0 || !strings.Contains(out, "backed up first, as #2") {
		t.Fatalf("restore: %d\n%s", code, out)
	}
	if out, code = runCLI(t, srv, "backups", "--project", "shop", "app"); code != 0 || !strings.Contains(out, "what was there before #3") {
		t.Fatalf("list: %d\n%s", code, out)
	}
}
