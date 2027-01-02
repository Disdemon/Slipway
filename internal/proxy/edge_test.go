package proxy

import (
	"encoding/json"
	"strings"
	"testing"
)

// handled is the handle list Config gives a route, as JSON.
func handled(t *testing.T, r Route) []any {
	t.Helper()
	raw, err := Config([]Route{r}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	return path(t, decode(t, raw), "apps", "http", "servers", "dokforge", "routes", 0, "handle").([]any)
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func kinds(handle []any) string {
	var out []string
	for _, h := range handle {
		out = append(out, h.(map[string]any)["handler"].(string))
	}
	return strings.Join(out, " ")
}

func TestARouteWithoutRulesOnlyProxies(t *testing.T) {
	h := handled(t, Route{Domain: "a.localhost", Upstream: "a:80"})
	if kinds(h) != "reverse_proxy" || strings.Contains(asJSON(t, h), "Authorization") {
		t.Errorf("handle = %s", asJSON(t, h))
	}
}

func TestRulesComeBeforeTheApp(t *testing.T) {
	h := handled(t, Route{
		Domain: "a.localhost", Upstream: "a:80",
		Redirects: []Redirect{{From: "/old", To: "/new", Status: 302}},
		Protected: true, Users: []User{{Name: "ada", Hash: "$2a$10$hash"}},
		Headers: []Header{
			{Action: "set", Name: "X-Set", Value: "{env.HOSTNAME}"},
			{Action: "add", Name: "X-Add", Value: "1"},
			{Action: "remove", Name: "Server"},
		},
	})
	if got := kinds(h); got != "headers subroute authentication reverse_proxy" {
		t.Fatalf("handlers = %s", got)
	}
	response := h[0].(map[string]any)["response"].(map[string]any)
	// A value is taken as it is: no placeholder may read dokd's environment.
	if got := response["set"].(map[string]any)["X-Set"].([]any)[0]; got != `\{env.HOSTNAME\}` {
		t.Errorf("set = %q", got)
	}
	if response["deferred"] != true || asJSON(t, response["delete"]) != `["Server"]` || asJSON(t, response["add"]) != `{"X-Add":["1"]}` {
		t.Errorf("response = %s", asJSON(t, response))
	}
	if auth := asJSON(t, h[2]); !strings.Contains(auth, `"username":"ada"`) || !strings.Contains(auth, `"algorithm":"bcrypt"`) || !strings.Contains(auth, "hash_cache") {
		t.Errorf("auth = %s", auth)
	}
	// The app need not see the proxy's password.
	if got := asJSON(t, h[3].(map[string]any)["headers"]); got != `{"request":{"delete":["Authorization"]}}` {
		t.Errorf("proxy headers = %s", got)
	}
}

func TestAProtectedDomainWithoutAPasswordLetsNobodyIn(t *testing.T) {
	h := handled(t, Route{Domain: "a.localhost", Upstream: "a:80", Protected: true})
	first := h[0].(map[string]any)
	if first["handler"] != "static_response" || first["status_code"] != 401.0 {
		t.Errorf("handle = %s", asJSON(t, h))
	}
}

func TestRedirects(t *testing.T) {
	cases := []struct {
		name     string
		redirect Redirect
		want     []string
	}{
		{"exact path keeps the query", Redirect{From: "/old", To: "/new", Status: 301},
			[]string{`"path":["/old"]`, `"Location":["/new{http.request.uri.prefixed_query}"]`, `"status_code":301`}},
		{"a target with a query keeps its own", Redirect{From: "/old", To: "/new?x=1", Status: 302},
			[]string{`"Location":["/new?x=1"]`}},
		{"the query goes before a fragment", Redirect{From: "/old", To: "/new#top", Status: 307},
			[]string{`"Location":["/new{http.request.uri.prefixed_query}#top"]`}},
		{"everything under a path to one place", Redirect{From: "/blog/*", To: "https://blog.example.com", Status: 308},
			[]string{`"path":["/blog","/blog/*"]`}},
		{"the whole domain, path carried", Redirect{From: "/*", To: "https://www.example.com/*", Status: 301},
			[]string{`"Location":["https://www.example.com{http.request.uri}"]`}},
		{"a prefix, rest carried", Redirect{From: "/blog/*", To: "https://example.com/news/*", Status: 301},
			[]string{`"strip_path_prefix":"/blog"`, `"Location":["https://example.com/news{http.request.uri}"]`,
				`"Location":["https://example.com/news{http.request.uri.prefixed_query}"]`}},
		// /old//evil.com must not turn into //evil.com.
		{"to the root, on the same host", Redirect{From: "/old/*", To: "/*", Status: 301},
			[]string{`"Location":["https://{http.request.hostport}{http.request.uri}"]`,
				`"Location":["https://{http.request.hostport}/{http.request.uri.prefixed_query}"]`}},
		{"braces are taken as they are", Redirect{From: "/x", To: "/{env.HOME}", Status: 301},
			[]string{`/\\{env.HOME\\}`}},
	}
	for _, c := range cases {
		h := handled(t, Route{Domain: "a.localhost", Upstream: "a:80", Redirects: []Redirect{c.redirect}})
		got := asJSON(t, h[0])
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: no %s in %s", c.name, w, got)
			}
		}
	}
}

