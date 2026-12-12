package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const testSHA = "0123456789abcdef0123456789abcdef01234567"

// buildSlipd serves a service built from git whose build moves through the
// given states, one per request for the build, then a deploy that succeeds.
type buildSlipd struct {
	mu      sync.Mutex
	builds  []map[string]any
	put     map[string]any
	posted  string
	builder string
	method  string
	viaApp  bool
}

func (f *buildSlipd) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodPut && r.URL.Path == "/api/v1/projects/default/services/web":
		_ = json.NewDecoder(r.Body).Decode(&f.put)
		_, _ = io.WriteString(w, `{"project":"default","name":"web","node_id":"node-1","domains":[],
			"git":{"repository":"https://github.com/acme/web.git","branch":"main"},
			"deploy":{"number":0},"build":{"number":1,"status":"queued","commit":"`+testSHA+`"}}`)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/projects/default/services/web/builds":
		body, _ := io.ReadAll(r.Body)
		f.posted = string(body)
		_, _ = io.WriteString(w, `{"number":1,"status":"queued","commit":"`+testSHA+`","source":{"branch":"main"}}`)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/default/services/web/builds/1":
		b := f.builds[0]
		if len(f.builds) > 1 {
			f.builds = f.builds[1:]
		}
		_ = json.NewEncoder(w).Encode(b)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/default/services/web/builds":
		_, _ = io.WriteString(w, `{"builds":[
			{"number":2,"status":"failed","commit":"`+testSHA+`","trigger":"push","message":"failed to solve","created_at":"2026-12-09T10:00:00Z"},
			{"number":1,"status":"succeeded","commit":"`+testSHA+`","trigger":"change","deploy":1,"title":"First",
			 "created_at":"2026-12-09T09:00:00Z","started_at":"2026-12-09T09:00:00Z","finished_at":"2026-12-09T09:01:30Z"}]}`)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/default/services/web/deploys":
		_ = json.NewEncoder(w).Encode(map[string]any{"deploys": []map[string]any{d(1, "succeeded", nil)}})
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/default/services/web/webhook":
		_, _ = io.WriteString(w, `{"url":"https://slip.example.com/hooks/github/abc","path":"/hooks/github/abc","secret":"s3cret",
			"content_type":"application/json","repository":"https://github.com/acme/web.git","branch":"main","token_set":false,
			"via_app":`+strconv.FormatBool(f.viaApp)+`}`)
	case r.URL.Path == "/api/v1/nodes/node-1/builder":
		body, _ := io.ReadAll(r.Body)
		f.method, f.builder = r.Method, string(body)
		_, _ = io.WriteString(w, `{"id":"node-1"}`)
	default:
		http.Error(w, `{"error":"unexpected"}`, http.StatusBadRequest)
	}
}

