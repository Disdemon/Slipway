package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestDatabaseCommands(t *testing.T) {
	var put map[string]any
	var storage map[string]any
	restored := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "PUT /api/v1/projects/shop/services/db":
			_ = json.NewDecoder(r.Body).Decode(&put)
			_, _ = io.WriteString(w, `{"project":"shop","environment":"production","name":"db","database":{"engine":"postgres","version":"17"}}`)
		case "GET /api/v1/projects/shop/services/db/backups":
			_, _ = io.WriteString(w, `{"backups":[{"number":2,"kind":"restore","status":"succeeded","trigger":"manual","restore_of":1,"created_at":"2026-12-09T12:00:00Z"},
				{"number":1,"kind":"backup","status":"succeeded","trigger":"schedule","size":2048,"databases":["app","stats"],"created_at":"2026-12-09T11:00:00Z"}]}`)
		case "POST /api/v1/projects/shop/services/db/backups/1/restore":
			restored = r.URL.RawQuery
			_, _ = io.WriteString(w, `{"number":2,"kind":"restore"}`)
		case "PUT /api/v1/backup-storage":
			_ = json.NewDecoder(r.Body).Decode(&storage)
			_, _ = io.WriteString(w, `{"configured":true}`)
		default:
			http.Error(w, `{"error":"unexpected `+r.Method+" "+r.URL.Path+`"}`, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	out, code := runCLI(t, srv, "db", "create", "--project", "shop", "--backup", "daily", "db")
	db, _ := put["database"].(map[string]any)
	if code != 0 || db["engine"] != "postgres" || db["backup"] != "daily" || !strings.Contains(out, "DATABASE_URL='${{db.DATABASE_URL}}'") {
		t.Fatalf("db create: %d %v\n%s", code, put, out)
	}
	out, code = runCLI(t, srv, "backups", "--project", "shop", "db")
	if code != 0 || !strings.Contains(out, "2.0 KiB") || !strings.Contains(out, "of #1") || !strings.Contains(out, "2 databases: app, stats.") {
		t.Fatalf("backups: %d\n%s", code, out)
	}
	if out, code = runCLI(t, srv, "backups", "restore", "--project", "shop", "db", "1"); code == 0 || !strings.Contains(out, "--yes") || restored != "" {
		t.Fatalf("restore without --yes: %d\n%s", code, out)
	}
	if out, code = runCLI(t, srv, "backups", "restore", "--yes", "--project", "shop", "db", "#1"); code != 0 || !strings.Contains(out, "Restore #2 of backup #1") {
		t.Fatalf("restore: %d\n%s", code, out)
	}
	stdin = strings.NewReader("SECRET\n")
	defer func() { stdin = os.Stdin }()
	if out, code = runCLI(t, srv, "backups", "storage", "set", "--endpoint", "https://s3.example.com", "--bucket", "b", "--access-key", "AK"); code != 0 ||
		storage["secret_key"] != "SECRET" || storage["bucket"] != "b" {
		t.Fatalf("storage set: %d %v\n%s", code, storage, out)
	}
}