func TestADomainCanRedirectWithNothingBehindIt(t *testing.T) {
	h := handled(t, Route{Domain: "a.localhost", Redirects: []Redirect{{From: "/old", To: "/new", Status: 301}}})
	if got := kinds(h); got != "subroute static_response" {
		t.Fatalf("handlers = %s", got)
	}
	if h[1].(map[string]any)["status_code"] != 503.0 {
		t.Errorf("handle = %s", asJSON(t, h))
	}
}

func TestMaintenance(t *testing.T) {
	m := &Maintenance{Title: "Back <soon>", Message: "We're {env.HOME} migrating.", RetryAfter: 120}
	r := Route{Domain: "a.localhost", Upstream: "a:80", Maintenance: m, Protected: true, Users: []User{{Name: "ada", Hash: "h"}}}

	h := handled(t, r)
	if len(h) != 1 {
		t.Fatalf("maintenance does more than show the page: %s", asJSON(t, h))
	}
	page := h[0].(map[string]any)
	if page["status_code"] != 503.0 {
		t.Errorf("status = %v", page["status_code"])
	}
	headers := page["headers"].(map[string]any)
	if asJSON(t, headers["Retry-After"]) != `["120"]` || asJSON(t, headers["Cache-Control"]) != `["no-store"]` {
		t.Errorf("headers = %v", headers)
	}
	body := page["body"].(string)
	for _, want := range []string{"Back &lt;soon&gt;", `\{env.HOME\}`, "prefers-color-scheme", "--accent:#18181b", "--accent:#ededef"} {
		if !strings.Contains(body, want) {
			t.Errorf("page has no %q", want)
		}
	}
	// Every brace is escaped, the style sheet's too.
	if unescaped := strings.ReplaceAll(strings.ReplaceAll(body, `\{`, ""), `\}`, ""); strings.ContainsAny(unescaped, "{}") {
		t.Errorf("page has a bare brace")
	}

	// With an allowlist, the listed addresses go on to the password and the app.
	m.Allow = []string{"203.0.113.7", "198.51.100.0/24"}
	h = handled(t, r)
	if got := kinds(h); got != "subroute authentication reverse_proxy" {
		t.Fatalf("handlers = %s", got)
	}
	if got := asJSON(t, path(t, h[0], "routes", 0, "match")); got != `[{"not":[{"remote_ip":{"ranges":["203.0.113.7","198.51.100.0/24"]}}]}]` {
		t.Errorf("match = %s", got)
	}
	// A gateway gets the page too, whatever the list says.
	m.Gateways = []string{"172.18.0.1"}
	want := `[{"not":[{"remote_ip":{"ranges":["203.0.113.7","198.51.100.0/24"]}}]},{"remote_ip":{"ranges":["172.18.0.1"]}}]`
	if got := asJSON(t, path(t, handled(t, r)[0], "routes", 0, "match")); got != want {
		t.Errorf("match = %s", got)
	}

	// Without a title, message or wait it has DokForge's.
	h = handled(t, Route{Domain: "a.localhost", Maintenance: &Maintenance{}})
	page = h[0].(map[string]any)
	if !strings.Contains(page["body"].(string), "Down for maintenance") || asJSON(t, page["headers"].(map[string]any)["Retry-After"]) != `["600"]` {
		t.Errorf("default page: %s", asJSON(t, page["headers"]))
	}
}
