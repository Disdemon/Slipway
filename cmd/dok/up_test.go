package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestIgnoreRules(t *testing.T) {
	rules := parseIgnore("# comment\nnode_modules/\n*.log\n/dist\nbuild/**/cache\n!keep.log\ndocs/*.md\n\n")
	matches := func(name string, dir bool) bool {
		r := rules.last(name, dir)
		return r != nil && !r.negate
	}
	for name, want := range map[string]bool{
		"node_modules":        true, // as a folder
		"app/node_modules":    true,
		"server.log":          true,
		"logs/server.log":     true,
		"keep.log":            false,
		"dist":                true,
		"app/dist":            false, // anchored
		"build/a/b/cache":     true,
		"build/cache":         true,
		"docs/readme.md":      true,
		"docs/deep/readme.md": false,
		"src/main.go":         false,
	} {
		if got := matches(name, name == "node_modules" || name == "app/node_modules" || name == "dist" || strings.HasSuffix(name, "cache")); got != want {
			t.Errorf("match(%q) = %v, want %v", name, got, want)
		}
	}
	if matches("node_modules", false) {
		t.Error("node_modules/ matched a file")
	}
}

func listArchive(t *testing.T, archive []byte) map[string]string {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	out := map[string]string{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		out[hdr.Name] = string(b)
	}
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPackSource(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"Dockerfile":          "FROM nginx\n",
		"site/index.html":     "hi",
		".git/HEAD":           "ref: refs/heads/main\n",
		"node_modules/x/y.js": "big",
		"debug.log":           "noise",
		".gitignore":          "node_modules/\n*.log\n",
	})
	a, err := packSource(dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	got := listArchive(t, a.archive)
	want := map[string]string{"Dockerfile": "FROM nginx\n", "site/": "", "site/index.html": "hi", ".gitignore": "node_modules/\n*.log\n"}
	if a.files != 3 || len(got) != len(want) {
		t.Fatalf("%d files, archive %v", a.files, got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	// The same files make the same archive, whenever they were written.
	if err := os.Chtimes(filepath.Join(dir, "Dockerfile"), time.Unix(1e9, 0), time.Unix(1e9, 0)); err != nil {
		t.Fatal(err)
	}
	again, err := packSource(dir, dir)
	if err != nil || !bytes.Equal(a.archive, again.archive) {
		t.Fatalf("a second archive differs: %v", err)
	}
	// .dokforgeignore wins over .gitignore.
	writeFiles(t, dir, map[string]string{".dokforgeignore": "site/\n"})
	b, _ := packSource(dir, dir)
	if got := listArchive(t, b.archive); got["site/index.html"] != "" || got["debug.log"] != "noise" {
		t.Errorf("with .dokforgeignore: %v", got)
	}
}

func TestUpCommand(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"dokforge.toml": `project = "shop"

[services.web]
build = "web"

[services.worker]
build = "web"
command = ["worker"]

[services.adminer]
image = "adminer:4"
`,
		"web/Dockerfile": "FROM nginx\n",
	})
	var mu sync.Mutex
	var calls []string
	var stackBody map[string]any
	var uploads int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, r.Method+" "+r.URL.RequestURI())
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects":
			fmt.Fprint(w, `{"projects":[{"name":"default"}]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/projects":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"name":"shop"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/shop/services":
			fmt.Fprint(w, `{"services":[]}`)
		case r.URL.Path == "/api/v1/sources":
			uploads++
			if r.Header.Get("Content-Type") != "application/gzip" || len(listArchive(t, body)) != 1 {
				http.Error(w, `{"error":"bad archive"}`, http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"digest":%q,"size":%d}`, strings.Repeat("ab", 32), len(body))
		case r.Method == http.MethodPut:
			_ = json.Unmarshal(body, &stackBody)
			fmt.Fprint(w, `{"project":"shop","environment":"staging","name":"dokforge","kind":"dokforge","services":["adminer","web","worker"],
				"warnings":[],"removed":["old"],"applied_at":"2026-12-11T12:00:00Z"}`)
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	file := filepath.Join(dir, "dokforge.toml")
	out, code := runCLI(t, srv, "up", "-f", file, "--environment", "staging")
	if code != 0 {
		t.Fatalf("up: %d %s", code, out)
	}
	if uploads != 1 || stackBody["kind"] != "dokforge" || !strings.Contains(stackBody["content"].(string), "[services.web]") {
		t.Fatalf("uploads %d, body %v", uploads, stackBody)
	}
	if u := stackBody["uploads"].(map[string]any); len(u) != 2 || u["web"] != strings.Repeat("ab", 32) || u["worker"] != u["web"] {
		t.Fatalf("uploads %v", u)
	}
	for _, want := range []string{"Made project shop.", "for web: 1 files", "Stack shop/staging/dokforge applied: adminer, web, worker, from a dokforge.toml applied with dok up", "still running: old"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if !slices.Contains(calls, "PUT /api/v1/projects/shop/stacks/dokforge?environment=staging") {
		t.Errorf("calls %v", calls)
	}

	// --prune asks, and removes only on yes.
	stdin = strings.NewReader("n\n")
	defer func() { stdin = os.Stdin }()
	calls = nil
	if out, code := runCLI(t, srv, "up", "-f", file, "--prune"); code != 0 || !strings.Contains(out, "Remove old, and their data?") ||
		!strings.Contains(out, "Nothing removed.") || slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, "DELETE") }) {
		t.Fatalf("prune, declined: %d %s %v", code, out, calls)
	}
	if out, code := runCLI(t, srv, "up", "-f", file, "--prune", "--yes"); code != 0 || !strings.Contains(out, "Removed old.") ||
		!slices.Contains(calls, "DELETE /api/v1/projects/shop/services/old") {
		t.Fatalf("prune: %d %s %v", code, out, calls)
	}

	// The file is checked before anything is sent.
	writeFiles(t, dir, map[string]string{"bad.toml": "[services.web]\nimgae = \"x\"\n"})
	calls = nil
	if out, code := runCLI(t, srv, "up", "-f", filepath.Join(dir, "bad.toml")); code == 0 || !strings.Contains(out, "unknown key services.web.imgae") || len(calls) != 0 {
		t.Fatalf("bad file: %d %s %v", code, out, calls)
	}
	if out, code := runCLI(t, srv, "up", "-f", file, "--project", "other"); code == 0 || !strings.Contains(out, "is for project shop, not other") {
		t.Fatalf("another project: %d %s", code, out)
	}
	if out, code := runCLI(t, srv, "validate", "-f", file); code != 0 || !strings.Contains(out, "is valid: 3 services, 0 databases") {
		t.Fatalf("validate: %d %s", code, out)
	}
}

