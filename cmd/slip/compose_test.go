package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestComposeCommands(t *testing.T) {
	var mu sync.Mutex
	var gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		gotPath = r.Method + " " + r.URL.RequestURI()
		gotBody = nil
		if b, _ := io.ReadAll(r.Body); len(b) > 0 {
			_ = json.Unmarshal(b, &gotBody)
		}
		w.Header().Set("Content-Type", "application/json")
		st := `{"project":"shop","environment":"production","name":"app","git":{"repository":"https://github.com/acme/shop.git","branch":"main","path":"compose.yaml"},
			"commit":"0123456789abcdef0123456789abcdef01234567","services":["db","web"],"warnings":["db: healthcheck is not supported"],
			"removed":["old"],"applied_at":"2026-12-11T12:00:00Z"}`
		switch {
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/stacks"):
			fmt.Fprintf(w, `{"stacks":[%s]}`, st)
		default:
			fmt.Fprint(w, st)
		}
	}))
	defer srv.Close()

	out, code := runCLI(t, srv, "compose", "up", "--project", "shop", "--git", "https://github.com/acme/shop.git")
	if code != 0 || gotPath != "PUT /api/v1/projects/shop/stacks/shop" || gotBody["git"].(map[string]any)["repository"] != "https://github.com/acme/shop.git" ||
		!strings.Contains(out, "Stack shop/app applied: db, web, from https://github.com/acme/shop.git compose.yaml on main at 0123456789ab") ||
		!strings.Contains(out, "  - db: healthcheck is not supported") || !strings.Contains(out, "still running: old") ||
		!strings.Contains(out, "slip rm --project shop <name>") {
		t.Fatalf("up --git: %d %s %s", code, gotPath, out)
	}

	dir := filepath.Join(t.TempDir(), "My Tools")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "compose.yaml")
	if err := os.WriteFile(file, []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, code := runCLI(t, srv, "compose", "up", "--project", "shop", "--environment", "staging", "-f", file); code != 0 ||
		gotPath != "PUT /api/v1/projects/shop/stacks/my-tools?environment=staging" || gotBody["content"] != "services: {}\n" {
		t.Fatalf("up -f: %d %s %s", code, gotPath, out)
	}
	if out, code := runCLI(t, srv, "compose", "up", "-f", file, "--git", "x"); code != 1 || !strings.Contains(out, "usage") {
		t.Fatalf("both sources: %d %s", code, out)
	}

	if out, code := runCLI(t, srv, "compose", "--project", "shop"); code != 0 || gotPath != "GET /api/v1/projects/shop/stacks" ||
		!strings.Contains(out, "shop/app") || !strings.Contains(out, "github.com/acme/shop#main") {
		t.Fatalf("ls: %d %s", code, out)
	}
	if _, code := runCLI(t, srv, "compose", "apply", "--project", "shop", "app"); code != 0 || gotPath != "POST /api/v1/projects/shop/stacks/app/apply" {
		t.Fatalf("apply: %d %s", code, gotPath)
	}
	if out, code := runCLI(t, srv, "compose", "rm", "--project", "shop", "app"); code != 0 || gotPath != "DELETE /api/v1/projects/shop/stacks/app" ||
		!strings.Contains(out, "keep running") {
		t.Fatalf("rm: %d %s", code, out)
	}
	for in, want := range map[string]string{"My Tools": "my-tools", "acme_shop.v2": "acme-shop-v2", "123": "", "": ""} {
		if got := stackName(in); got != want {
			t.Errorf("stackName(%q) = %q, want %q", in, got, want)
		}
	}
}
