package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Disdemon/Slipway/internal/version"
)

// stackServer serves project shop: what its services are before and after
// slip up applies a file, and their builds and deploys.
type stackServer struct {
	mu      sync.Mutex
	applied bool
	before  string
	after   string
	failed  string
	builds  map[string]string
	deploys map[string]string
	deleted []string
}

func (s *stackServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/projects/shop/services/")
	name, sub, _ := strings.Cut(rest, "/")
	switch {
	case r.URL.Path == "/api/v1/projects":
		_, _ = io.WriteString(w, `{"projects":[{"name":"shop"}]}`)
	case r.Method == http.MethodPut || strings.HasSuffix(r.URL.Path, "/apply"):
		s.applied = true
		failed := s.failed
		if failed == "" {
			failed = "[]"
		}
		fmt.Fprintf(w, `{"project":"shop","environment":"production","name":"slipway","kind":"slipway","services":["db","site","web"],
			"warnings":["something"],"removed":["old"],"failed":%s}`, failed)
	case r.URL.Path == "/api/v1/projects/shop/services":
		if s.applied {
			_, _ = io.WriteString(w, s.after)
		} else {
			_, _ = io.WriteString(w, s.before)
		}
	case r.Method == http.MethodDelete:
		s.deleted = append(s.deleted, rest)
		w.WriteHeader(http.StatusNoContent)
	case strings.HasPrefix(sub, "builds/") && s.builds[name] != "":
		_, _ = io.WriteString(w, s.builds[name])
	case sub == "deploys" && s.deploys[name] != "":
		_, _ = io.WriteString(w, s.deploys[name])
	default:
		http.Error(w, `{"error":"unexpected `+r.URL.Path+`"}`, http.StatusBadRequest)
	}
}

func TestUpWaitsForWhatItStarted(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"slipway.toml": "project = \"shop\"\n[services.web]\nimage = \"nginx\"\n"})
	file := filepath.Join(dir, "slipway.toml")
	service := func(name string, build int, status string, deploy int) string {
		return fmt.Sprintf(`{"project":"shop","environment":"production","name":%q,"node_id":"n1","build":{"number":%d,"status":%q},
			"deploy":{"number":%d,"status":"pending"}}`, name, build, status, deploy)
	}
	// db did not change, although its last deploy failed; site is deployed
	// and web built.
	fresh := func() *stackServer {
		return &stackServer{
			before: `{"services":[` + service("db", 0, "", 3) + `,` + service("web", 1, "failed", 1) + `]}`,
			after:  `{"services":[` + service("db", 0, "", 3) + `,` + service("site", 0, "", 1) + `,` + service("web", 2, "queued", 1) + `]}`,
			builds: map[string]string{"web": `{"number":2,"status":"succeeded","deploy":2}`},
			deploys: map[string]string{
				"site": `{"deploys":[{"number":1,"status":"succeeded"}]}`,
				"web":  `{"deploys":[{"number":2,"status":"succeeded"}]}`,
			},
		}
	}
	for _, tc := range []struct {
		name    string
		change  func(*stackServer)
		args    []string
		code    int
		want    []string
		deleted bool
	}{
		{name: "all well", want: []string{"shop/web build #2 succeeded.", "shop/web deploy #2 succeeded.", "shop/site deploy #1 succeeded.", "Removed old."}, deleted: true},
		{name: "a build fails", change: func(s *stackServer) { s.builds["web"] = `{"number":2,"status":"failed","message":"exit 1"}` },
			code: 1, want: []string{"shop/site deploy #1 succeeded.", "nothing was removed", "slip: web: build failed"}},
		{name: "a deploy fails", change: func(s *stackServer) { s.deploys["site"] = `{"deploys":[{"number":1,"status":"failed"}]}` },
			code: 1, want: []string{"shop/web deploy #2 succeeded.", "slip: site: deploy failed"}},
		{name: "a build that cannot be deployed", change: func(s *stackServer) {
			s.builds["web"] = `{"number":2,"status":"succeeded","message":"not deployed: no server can run it"}`
		}, code: 1, want: []string{"It was not deployed: no server can run it", "slip: web: the build was not deployed"}},
		{name: "a newer build takes over", change: func(s *stackServer) {
			s.builds["web"] = `{"number":2,"status":"succeeded","message":"not deployed: build #3 is newer"}`
		}, deleted: true},
		{name: "a service is refused", change: func(s *stackServer) { s.failed = `[{"service":"db","reason":"no"}]` },
			code: 1, want: []string{"shop/web deploy #2 succeeded.", "slip: db: not deployed"}},
		{name: "a service is refused, detached", args: []string{"--detach"}, change: func(s *stackServer) { s.failed = `[{"service":"db","reason":"no"}]` },
			code: 1, want: []string{"slip: db: not deployed"}},
		{name: "detached", args: []string{"--detach"}, change: func(s *stackServer) { s.builds, s.deploys = nil, nil }, deleted: true},
		// The job that runs slip up may be part of that CI.
		{name: "a build that waits for CI", change: func(s *stackServer) {
			s.after = strings.Replace(s.after, `"queued"`, `"waiting"`, 1)
			s.builds = nil
		}, want: []string{"shop/web is built once its commit's CI passes"}, deleted: true},
		{name: "no server yet", change: func(s *stackServer) {
			s.after = strings.Replace(s.after, `"site","node_id":"n1"`, `"site","node_id":""`, 1)
			s.deploys["site"] = ""
		}, want: []string{"shop/site starts when a server can run it"}, deleted: true},
		{name: "not in time", args: []string{"--wait", "1ms"}, change: func(s *stackServer) { s.builds["web"] = `{"number":2,"status":"running"}` },
			code: 1, want: []string{"shop/web build #2 is still running", "slip: web: gave up waiting"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := fresh()
			if tc.change != nil {
				tc.change(s)
			}
			srv := httptest.NewServer(s)
			defer srv.Close()
			out, code := runCLI(t, srv, append([]string{"up", "-f", file, "--prune", "--yes"}, tc.args...)...)
			if code != tc.code || slices.Equal(s.deleted, []string{"old"}) != tc.deleted {
				t.Errorf("exit %d, deleted %v:\n%s", code, s.deleted, out)
			}
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Errorf("output lacks %q:\n%s", want, out)
				}
			}
			if strings.Contains(out, "db deploy") {
				t.Errorf("followed a service that did not change:\n%s", out)
			}
		})
	}

	s := fresh()
	s.failed = `[{"service":"db","reason":"no"}]`
	srv := httptest.NewServer(s)
	defer srv.Close()
	if out, code := runCLI(t, srv, "compose", "apply", "--project", "shop", "app"); code != 1 || !strings.Contains(out, "slip: db: not deployed") {
		t.Errorf("compose apply: %d %s", code, out)
	}
}

