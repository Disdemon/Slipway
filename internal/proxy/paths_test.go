package proxy

import (
	"strings"
	"testing"
)

func TestPathsGoToTheirOwnApps(t *testing.T) {
	h := handled(t, Route{Domain: "shop.example.com", Upstream: "web:3000", Protected: true, Users: []User{{"ada", "$2a$10$hash"}},
		Headers:   []Header{{"set", "X-Test", "1"}},
		Redirects: []Redirect{{From: "/old", To: "/new", Status: 302}},
		Paths: []Path{
			{Path: "/api/live", To: Route{Upstream: "live:9000"}},
			{Path: "/api", Strip: true, To: Route{Upstream: "api:8080", Maintenance: &Maintenance{Title: "API is down", Allow: []string{"203.0.113.7"}}}},
			{Path: "/gone"},
		}})
	// The domain's rules come first, then its paths in order, then its app.
	if got := kinds(h); got != "headers subroute authentication subroute subroute subroute reverse_proxy" {
		t.Fatalf("handlers: %s", got)
	}
	live, api, gone := asJSON(t, h[3]), asJSON(t, h[4]), asJSON(t, h[5])
	if !strings.Contains(live, `"path":["/api/live","/api/live/*"]`) || !strings.Contains(live, `"dial":"live:9000"`) || strings.Contains(live, "strip_path_prefix") {
		t.Errorf("live: %s", live)
	}
	// Its page comes before its app, and neither asks for the password again.
	if !strings.Contains(api, `"strip_path_prefix":"/api"`) || !strings.Contains(api, "API is down") || !strings.Contains(api, `"dial":"api:8080"`) ||
		strings.Contains(api, "authentication") {
		t.Errorf("api: %s", api)
	}
	// The password is for the proxy, whichever app answers.
	for name, s := range map[string]string{"live": live, "api": api, "web": asJSON(t, h[6])} {
		if !strings.Contains(s, `"delete":["Authorization"]`) {
			t.Errorf("%s sees the password: %s", name, s)
		}
	}
	if !strings.Contains(gone, `"status_code":503`) {
		t.Errorf("a path that leads nowhere: %s", gone)
	}
}

func TestUnder(t *testing.T) {
	for path, want := range map[string]bool{"/api": true, "/API/users": true, "/api/": true, "/apix": false, "/": false, "/v1/api": false} {
		if Under("/api", path) != want {
			t.Errorf("%s under /api: %v", path, !want)
		}
	}
}
