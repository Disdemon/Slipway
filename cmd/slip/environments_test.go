package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// envSlipd fakes the environment and variable routes of slipd.
type envSlipd struct {
	mu      sync.Mutex
	paths   []string
	created map[string]string
	body    map[string]json.RawMessage
}

func (f *envSlipd) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.paths = append(f.paths, r.Method+" "+r.URL.RequestURI())
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects":
		fmt.Fprint(w, `{"projects":[{"name":"shop","created_at":"2026-12-09T10:00:00Z","environments":[
			{"name":"production","created_at":"2026-12-09T10:00:00Z"},
			{"name":"staging","created_at":"2026-12-09T11:00:00Z"},
			{"name":"pr-12","created_at":"2026-12-09T12:00:00Z","preview":{"project":"shop","environment":"pr-12","repository":"acme/shop","pr":12,"expires_at":"2026-12-12T12:00:00Z"}}]}]}`)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/shop/services":
		fmt.Fprint(w, `{"services":[{"project":"shop","environment":"production","name":"web"},
			{"project":"shop","environment":"production","name":"db"},{"project":"shop","environment":"staging","name":"db"}]}`)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/projects/shop/environments":
		_ = json.NewDecoder(r.Body).Decode(&f.created)
		fmt.Fprint(w, `{"environment":{"name":"staging"},"services":[{"name":"web"},{"name":"db"}],"building":["web"],
			"notes":["db's secrets (PASSWORD) are not copied; set them with slip env set --secret"]}`)
	case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/projects/shop/environments/staging":
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/shop/services/db":
		fmt.Fprint(w, `{"project":"shop","environment":"staging","name":"db","node_id":"n1","spec":{"name":"db","image":"postgres:17",
			"env":{"POSTGRES_USER":"app"}},"secret_keys":["POSTGRES_PASSWORD"],"deploy":{"number":3,"status":"succeeded"}}`)
	case r.Method == http.MethodPut && r.URL.Path == "/api/v1/projects/shop/services/db/env":
		f.body = map[string]json.RawMessage{}
		_ = json.NewDecoder(r.Body).Decode(&f.body)
		fmt.Fprint(w, `{"project":"shop","environment":"staging","name":"db","node_id":"n1","spec":{"name":"db","image":"postgres:17"},
			"deploy":{"number":4,"status":"pending"}}`)
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/shop/shared":
		fmt.Fprint(w, `{"env":{"REGION":"eu"},"secret_keys":["KEY"],"used_by":{}}`)
	case r.Method == http.MethodPut && r.URL.Path == "/api/v1/projects/shop/shared":
		f.body = map[string]json.RawMessage{}
		_ = json.NewDecoder(r.Body).Decode(&f.body)
		fmt.Fprint(w, `{"env":{},"secret_keys":[],"used_by":{"KEY":["web"]}}`)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/projects/shop/services/db/duplicate":
		f.body = map[string]json.RawMessage{}
		_ = json.NewDecoder(r.Body).Decode(&f.body)
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{"project":"shop","environment":"staging","name":"db2","node_id":"n1","spec":{"name":"db2","image":"postgres:17"},
			"deploy":{"number":1,"status":"pending"},"notes":["db2 starts with empty volumes"]}`)
	default:
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `{"error":"unexpected %s %s"}`, r.Method, r.URL.Path)
	}
}

func (f *envSlipd) last() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.paths[len(f.paths)-1]
}

func TestEnvironmentsCommands(t *testing.T) {
	f := &envSlipd{}
	srv := httptest.NewServer(f)
	defer srv.Close()

	out, code := runCLI(t, srv, "environments", "--project", "shop")
	if code != 0 || !strings.Contains(out, "production   2") || !strings.Contains(out, "staging      1") ||
		!strings.Contains(out, "preview of acme/shop#12") {
		t.Fatalf("list: %d %s", code, out)
	}
	out, code = runCLI(t, srv, "environments", "create", "--project", "shop", "--from", "production", "staging")
	if code != 0 || f.created["name"] != "staging" || f.created["from"] != "production" ||
		!strings.Contains(out, "with 2 service(s)") || !strings.Contains(out, "Building web") || !strings.Contains(out, "Note: db's secrets") {
		t.Fatalf("create: %d %s %v", code, out, f.created)
	}
	if out, code := runCLI(t, srv, "envs", "rm", "--project", "shop", "staging"); code != 0 || !strings.Contains(out, "shop/staging removed") {
		t.Fatalf("rm: %d %s", code, out)
	}
	if _, code := runCLI(t, srv, "environments", "bogus"); code != 1 {
		t.Fatalf("unknown subcommand: %d", code)
	}
}

func TestEnvSecrets(t *testing.T) {
	f := &envSlipd{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	scope := []string{"--project", "shop", "--environment", "staging"}
	cmd := func(args ...string) (string, int) {
		t.Helper()
		return runCLI(t, srv, append(append([]string{"env", args[0]}, scope...), args[1:]...)...)
	}

	// Listing shows secrets by name only.
	out, code := runCLI(t, srv, append(append([]string{"env"}, scope...), "db")...)
	if code != 0 || !strings.Contains(out, "POSTGRES_USER=app") || !strings.Contains(out, "POSTGRES_PASSWORD=******** (secret)") {
		t.Fatalf("env: %d %s", code, out)
	}
	if f.last() != "GET /api/v1/projects/shop/services/db?environment=staging" {
		t.Fatalf("asked %s", f.last())
	}

	if out, code := cmd("set", "--secret", "--detach", "db", "POSTGRES_PASSWORD=n3w"); code != 0 ||
		string(f.body["secrets"]) != `{"POSTGRES_PASSWORD":"n3w"}` || f.body["env"] != nil {
		t.Fatalf("set a secret: %d %s %s", code, out, f.body)
	}
	if !strings.Contains(f.last(), "/env?environment=staging") {
		t.Fatalf("set at %s", f.last())
	}
	// One key without a value reads it from standard input.
	stdin = strings.NewReader("from stdin\n")
	if out, code := cmd("set", "--secret", "--detach", "db", "API_KEY"); code != 0 || string(f.body["secrets"]) != `{"API_KEY":"from stdin"}` {
		t.Fatalf("a secret from stdin: %d %s %s", code, out, f.body)
	}
	// A plain variable becomes a secret in the same change.
	if out, code := cmd("set", "--secret", "--detach", "db", "POSTGRES_USER=admin"); code != 0 ||
		string(f.body["secrets"]) != `{"POSTGRES_USER":"admin"}` || string(f.body["env"]) != `{}` ||
		!strings.Contains(out, "POSTGRES_USER was a plain variable; it is now a secret") {
		t.Fatalf("move a variable to a secret: %d %s %s", code, out, f.body)
	}
	if out, code := cmd("set", "db", "POSTGRES_PASSWORD=plain"); code != 1 || !strings.Contains(out, "is a secret") {
		t.Fatalf("a plain variable over a secret: %d %s", code, out)
	}
	if out, code := cmd("unset", "--detach", "db", "POSTGRES_PASSWORD"); code != 0 ||
		string(f.body["secrets"]) != `{"POSTGRES_PASSWORD":null}` || f.body["env"] != nil {
		t.Fatalf("unset a secret: %d %s %s", code, out, f.body)
	}
	if out, code := cmd("unset", "--detach", "db", "POSTGRES_USER"); code != 0 || string(f.body["env"]) != `{}` {
		t.Fatalf("unset a variable: %d %s %s", code, out, f.body)
	}
	if out, code := cmd("unset", "--secret", "db", "X"); code != 1 || !strings.Contains(out, "goes with slip env set") {
		t.Fatalf("--secret with unset: %d %s", code, out)
	}
}

func TestSharedAndDuplicateCommands(t *testing.T) {
	f := &envSlipd{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	flags := []string{"--project", "shop", "--environment", "staging"}
	out, code := runCLI(t, srv, append([]string{"env"}, append(flags, "shared")...)...)
	if code != 0 || !strings.Contains(out, "REGION=eu") || !strings.Contains(out, "KEY=******** (secret)") {
		t.Fatalf("show: %d %s", code, out)
	}
	out, code = runCLI(t, srv, append([]string{"env", "set"}, append(flags, "shared", "A=1")...)...)
	if code != 0 || string(f.body["env"]) != `{"A":"1","REGION":"eu"}` || !strings.HasSuffix(f.last(), "/shared?environment=staging") || !strings.Contains(out, "deploy now") {
		t.Fatalf("set: %d %s %s %s", code, out, f.body["env"], f.last())
	}
	if out, code = runCLI(t, srv, append([]string{"env", "unset"}, append(flags, "shared", "KEY")...)...); code != 0 || string(f.body["secrets"]) != `{"KEY":null}` {
		t.Fatalf("unset: %d %s %s", code, out, f.body["secrets"])
	}
	if out, code = runCLI(t, srv, append([]string{"env", "set", "--build"}, append(flags, "shared", "A=1")...)...); code == 0 {
		t.Fatalf("a scope: %s", out)
	}
	out, code = runCLI(t, srv, append([]string{"duplicate", "--detach"}, append(flags, "db", "db2")...)...)
	if code != 0 || string(f.body["name"]) != `"db2"` || !strings.Contains(out, "empty volumes") {
		t.Fatalf("duplicate: %d %s", code, out)
	}
}
