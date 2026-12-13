package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTimelineCLI(t *testing.T) {
	var query string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/v1/projects/shop/timeline" {
			http.NotFound(w, r)
			return
		}
		query = r.URL.RawQuery
		_, _ = io.WriteString(w, `{"events":[
			{"at":"2026-12-13T09:00:00Z","kind":"deploy","environment":"production","service":"web","title":"Deploy #4","status":"failed",
			 "changes":["image 1.27 → 1.28","set variable MODE"],"message":"health check failed","actor":"alice@example.com"},
			{"at":"2026-12-13T08:00:00Z","kind":"alert","environment":"staging","service":"web","title":"shop/web is down","status":"resolved",
			 "until":"2026-12-13T08:12:00Z","changes":["service_down"],"message":"its container exited"}],"next":"2026-12-13T08:00:00Z"}`)
	}))
	defer srv.Close()
	out, code := runCLI(t, srv, "timeline", "--project", "shop", "--service", "web", "--limit", "2")
	if code != 0 || !strings.Contains(out, "✗  web") || !strings.Contains(out, "Deploy #4  by alice@example.com") ||
		!strings.Contains(out, "image 1.27 → 1.28; set variable MODE") || !strings.Contains(out, "health check failed") ||
		!strings.Contains(out, "staging/web") || !strings.Contains(out, "(resolved after 12m0s)") || strings.Contains(out, "service_down") ||
		!strings.Contains(out, "Older events") {
		t.Fatalf("timeline: %d\n%s", code, out)
	}
	if !strings.Contains(query, "service=web") || !strings.Contains(query, "limit=2") {
		t.Fatalf("query %s", query)
	}
	if out, code = runCLI(t, srv, "timeline", "--project", "shop", "--since", "24h"); code != 0 || !strings.Contains(query, "since=") || strings.Contains(out, "Older events") {
		t.Fatalf("since: %d %s %s", code, query, out)
	}
}
