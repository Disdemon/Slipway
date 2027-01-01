package compose

import (
	"reflect"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/state"
)

func TestServicesShareADomainByPath(t *testing.T) {
	f, err := Load([]byte(`
services:
  web:
    image: web:1
    labels:
      - traefik.http.routers.web.rule=Host(`+"`Shop.example.com`"+`)
      - traefik.http.services.web.loadbalancer.server.port=3000
  api:
    image: api:1
    labels:
      - traefik.http.routers.api.rule=Host(`+"`shop.example.com`) && (PathPrefix(`/api/`) || PathPrefix(`/auth`)) && !PathPrefix(`/api/private`)"+`
      - traefik.http.routers.api.middlewares=gzip,cut@docker
      - traefik.http.middlewares.cut.stripprefix.prefixes=/api
      - traefik.http.routers.console.rule=Host(`+"`shop.example.com`) && PathPrefix(`/console`)"+`
      - traefik.http.routers.console.service=console
      - traefik.http.services.api.loadbalancer.server.port=8080
      - traefik.http.services.console.loadbalancer.server.port=9001
  alone:
    image: alone:1
    ports: ["80:8000"]
    labels:
      - traefik.http.routers.alone.rule=Host(`+"`alone.example.com`) && PathPrefix(`/v1`)"+`
  odd:
    image: odd:1
    labels:
      - traefik.http.routers.odd.rule=Host(`+"`shop.example.com`) && PathRegexp(`^/x[0-9]`)"+`
`), nil)
	if err != nil {
		t.Fatal(err)
	}
	plans, warnings := Translate(f, Source{})
	by := map[string]Plan{}
	for _, p := range plans {
		by[p.Name] = p
	}
	if want := []state.Domain{{Host: "shop.example.com", Port: 3000}}; !reflect.DeepEqual(by["web"].Domains, want) {
		t.Errorf("web has %+v", by["web"].Domains)
	}
	want := []state.PathRoute{{Path: "/api", Service: "api", Port: 8080, Strip: true}, {Path: "/auth", Service: "api", Port: 8080},
		{Path: "/console", Service: "api", Port: 9001}}
	if got := by["web"].Paths["shop.example.com"]; !reflect.DeepEqual(got, want) {
		t.Errorf("paths = %+v", got)
	}
	if by["api"].Domains != nil || by["odd"].Domains != nil {
		t.Errorf("api has %+v, odd %+v", by["api"].Domains, by["odd"].Domains)
	}
	// Nobody else has the rest of this one.
	if d := by["alone"].Domains; len(d) != 1 || d[0].Host != "alone.example.com" || d[0].Port != 8000 {
		t.Errorf("alone has %+v", d)
	}
	all := strings.Join(warnings, "\n")
	for _, want := range []string{"alone: has all of alone.example.com, not only /v1", "odd: the rule"} {
		if !strings.Contains(all, want) {
			t.Errorf("no warning %q in:\n%s", want, all)
		}
	}
}
