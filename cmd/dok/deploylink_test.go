package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDeployLink(t *testing.T) {
	made := 0
	var redeployed string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/projects/default/services/web/deploy-link":
			if made == 0 {
				fmt.Fprint(w, "{}")
				return
			}
			fmt.Fprintf(w, `{"path": "/hooks/deploy/id/s%d"}`, made)
		case "POST /api/v1/projects/default/services/web/deploy-link":
			made++
			fmt.Fprintf(w, `{"path": "/hooks/deploy/id/s%d"}`, made)
		case "DELETE /api/v1/projects/default/services/web/deploy-link":
			made = 0
			w.WriteHeader(http.StatusNoContent)
		case "POST /api/v1/projects/default/services/web/redeploy":
			raw, _ := io.ReadAll(r.Body)
			redeployed = strings.TrimSpace(string(raw))
			fmt.Fprint(w, `{"name": "web", "project": "default", "deploy": {"number": 3, "status": "pending"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	for _, c := range []struct{ args, want string }{
		{"web", "/hooks/deploy/id/s1\""}, // made, as it had none
		{"web", "/hooks/deploy/id/s1\""},
		{"--new web", "/hooks/deploy/id/s2\""},
		{"--delete web", "no deploy link any more"},
	} {
		out, code := runCLI(t, srv, append([]string{"deploy-link"}, strings.Fields(c.args)...)...)
		if code != 0 || !strings.Contains(out, c.want) {
			t.Errorf("%s: %d %s", c.args, code, out)
		}
	}
	if _, code := runCLI(t, srv, "deploy-link", "--new", "--delete", "web"); code == 0 {
		t.Error("both --new and --delete")
	}
	if _, code := runCLI(t, srv, "redeploy", "--detach", "--newest", "web"); code != 0 || redeployed != `{"newest":true}` {
		t.Errorf("newest: %d %s", code, redeployed)
	}
}