func TestWaitingThatEndsEarly(t *testing.T) {
	f := &fakeSlipd{steps: [][]map[string]any{{d(3, "pending", nil), d(1, "succeeded", nil)}}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	out, code := runCLI(t, srv, "rollback", "--wait", "1ms", "web")
	if code != 1 || !strings.Contains(out, "deploy #3 is still pending") || !strings.Contains(out, "gave up waiting") {
		t.Errorf("rollback that takes long: %d %s", code, out)
	}
}

func TestPollingOutlivesARestart(t *testing.T) {
	f := &fakeSlipd{steps: [][]map[string]any{
		{d(2, "pending", nil), d(1, "succeeded", nil)},
		{d(2, "succeeded", nil), d(1, "succeeded", nil)},
	}}
	polls := 0
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/deploys") {
			switch polls++; polls {
			case 2:
				http.Error(w, "bad gateway", http.StatusBadGateway)
				return
			case 3:
				srv.CloseClientConnections()
				return
			}
		}
		f.ServeHTTP(w, r)
	}))
	defer srv.Close()
	out, code := runCLI(t, srv, "run", "--name", "web", "--image", "app:2")
	if code != 0 || strings.Count(out, "Lost touch with slipd") != 1 || !strings.Contains(out, "deploy #2 succeeded.") {
		t.Errorf("run across a restart: %d %s", code, out)
	}

	// What slipd refuses is not asked again.
	refused := 0
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/deploys") {
			refused++
			http.Error(w, `{"error":"no such service"}`, http.StatusNotFound)
			return
		}
		f.ServeHTTP(w, r)
	}))
	defer srv2.Close()
	if out, code := runCLI(t, srv2, "run", "--name", "web", "--image", "app:2"); code != 1 || refused != 1 {
		t.Errorf("a refusal: %d, asked %d times: %s", code, refused, out)
	}
}

func TestServerURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://dash.example.com/":  "https://dash.example.com",
		"http://dash.example.com":    "http://dash.example.com",
		"dash.example.com":           "https://dash.example.com",
		"dash.example.com:8443":      "https://dash.example.com:8443",
		"203.0.113.9":                "https://203.0.113.9",
		"localhost:7070":             "http://localhost:7070",
		"127.0.0.1:7070":             "http://127.0.0.1:7070",
		"[::1]:7070":                 "http://[::1]:7070",
		"https://example.com/panel/": "https://example.com/panel",
	} {
		if got, err := serverURL(in); err != nil || got != want {
			t.Errorf("serverURL(%q) = %q %v, want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"ftp://example.com", "https://", "http:// x"} {
		if got, err := serverURL(in); err == nil {
			t.Errorf("serverURL(%q) = %q", in, got)
		}
	}
	for in, want := range map[string]bool{
		"http://dash.example.com":  true,
		"http://203.0.113.9:7070":  true,
		"http://[2001:db8::1]":     true,
		"https://dash.example.com": false,
		"http://localhost:7070":    false,
		"http://127.0.0.1:7070":    false,
		"http://10.1.2.3:7070":     false,
		"http://192.168.1.4":       false,
		"http://100.100.1.1":       false,
		"http://[fd00::1]":         false,
		"http://slipd:7070":        false,
		"http://nas.local":         false,
	} {
		if got := readableOnTheWay(in); got != want {
			t.Errorf("readableOnTheWay(%q) = %v", in, got)
		}
	}
}

func TestOlderServer(t *testing.T) {
	defer func(v string) { version.Version = v }(version.Version)
	version.Version = "v0.6.0"
	server := "v0.5.0"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/version" && server != "" {
			fmt.Fprintf(w, `{"version":%q}`, server)
			return
		}
		if r.URL.Path == "/api/v1/version" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"no such API route"}`)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid request body: json: unknown field \"shiny\""}`)
	}))
	defer srv.Close()
	hint := "slip is v0.6.0 and the server runs v0.5.0"
	if out, code := runCLI(t, srv, "run", "--name", "web", "--image", "app:2"); code != 1 || !strings.Contains(out, hint) || !strings.Contains(out, "slip upgrade latest") {
		t.Errorf("older server: %d %s", code, out)
	}
	for _, server = range []string{"v0.6.0", "v0.7.0", "dev", ""} {
		if out, code := runCLI(t, srv, "run", "--name", "web", "--image", "app:2"); code != 1 || strings.Contains(out, "This slip is") {
			t.Errorf("server %q: %d %s", server, code, out)
		}
	}
}
