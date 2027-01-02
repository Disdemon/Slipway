package proxy

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/workload"
)

func TestHashedNames(t *testing.T) {
	hashed, ordinary := regexp.MustCompile(hashedName), regexp.MustCompile(ordinaryName)
	for name, want := range map[string]bool{
		"index-BwQ3pXyZ.js": true, "index-BwQ3pXyZ.js.map": true, "main.3f2a1b9c.chunk.js": true, "main.3f2a1b9c.css": true, "hoisted.D4fk_2aB.css": true,
		"logo-background.png": false, "logo-Background.png": false, "photo-20240101.png": false, "icon-32x32.png": false,
		"logo.png": false, "app.component.min.js": false, "my_background.png": false,
	} {
		if got := hashed.MatchString("/assets/"+name) && !ordinary.MatchString("/assets/"+name); got != want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// TestSiteWithCaddy asks a real Caddy, whose program DOKFORGE_CADDY names. In
// CI the Docker tests do the same with the image DokForge runs.
func TestSiteWithCaddy(t *testing.T) {
	bin := os.Getenv("DOKFORGE_CADDY")
	if bin == "" {
		t.Skip("set DOKFORGE_CADDY to a caddy program")
	}
	dir := filepath.ToSlash(t.TempDir())
	put := func(name, body string) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	long := strings.Repeat("a page that is long enough to be worth making smaller ", 40)
	put("current/files/index.html", "home")
	put("current/files/about.html", "about")
	put("current/files/docs/index.html", "docs")
	put("current/files/empty/pic.png", "pic")
	put("current/files/long.html", long)
	put("current/files/a b.html", "space")
	put("current/files/100%.html", "percent")
	put("current/files/assets/app-BwQ3pXyZ.js", "new")
	put("current/files/assets/logo.png", "logo")
	put("previous/files/assets/app-A1b2C3d4.js", "old")
	put("previous/files/old.html", "old page")

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	site := func(host string, r Route) map[string]any {
		return map[string]any{"match": []any{map[string]any{"host": []string{host}}}, "handle": handlers(r, "")}
	}
	of := func(fallback string) *Site { return &Site{Dir: dir, Fallback: fallback, Assets: "assets"} }
	cfg, err := json.Marshal(map[string]any{
		"admin": map[string]any{"disabled": true},
		"apps": map[string]any{"http": map[string]any{"servers": map[string]any{"s": map[string]any{
			"listen": []string{addr}, "automatic_https": map[string]any{"disable": true},
			"routes": []any{
				site("spa.test", Route{Site: of(workload.SiteIndex)}),
				site("pages.test", Route{Site: of(workload.SiteNotFound)}),
				site("either.test", Route{Site: of(workload.SiteEither)}),
				site("path.test", Route{Upstream: "127.0.0.1:1", Paths: []Path{{Path: "/manual", Strip: true, To: Route{Site: of(workload.SiteNotFound)}}}}),
				site("rules.test", Route{Site: of(workload.SiteNotFound), Headers: []Header{{Action: "set", Name: "Cache-Control", Value: "max-age=60"}}}),
			}}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	put("caddy.json", string(cfg))
	var logs bytes.Buffer
	cmd := exec.Command(bin, "run", "--config", filepath.Join(dir, "caddy.json"))
	cmd.Env = append(os.Environ(), "XDG_DATA_HOME="+dir, "XDG_CONFIG_HOME="+dir)
	cmd.Stdout, cmd.Stderr = &logs, &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{DisableCompression: true}}
	ask := func(host, path string, headers ...string) (*http.Response, string) {
		t.Helper()
		var last error
		for range 50 {
			req, err := http.NewRequest(http.MethodGet, "http://"+addr+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Host = host
			for i := 0; i < len(headers); i += 2 {
				req.Header.Set(headers[i], headers[i+1])
			}
			resp, err := client.Do(req)
			if err != nil {
				last = err
				time.Sleep(100 * time.Millisecond)
				continue
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			return resp, string(body)
		}
		t.Fatalf("%v\n%s", last, logs.String())
		return nil, ""
	}
	const nowhere = "404 There is nothing at this address.\n"
	expect := func(host, path, want string) {
		t.Helper()
		resp, body := ask(host, path)
		got := fmt.Sprintf("%d %s", resp.StatusCode, body)
		if l := resp.Header.Get("Location"); l != "" {
			got = fmt.Sprintf("%d to %s", resp.StatusCode, l)
		}
		if got != want {
			t.Errorf("%s%s: %q, want %q", host, path, got, want)
		}
	}
	for path, want := range map[string]string{
		"/": "200 home", "/index.html": "200 home", "/about": "200 about", "/about?x=1": "200 about", "/about.html": "200 about",
		"/docs": "308 to /docs/", "/docs/": "200 docs", "/a%20b": "200 space", "/a%20b.html": "200 space", "/100%25": "200 percent",
		"/empty/pic.png": "200 pic", "/empty/": nowhere, "/empty": nowhere, "/nothing": nowhere, "/nothing/": nowhere,
		"/assets/app-BwQ3pXyZ.js": "200 new", "/assets/app-A1b2C3d4.js": "200 old", "/assets/gone-A1b2C3d5.js": nowhere, "/assets/": nowhere,
		"/old": nowhere, "/%2e%2e/%2e%2e/caddy.json": nowhere, "/..%2f..%2fcaddy.json": nowhere, "/*": nowhere, "/{http.request.host}": nowhere,
	} {
		expect("pages.test", path, want)
	}
	expect("spa.test", "/any/where", "200 home")
	expect("spa.test", "/empty/", "200 home")
	expect("spa.test", "/assets/gone.js", nowhere)
	expect("either.test", "/any/where", "200 home")
	expect("path.test", "/manual", "308 to /manual/")
	expect("path.test", "/manual/", "200 home")
	expect("path.test", "/manual/about", "200 about")
	expect("path.test", "/manual/docs", "308 to /manual/docs/")

	put("current/files/404.html", "own")
	expect("pages.test", "/nothing", "404 own")
	expect("either.test", "/any/where", "404 own")
	expect("spa.test", "/any/where", "200 home")

	for path, want := range map[string]string{"/": revalidate, "/about": revalidate, "/nothing": revalidate, "/assets/logo.png": revalidate,
		"/assets/app-BwQ3pXyZ.js": forever, "/assets/app-A1b2C3d4.js": forever} {
		resp, _ := ask("pages.test", path)
		if got := resp.Header.Get("Cache-Control"); got != want {
			t.Errorf("%s may be kept: %q, want %q", path, got, want)
		}
		if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: %v", path, resp.Header)
		}
	}
	if resp, _ := ask("rules.test", "/about"); resp.Header.Get("Cache-Control") != "max-age=60" {
		t.Errorf("the domain's own rule: %v", resp.Header)
	}
	resp, _ := ask("pages.test", "/about")
	if resp, body := ask("pages.test", "/about", "If-None-Match", resp.Header.Get("Etag")); resp.StatusCode != 304 || body != "" {
		t.Errorf("asked again: %d %q", resp.StatusCode, body)
	}
	resp, body := ask("pages.test", "/long", "Accept-Encoding", "gzip")
	if resp.Header.Get("Content-Encoding") != "gzip" || len(body) >= len(long) {
		t.Fatalf("not made smaller: %v", resp.Header)
	}
	zr, err := gzip.NewReader(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := io.ReadAll(zr); string(raw) != long {
		t.Error("made smaller, and broken")
	}
}
