package eject

import (
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/compose"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

func TestEjectDomainRules(t *testing.T) {
	out, err := Eject(Input{Project: "shop", WithSecrets: true, Services: []state.Service{{
		Project: "shop", Name: "web", Spec: workload.Spec{Name: "web", Image: "nginx:1.27"},
		Domains: []state.Domain{{Host: "shop.example.com", Port: 80, Rules: &state.EdgeRules{
			Paths: []state.PathRoute{{Path: "/live", Service: "gone", Port: 80}, {Path: "/api", Service: "api", Port: 8080, Strip: true}, {Path: "/admin", Port: 9000}},
			Redirects: []state.Redirect{
				{From: "/old", To: "/new", Status: 302},
				{From: "/blog/*", To: "https://example.com/news/*", Status: 301},
			},
			BasicAuth: []state.BasicAuthUser{{Username: "ada", Hash: "$2a$10$secret-hash", PasswordSet: true}},
			Headers: []state.HeaderRule{
				{Action: "set", Name: "X-Test", Value: "{env.HOME}"},
				{Action: "remove", Name: "Server"},
			},
		}}},
	}, {Project: "shop", Name: "api", Spec: workload.Spec{Name: "api", Image: "api:1"}}}})
	if err != nil {
		t.Fatal(err)
	}
	caddyfile := out.Files["Caddyfile"]
	for _, want := range []string{
		"shop.example.com {\n\troute {\n",
		`header >X-Test "\{env.HOME\}"`,
		"header -Server",
		`@r1 path "/old"`,
		`redir @r1 "/new{?query}" 302`,
		`path_regexp r2 "(?i)^/blog(/.*)?$"`,
		`redir @r2 "https://example.com/news{re.r2.1}{?query}" 301`,
		`"ada" {$DOKFORGE_BASIC_AUTH_1}`,
		"@p2 path \"/api\" \"/api/*\"\n\t\thandle @p2 {\n\t\t\turi strip_prefix \"/api\"\n\t\t\treverse_proxy api:8080\n\t\t}\n",
		"@p3 path \"/admin\" \"/admin/*\"\n\t\thandle @p3 {\n\t\t\treverse_proxy web:9000\n\t\t}\n\t\treverse_proxy web:80",
	} {
		if !strings.Contains(caddyfile, want) {
			t.Errorf("Caddyfile lacks %q:\n%s", want, caddyfile)
		}
	}
	// Passwords are left out, secrets asked for or not.
	for name, file := range out.Files {
		if strings.Contains(file, "secret-hash") {
			t.Errorf("%s has the password's hash", name)
		}
	}
	env, err := compose.ParseEnvFile([]byte(out.Files[".env"]))
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := env["DOKFORGE_BASIC_AUTH_1"]; !ok || v != "" {
		t.Errorf(".env: %q %v", v, ok)
	}
	// Compose starts it all the same, with a hash no password matches.
	if _, err := compose.Load([]byte(out.Files["docker-compose.yml"]), env); err != nil {
		t.Errorf("compose: %v\n%s", err, out.Files["docker-compose.yml"])
	}
	if !strings.Contains(strings.Join(out.Notes, "\n"), "shop.example.com/live led to gone") || strings.Contains(caddyfile, "gone:80") {
		t.Errorf("a path to a service that is not there: %q", out.Notes)
	}
	if !strings.Contains(strings.Join(out.Notes, "\n"), "DOKFORGE_BASIC_AUTH_1") {
		t.Errorf("notes: %q", out.Notes)
	}
}
