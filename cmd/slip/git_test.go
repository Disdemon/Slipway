package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGitCommand(t *testing.T) {
	var added map[string]string
	deleted := ""
	conns := `[{"id":"git_1","provider":"gitlab","base_url":"https://git.example.com","account":"bot"},
		{"id":"git_2","provider":"bitbucket","base_url":"https://bitbucket.org","workspace":"acme","account":"acme"}]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/git/connections":
			_, _ = io.WriteString(w, conns)
		case "POST /api/v1/git/connections":
			_ = json.NewDecoder(r.Body).Decode(&added)
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"git_3","provider":"gitea","base_url":"https://codeberg.org","account":"me","hook_url":"https://slip/hooks/git/connections/git_3"}`)
		case "GET /api/v1/git/connections/git_2/repositories":
			_, _ = io.WriteString(w, `[{"full_name":"acme/web","url":"https://bitbucket.org/acme/web.git","default_branch":"main","private":true}]`)
		case "DELETE /api/v1/git/connections/git_1":
			deleted = "git_1"
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, `{"error":"unexpected"}`, http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	out, code := runCLI(t, srv, "git")
	if code != 0 || !strings.Contains(out, "https://bitbucket.org/acme") || !strings.Contains(out, "git_1") {
		t.Fatalf("list: %d\n%s", code, out)
	}
	stdin = strings.NewReader("tok-123\n")
	out, code = runCLI(t, srv, "git", "connect", "gitea", "--url", "https://codeberg.org", "--token-stdin")
	if code != 0 || !strings.Contains(out, "Connected https://codeberg.org as me") || added["token"] != "tok-123" || added["provider"] != "gitea" {
		t.Fatalf("connect: %d %v\n%s", code, added, out)
	}
	if out, code := runCLI(t, srv, "git", "connect", "gitlab"); code == 0 || !strings.Contains(out, "--token-stdin") {
		t.Fatalf("no token: %d\n%s", code, out)
	}
	out, code = runCLI(t, srv, "git", "repos", "acme")
	if code != 0 || !strings.Contains(out, "acme/web") || !strings.Contains(out, "private") {
		t.Fatalf("repos: %d\n%s", code, out)
	}
	out, code = runCLI(t, srv, "git", "disconnect", "git.example.com")
	if code != 0 || deleted != "git_1" || !strings.Contains(out, "Disconnected https://git.example.com") {
		t.Fatalf("disconnect: %d\n%s", code, out)
	}
	if out, code := runCLI(t, srv, "git", "disconnect", "nowhere"); code == 0 || !strings.Contains(out, "no git connection") {
		t.Fatalf("unknown: %d\n%s", code, out)
	}
}
