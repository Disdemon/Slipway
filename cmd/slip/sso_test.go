package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestSSOCLI(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	requireSSO := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls = append(calls, strings.TrimSpace(r.Method+" "+r.URL.Path+" "+string(body)))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/sso":
			_, _ = io.WriteString(w, `{"providers":[{"id":"github","name":"GitHub","client_id":"Iv1","join_domains":[],"join_orgs":["acme"],
				"join_role":"developer","join_projects":["shop"],"callback_url":"https://slip.example.com/api/v1/auth/sso/github/callback"}],"require_sso":true}`)
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/sso/oidc":
			_, _ = io.WriteString(w, `{"id":"oidc","name":"Authentik","callback_url":"https://slip.example.com/api/v1/auth/sso/oidc/callback"}`)
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/sso/github":
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/api/v1/team":
			if r.Method == http.MethodPut {
				var b map[string]bool
				_ = json.Unmarshal(body, &b)
				requireSSO = b["require_sso"]
			}
			_ = json.NewEncoder(w).Encode(map[string]bool{"require_sso": requireSSO})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"no such route"}`)
		}
	}))
	defer srv.Close()
	t.Setenv("SLIP_TOKEN", "slp_x")
	last := func() string {
		mu.Lock()
		defer mu.Unlock()
		return calls[len(calls)-1]
	}

	out, code := runCLI(t, srv, "sso")
	if code != 0 || !strings.Contains(out, "acme as developer (shop)") || !strings.Contains(out, "/api/v1/auth/sso/github/callback") ||
		!strings.Contains(out, "Everyone but the owner") {
		t.Fatalf("ls: %d %s", code, out)
	}
	stdin = strings.NewReader("s3cret\n")
	out, code = runCLI(t, srv, "sso", "set", "oidc", "--client-id", "slipway", "--client-secret-stdin", "--issuer", "https://auth.example.com/o/slipway",
		"--name", "Authentik", "--join-domains", "example.com, example.org")
	if code != 0 || !strings.Contains(out, "Authentik sign-in is set up") || !strings.Contains(out, "/oidc/callback") {
		t.Fatalf("set: %d %s", code, out)
	}
	var put map[string]any
	if err := json.Unmarshal([]byte(strings.TrimPrefix(last(), "PUT /api/v1/sso/oidc ")), &put); err != nil || put["client_secret"] != "s3cret" ||
		put["issuer"] != "https://auth.example.com/o/slipway" || len(put["join_domains"].([]any)) != 2 {
		t.Fatalf("put %s %v", last(), err)
	}
	if out, code := runCLI(t, srv, "sso", "set", "--client-id", "x"); code == 0 {
		t.Fatalf("set without a provider: %s", out)
	}
	if out, code := runCLI(t, srv, "sso", "rm", "github"); code != 0 || !strings.Contains(out, "Removed github") {
		t.Fatalf("rm: %d %s", code, out)
	}
	if out, code := runCLI(t, srv, "sso", "require", "on"); code != 0 || !strings.Contains(out, "passwords do not work") ||
		last() != `PUT /api/v1/team {"require_sso":true}` {
		t.Fatalf("require: %d %s %s", code, out, last())
	}
}
