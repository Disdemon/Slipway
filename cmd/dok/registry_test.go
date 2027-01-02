package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRegistryCommand(t *testing.T) {
	var saved map[string]any
	deleted := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/registries":
			_, _ = io.WriteString(w, `{"logins":[{"id":"reg_1","address":"ghcr.io/acme","username":"bot","services":2}],"old_servers":["web-2"]}`)
		case "POST /api/v1/registries":
			_ = json.NewDecoder(r.Body).Decode(&saved)
			_, _ = io.WriteString(w, `{"id":"reg_2","address":"europe-docker.pkg.dev","username":"_json_key"}`)
		case "DELETE /api/v1/registries/reg_1":
			deleted = true
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, `{"error":"unexpected"}`, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	out, code := runCLI(t, srv, "registry")
	if code != 0 || !strings.Contains(out, "ghcr.io/acme") || !strings.Contains(out, "web-2") {
		t.Fatalf("list: %d\n%s", code, out)
	}
	stdin = strings.NewReader("{\n  \"private_key\": \"x y\"\n}\n")
	out, code = runCLI(t, srv, "registry", "login", "europe-docker.pkg.dev", "--username", "_json_key", "--password-stdin")
	if code != 0 || !strings.Contains(out, "Signed in to europe-docker.pkg.dev as _json_key") || saved["password"] != "{\n  \"private_key\": \"x y\"\n}" {
		t.Fatalf("login: %d %v\n%s", code, saved, out)
	}
	if out, code := runCLI(t, srv, "registry", "login", "ghcr.io", "--username", "bot"); code == 0 || !strings.Contains(out, "--password-stdin") {
		t.Fatalf("no password: %d\n%s", code, out)
	}
	if out, code := runCLI(t, srv, "registry", "logout", "https://GHCR.io/acme/"); code != 0 || !deleted || !strings.Contains(out, "2 service(s)") {
		t.Fatalf("logout: %d\n%s", code, out)
	}
	if out, code := runCLI(t, srv, "registry", "logout", "quay.io"); code == 0 || !strings.Contains(out, "no sign-in") {
		t.Fatalf("unknown: %d\n%s", code, out)
	}
}
