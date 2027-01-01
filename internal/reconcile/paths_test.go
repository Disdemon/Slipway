package reconcile

import (
	"slices"
	"strings"
	"testing"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
)

// A path of a domain goes to its own service, on this node or another, also
// while the domain's own service is down.
func TestProxySendsPathsElsewhere(t *testing.T) {
	h := newProxyHarness(t)
	serving := map[string]string{"shop-api": "c-api"}
	h.p.Serving = func(w string) string { return serving[w] }
	h.workload("c-web", "dokforge-shop", "10.240.0.66")
	h.workload("c-api", "dokforge-shop", "10.240.0.67")
	h.desired = Desired{Known: true, Generation: 1,
		Routes: []*agentv1.Route{{Domain: "shop.example.com", Workload: "shop-web", Port: 3000, Paths: []*agentv1.PathRoute{
			{Path: "/api", Strip: true, Route: &agentv1.Route{Workload: "shop-api", Port: 8080}},
			{Path: "/live", Route: &agentv1.Route{Workload: "shop-live", Port: 9000, RemoteUpstreams: []string{"10.240.16.70:9000"}}},
			{Path: "/gone", Route: &agentv1.Route{Port: 80}},
		}}},
		Mesh: &agentv1.Mesh{Networks: []*agentv1.MeshNetwork{{Name: "dokforge-shop", Subnet: "10.240.0.64/26", PeerSubnets: []string{"10.240.16.64/26"}}}},
	}
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	conf := strings.Join(strings.Fields(h.loader.last()), "")
	for _, want := range []string{`"path":["/api","/api/*"]`, `"strip_path_prefix":"/api"`, `"name":"shop-api.upstreams.dokforge."`, `"port":"8080"`,
		`"name":"shop-live.upstreams.dokforge."`, `"path":["/gone","/gone/*"]`} {
		if !strings.Contains(conf, want) {
			t.Errorf("config lacks %s:\n%s", want, conf)
		}
	}
	if strings.Contains(conf, "shop-web.upstreams") {
		t.Errorf("routed to a service that is down:\n%s", conf)
	}
	for name, want := range map[string]string{"shop-api": "10.240.0.67", "shop-live": "10.240.16.70"} {
		if a, _ := h.lookups.get(name + ".upstreams.dokforge."); !slices.Equal(a, addrs(want)) {
			t.Errorf("%s is at %v, want %s", name, a, want)
		}
	}

	serving["shop-web"] = "c-web"
	h.desired.Generation++
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if conf := h.loader.last(); !strings.Contains(conf, "shop-web.upstreams.dokforge.") || !strings.Contains(conf, "shop-api.upstreams.dokforge.") {
		t.Errorf("with everything up:\n%s", conf)
	}

	// An allowlist of a path's page is shut to gateways as a domain's is.
	h.desired.Routes[0].Paths[0].Route.Maintenance = &agentv1.Maintenance{Allow: []string{"172.16.0.0/12"}}
	h.desired.Generation++
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if conf := h.loader.last(); strings.Contains(conf, "172.16.0.0/12") {
		t.Errorf("a path's allowlist with no gateway known:\n%s", conf)
	}
}