func build(status string, log string, size int, extra map[string]any) map[string]any {
	m := map[string]any{"number": 1, "status": status, "commit": testSHA, "log": log, "log_size": size}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func TestRunFromGitFollowsTheBuildAndDeploy(t *testing.T) {
	f := &buildSlipd{builds: []map[string]any{
		build("queued", "", 0, nil),
		build("running", "#1 load\n", 8, nil),
		build("running", "#1 load\n#2 RUN make\n", 20, nil),
		build("succeeded", "#2 RUN make\n#3 DONE\n", 28, map[string]any{"deploy": 1}),
	}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	stdin = strings.NewReader("ghp_secret\n")
	out, code := runCLI(t, srv, "run", "--name", "web", "--git", "https://github.com/acme/web", "--context", "site", "--git-token-stdin")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	git := f.put["git"].(map[string]any)
	if git["repository"] != "https://github.com/acme/web" || git["context"] != "site" || f.put["git_token"] != "ghp_secret" || f.put["image"] != "" {
		t.Fatalf("body %v", f.put)
	}
	for _, want := range []string{
		"default/web build #1 of 0123456789ab (main) queued on node-1.",
		"Waiting for the builder...",
		"#1 load\n#2 RUN make\n#3 DONE\n",
		"default/web build #1 succeeded.",
		"default/web deploy #1 succeeded.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Count(out, "#1 load") != 1 {
		t.Errorf("log printed twice:\n%s", out)
	}
}

func TestBuildFailureAndLogGap(t *testing.T) {
	f := &buildSlipd{builds: []map[string]any{
		build("running", "abc\n", 4, nil),
		// The API keeps only the end of a long log.
		build("failed", "tail\n", 1000, map[string]any{"message": "failed to solve: exit code 2"}),
	}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	out, code := runCLI(t, srv, "deploy", "--commit", testSHA, "web")
	if code != 1 || f.posted != `{"commit":"`+testSHA+`"}` {
		t.Fatalf("exit %d, posted %q: %s", code, f.posted, out)
	}
	for _, want := range []string{"abc\n[... 991 bytes of log not kept ...]\ntail\n", "build #1 failed: failed to solve: exit code 2", "Nothing was deployed"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestDeployDetachAndHistory(t *testing.T) {
	f := &buildSlipd{builds: []map[string]any{build("succeeded", "done\n", 5, nil)}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	out, code := runCLI(t, srv, "deploy", "--detach", "web")
	if code != 0 || f.posted != "" || !strings.Contains(out, "build #1 of 0123456789ab (main) queued.") || !strings.Contains(out, "Follow it with") {
		t.Fatalf("exit %d, posted %q: %s", code, f.posted, out)
	}
	out, _ = runCLI(t, srv, "builds", "web")
	if !strings.Contains(out, "#2     failed     0123456789ab  push") || !strings.Contains(out, "1m30s  deploy #1: First") {
		t.Fatalf("history:\n%s", out)
	}
	out, _ = runCLI(t, srv, "builds", "--log", "1", "web")
	if out != "done\n" {
		t.Fatalf("log: %q", out)
	}
}

func TestRunGitFlagChecks(t *testing.T) {
	srv := httptest.NewServer(&buildSlipd{})
	defer srv.Close()
	for _, args := range [][]string{
		{"run", "--name", "web", "--image", "nginx", "--git", "https://github.com/a/b"},
		{"run", "--name", "web"},
		{"run", "--name", "web", "--image", "nginx", "--branch", "dev"},
	} {
		if out, code := runCLI(t, srv, args...); code == 0 {
			t.Errorf("%v succeeded: %s", args, out)
		}
	}
	stdin = strings.NewReader("")
	if out, code := runCLI(t, srv, "run", "--name", "web", "--git", "https://github.com/a/b", "--git-token-stdin"); code == 0 || !strings.Contains(out, "one token") {
		t.Errorf("empty token: %d %s", code, out)
	}
}

func TestWebhookAndBuilderCommands(t *testing.T) {
	f := &buildSlipd{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	out, code := runCLI(t, srv, "webhook", "web")
	for _, want := range []string{"https://github.com/acme/web/settings/hooks/new", "Payload URL:   https://slip.example.com/hooks/github/abc",
		"Secret:        s3cret", "Each push then builds", "--git-token-stdin"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("webhook output lacks %q:\n%s", want, out)
		}
	}

	out, code = runCLI(t, srv, "nodes", "builder", "--cpus", "2", "--memory", "4g", "node-1")
	if code != 0 || f.method != http.MethodPut || f.builder != `{"cpu_millis":2000,"memory_bytes":4294967296}` || !strings.Contains(out, "(2 CPU, 4g)") {
		t.Fatalf("builder: %d %s %q %s", code, f.method, f.builder, out)
	}
	out, code = runCLI(t, srv, "nodes", "builder", "node-1")
	if code != 0 || f.builder != `{}` || !strings.Contains(out, "half the cores, half the memory") {
		t.Fatalf("defaults: %q %s", f.builder, out)
	}
	f.viaApp = true
	if out, code = runCLI(t, srv, "webhook", "web"); code != 0 || !strings.Contains(out, "without a webhook") || strings.Contains(out, "s3cret") {
		t.Fatalf("webhook with the GitHub App: %s", out)
	}
	if out, code = runCLI(t, srv, "nodes", "builder", "--off", "node-1"); code != 0 || f.method != http.MethodDelete {
		t.Fatalf("off: %d %s %s", code, f.method, out)
	}
	if _, code = runCLI(t, srv, "nodes", "builder", "--off", "--cpus", "1", "node-1"); code == 0 {
		t.Fatal("--off with limits succeeded")
	}
}

func TestServiceStateForGitServices(t *testing.T) {
	git := &gitSource{Repository: "https://github.com/a/b.git", Branch: "main"}
	running := &struct {
		State       string `json:"state"`
		ContainerID string `json:"container_id"`
		Message     string `json:"message"`
		Current     bool   `json:"current"`
	}{State: "running", Current: true}
	cases := []struct {
		svc  serviceView
		want string
	}{
		{serviceView{NodeID: "n", Git: git, Build: buildSummary{Number: 1, Status: "running"}}, "building #1"},
		{serviceView{NodeID: "n", Git: git, Build: buildSummary{Number: 1, Status: "failed", Message: "x"}}, "build #1 failed"},
		{serviceView{NodeID: "n", Git: git, Build: buildSummary{Number: 2, Status: "queued"}, Status: running}, "running, building #2"},
		{serviceView{NodeID: "n", Git: git}, "no image"},
	}
	for _, c := range cases {
		if c.svc.Status != nil {
			c.svc.Spec.Image = "slipway.local/default-web:b1-x"
		}
		if got, _, _ := serviceState(c.svc); got != c.want {
			t.Errorf("%+v: %q, want %q", c.svc.Build, got, c.want)
		}
	}
}

func TestNodesPrune(t *testing.T) {
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.Method + " " + r.URL.Path
		switch r.URL.Path {
		case "/api/v1/nodes/node-1/prune":
			_, _ = io.WriteString(w, `{"images_removed":4,"bytes_freed":3221225472,"error":"delete x:1: busy"}`)
		case "/api/v1/nodes/node-2/prune":
			_, _ = io.WriteString(w, `{"images_removed":0,"bytes_freed":0}`)
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":"the server is not connected"}`)
		}
	}))
	defer srv.Close()
	out, code := runCLI(t, srv, "nodes", "prune", "node-1")
	if code != 0 || path != "POST /api/v1/nodes/node-1/prune" || !strings.Contains(out, "Deleted 4 old images on node-1, freeing 3.0 GiB.") ||
		!strings.Contains(out, "Some could not be deleted: delete x:1: busy") {
		t.Fatalf("prune: %d %s %s", code, path, out)
	}
	if out, code = runCLI(t, srv, "nodes", "prune", "node-2"); code != 0 || !strings.Contains(out, "node-2 had no old images to delete.") {
		t.Fatalf("nothing to delete: %d %s", code, out)
	}
	if out, code = runCLI(t, srv, "nodes", "prune", "node-3"); code == 0 || !strings.Contains(out, "not connected") {
		t.Fatalf("offline: %d %s", code, out)
	}
}