func TestExportAndEject(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.RequestURI() {
		case "/api/v1/projects/shop/manifest?environment=staging":
			fmt.Fprint(w, `{"content":"project = \"shop\"\n"}`)
		case "/api/v1/projects/shop/eject":
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			fmt.Fprintf(w, `{"files":{"docker-compose.yml":"name: shop\n","backup/backup.sh":"#!/bin/sh\n",".env":"K=%v\n"},"notes":["api: put its source in ./api"]}`, req["with_secrets"])
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	if out, code := runCLI(t, srv, "export", "--project", "shop", "--environment", "staging"); code != 0 || out != "project = \"shop\"\n" {
		t.Fatalf("export: %d %q", code, out)
	}
	dir := filepath.Join(t.TempDir(), "out")
	out, code := runCLI(t, srv, "eject", "--project", "shop", "--with-secrets", "-o", dir)
	if code != 0 || !strings.Contains(out, "docker compose up -d") || !strings.Contains(out, "  - api: put its source in ./api") {
		t.Fatalf("eject: %d %s", code, out)
	}
	if b, err := os.ReadFile(filepath.Join(dir, ".env")); err != nil || string(b) != "K=true\n" {
		t.Fatalf(".env %q %v", b, err)
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(filepath.Join(dir, "backup", "backup.sh")); err != nil || fi.Mode().Perm() != 0o755 {
			t.Fatalf("backup.sh %v %v", fi.Mode(), err)
		}
	}
	if out, code := runCLI(t, srv, "eject", "--project", "shop", "-o", dir); code == 0 || !strings.Contains(out, "is there already") {
		t.Fatalf("eject over files: %d %s", code, out)
	}
	if _, code := runCLI(t, srv, "eject", "--project", "shop", "-o", dir, "--force"); code != 0 {
		t.Fatal("eject --force failed")
	}
}
