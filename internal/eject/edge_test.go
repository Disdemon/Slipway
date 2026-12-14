package eject

import (
	"strings"
	"testing"

	"github.com/Disdemon/Slipway/internal/compose"
	"github.com/Disdemon/Slipway/internal/state"
	"github.com/Disdemon/Slipway/internal/workload"
)

func TestEjectDomainRules(t *testing.T) {
	out, err := Eject(Input{Project: "shop", WithSecrets: true, Services: []state.Service{{
		Project: "shop", Name: "web", Spec: workload.Spec{Name: "web", Image: "nginx:1.27"},
		Domains: []state.Domain{{Host: "shop.example.com", Port: 80, Rules: &state.EdgeRules{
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
	}}})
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
		`"ada" {$SLIPWAY_BASIC_AUTH_1}`,
		"reverse_proxy web:80",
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
	if v, ok := env["SLIPWAY_BASIC_AUTH_1"]; !ok || v != "" {
		t.Errorf(".env: %q %v", v, ok)
	}
	// Compose starts it all the same, with a hash no password matches.
	if _, err := compose.Load([]byte(out.Files["docker-compose.yml"]), env); err != nil {
		t.Errorf("compose: %v\n%s", err, out.Files["docker-compose.yml"])
	}
	if !strings.Contains(strings.Join(out.Notes, "\n"), "SLIPWAY_BASIC_AUTH_1") {
		t.Errorf("notes: %q", out.Notes)
	}
}
