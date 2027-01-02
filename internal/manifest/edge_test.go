package manifest

import (
	"reflect"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/compose"
	"github.com/Disdemon/DokForge/internal/state"
)

const domainRules = `
project = "shop"

[services.web]
image = "nginx:1.27"
domains = ["shop.example.com", "www.shop.example.com", "plain.example.com"]

[services.web.domain_rules."www.shop.example.com"]
redirects = [{ to = "https://shop.example.com/*" }]

[services.web.domain_rules."shop.example.com"]
paths = [{ path = "/api", service = "api", port = 8080, strip = true }, { path = "/admin", port = 9000 }]
redirects = [{ from = "/old", to = "/new", status = 302 }]
basic_auth = ["ada"]
set_headers = { X-Frame-Options = "DENY" }
add_headers = { Link = "</style.css>; rel=preload" }
remove_headers = ["Server"]
`

func TestDomainRules(t *testing.T) {
	f, err := Load([]byte(domainRules))
	if err != nil {
		t.Fatal(err)
	}
	plans, _ := Translate(f, compose.Source{}, nil)
	domains := plans[0].Domains
	want := &state.EdgeRules{
		Paths:     []state.PathRoute{{Path: "/api", Service: "api", Port: 8080, Strip: true}, {Path: "/admin", Port: 9000}},
		Redirects: []state.Redirect{{From: "/old", To: "/new", Status: 302}},
		BasicAuth: []state.BasicAuthUser{{Username: "ada"}},
		Headers: []state.HeaderRule{
			{Action: "set", Name: "X-Frame-Options", Value: "DENY"},
			{Action: "add", Name: "Link", Value: "</style.css>; rel=preload"},
			{Action: "remove", Name: "Server"},
		},
	}
	if !reflect.DeepEqual(domains[0].Rules, want) {
		t.Errorf("rules = %+v", domains[0].Rules)
	}
	// A domain without a table keeps what it has.
	if domains[2].Rules != nil {
		t.Errorf("plain.example.com got rules: %+v", domains[2].Rules)
	}

	// The export says the same, without a password.
	stored := *domains[0].Rules
	stored.BasicAuth = []state.BasicAuthUser{{Username: "ada", Hash: "$2a$10$secret-hash", PasswordSet: true}}
	domains[0].Rules = &stored
	for i := range domains {
		if domains[i].Rules != nil {
			normal, err := domains[i].Rules.Normalized(domains[i].Host)
			if err != nil {
				t.Fatal(err)
			}
			domains[i].Rules = normal
		}
	}
	out := string(Export("shop", "", []state.Service{{Name: "web", Spec: plans[0].Spec, Domains: domains, Replicas: 1}}))
	if strings.Contains(out, "secret-hash") {
		t.Fatalf("the export has the hash:\n%s", out)
	}
	g, err := Load([]byte(out))
	if err != nil {
		t.Fatalf("load the export: %v\n%s", err, out)
	}
	again, _ := Translate(g, compose.Source{}, nil)
	got := again[0].Domains[0].Rules
	if got == nil || !reflect.DeepEqual(got.Paths, domains[0].Rules.Paths) || len(got.Redirects) != 1 || len(got.Headers) != 3 || len(got.BasicAuth) != 1 || got.BasicAuth[0].Username != "ada" {
		t.Errorf("after a round trip: %+v\n%s", got, out)
	}

	for _, tc := range []struct{ name, table, want string }{
		{"another domain", `[services.web.domain_rules."b.example.com"]` + "\nbasic_auth = [\"ada\"]", "not one of the service's domains"},
		{"a bad status", `[services.web.domain_rules."a.example.com"]` + "\nredirects = [{ from = \"/a\", to = \"/b\", status = 200 }]", "301, 302, 307 or 308"},
		{"a password in the file", `[services.web.domain_rules."a.example.com"]` + "\nbasic_auth = [{ username = \"ada\", password = \"x\" }]", "basic_auth"},
	} {
		_, err := Load([]byte("[services.web]\nimage = \"nginx\"\ndomains = [\"a.example.com\"]\n" + tc.table))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to mention %q", tc.name, err, tc.want)
		}
	}
}
