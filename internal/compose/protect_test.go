package compose

import (
	"fmt"
	"strings"
	"testing"
)

// What keeps visitors out at the old proxy does not come along, so neither may
// the domain.
func TestGuardedDomainsStayOut(t *testing.T) {
	const define = "traefik.http.middlewares.x."
	for name, c := range map[string]struct {
		labels []string
		why    string // empty is that it is open
	}{
		"nothing":             {nil, ""},
		"known by name":       {[]string{"traefik.http.routers.r.middlewares=redirect-to-https@file, gzip"}, ""},
		"compress":            {[]string{"traefik.http.routers.r.middlewares=x", define + "compress=true"}, ""},
		"password":            {[]string{"traefik.http.routers.r.middlewares=gzip,x@docker", define + "basicauth.users=a:$$2y$$05$$x"}, "a password"},
		"in capitals":         {[]string{"traefik.http.routers.R.Middlewares=X", define + "basicAuth.users=a:b"}, "a password"},
		"digest":              {[]string{"traefik.http.routers.r.middlewares=x", define + "digestauth.users=a:b"}, "a password"},
		"sign-in":             {[]string{"traefik.http.routers.r.middlewares=x", define + "forwardauth.address=http://auth"}, "a sign-in"},
		"allowlist":           {[]string{"traefik.http.routers.r.middlewares=x", define + "ipallowlist.sourcerange=10.0.0.0/8"}, "allowed addresses"},
		"its old name":        {[]string{"traefik.http.routers.r.middlewares=x", define + "ipwhitelist.sourcerange=10.0.0.0/8"}, "allowed addresses"},
		"in a chain":          {[]string{"traefik.http.routers.r.middlewares=c", "traefik.http.middlewares.c.chain.middlewares=gzip,x", define + "basicauth.users=a:b"}, "a password"},
		"a chain of itself":   {[]string{"traefik.http.routers.r.middlewares=x", define + "chain.middlewares=x"}, "the middleware x"},
		"not in the file":     {[]string{"traefik.http.routers.r.middlewares=auth@file"}, "the middleware auth@file"},
		"another of its name": {[]string{"traefik.http.routers.r.middlewares=x@file", define + "compress=true"}, "the middleware x@file"},
		"a plugin":            {[]string{"traefik.http.routers.r.middlewares=x", define + "plugin.bouncer.enabled=true"}, "plugin"},
		"its own door":        {[]string{"traefik.http.routers.r.entrypoints=vpn"}, "an entry point"},
		"usual doors":         {[]string{"traefik.http.routers.r.entrypoints=web,websecure"}, ""},
		"client certificates": {[]string{"traefik.http.routers.r.tls.options=mtls@file"}, "TLS options"},
		// The path would come with the rest of the domain.
		"one path only": {[]string{"traefik.http.routers.admin.rule=Host(`app.example.com`) && PathPrefix(`/admin`)", "traefik.http.routers.admin.middlewares=x",
			define + "basicauth.users=a:b"}, "a password"},
		"said to be open": {[]string{"traefik.http.routers.r.middlewares=x", define + "basicauth.users=a:b", "dokforge.domains=app.example.com"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			rule := "traefik.http.routers.r.rule=Host(`app.example.com`)"
			file := "services:\n  app:\n    image: app:1\n    ports: [\"8000\"]\n    labels:\n"
			for _, l := range append([]string{rule}, c.labels...) {
				file += fmt.Sprintf("      - %q\n", l)
			}
			f, err := Load([]byte(file), nil)
			if err != nil {
				t.Fatal(err)
			}
			plans, warnings := Translate(f, Source{})
			all := strings.Join(warnings, "\n")
			if c.why == "" {
				if len(plans[0].Domains) != 1 || plans[0].Guarded != nil || strings.Contains(all, "left out") {
					t.Errorf("%+v %v\n%s", plans[0].Domains, plans[0].Guarded, all)
				}
				return
			}
			if plans[0].Domains != nil || plans[0].Paths != nil || !strings.Contains(plans[0].Guarded["app.example.com"], c.why) {
				t.Errorf("%+v %v", plans[0].Domains, plans[0].Guarded)
			}
			if !strings.Contains(all, "app.example.com was left out") || !strings.Contains(all, c.why) {
				t.Errorf("it does not say so:\n%s", all)
			}
		})
	}
}

// The labels of one service can define what another uses.
func TestGuardOfAnotherService(t *testing.T) {
	f, err := Load([]byte(`
services:
  app:
    image: app:1
    labels:
      - "traefik.http.routers.r.rule=Host(`+"`app.example.com`"+`)"
      - traefik.http.routers.r.middlewares=shared,slow
  proxy:
    image: proxy:1
    labels:
      - traefik.http.middlewares.shared.headers.framedeny=true
      - traefik.http.middlewares.slow.ratelimit.average=10
`), nil)
	if err != nil {
		t.Fatal(err)
	}
	plans, warnings := Translate(f, Source{})
	if len(plans[0].Domains) != 1 || !strings.Contains(strings.Join(warnings, "\n"), "does not come along: a limit of requests, headers") {
		t.Errorf("%+v %v", plans[0], warnings)
	}
}
