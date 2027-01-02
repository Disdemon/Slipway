package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGitHubCommand(t *testing.T) {
	connected := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/github":
			if !connected {
				_, _ = io.WriteString(w, `{"connected":false,"installations":[],"blocked":"GitHub needs to reach DokForge: start dokd with --public-url"}`)
				return
			}
			_, _ = io.WriteString(w, `{"connected":true,"app":{"name":"DokForge prod","html_url":"https://github.com/apps/dokforge-prod","owner":"acme"},
				"installations":[{"account":"acme","repository_selection":"selected"}],
				"install_url":"https://github.com/apps/dokforge-prod/installations/new","webhook_url":"https://dok.example.com/hooks/github-app"}`)
		case "/api/v1/github/repositories":
			_, _ = io.WriteString(w, `[{"full_name":"acme/shop","url":"https://github.com/acme/shop.git","default_branch":"main","private":true}]`)
		default:
			http.Error(w, `{"error":"unexpected"}`, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	out, code := runCLI(t, srv, "github")
	if code != 0 || !strings.Contains(out, "not connected") || !strings.Contains(out, "--public-url") || !strings.Contains(out, srv.URL+"/settings") {
		t.Fatalf("not connected: %d\n%s", code, out)
	}
	connected = true
	out, code = runCLI(t, srv, "github")
	for _, want := range []string{"DokForge prod (https://github.com/apps/dokforge-prod), owned by acme", "acme (selected repositories)", "/installations/new"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("github output lacks %q:\n%s", want, out)
		}
	}
	out, code = runCLI(t, srv, "github", "repos")
	if code != 0 || !strings.Contains(out, "acme/shop") || !strings.Contains(out, "private") {
		t.Fatalf("repos: %d\n%s", code, out)
	}
}
