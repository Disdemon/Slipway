package reconcile

import (
	"slices"
	"strings"
	"testing"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/workload"
)

func meshDesired(gen uint64, specs ...workload.Spec) Desired {
	return Desired{
		Known: true, Generation: gen, Workloads: specs,
		Mesh: &agentv1.Mesh{NodeAddress: "10.240.0.1", Networks: []*agentv1.MeshNetwork{
			{Name: "dokforge-shop", Subnet: "10.240.0.64/26", Bridge: "dkf1", Domain: "shop.internal"},
		}},
		Names: map[string]WorkloadNames{"shop-web": {Service: "web", Domain: "shop.internal", Network: "dokforge-shop", Subdomains: []string{"photos"}}},
	}
}

func TestWorkloadOnMeshNetwork(t *testing.T) {
	h := newHarness()
	h.w.Network = "dokforge"
	h.desired = meshDesired(1, workload.Spec{Name: "shop-web", Image: "nginx:1.27"})
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	calls := h.rt.takeCalls()
	if !slices.Contains(calls, "create network dokforge-shop 10.240.0.64/26 dkf1") {
		t.Fatalf("calls %q", calls)
	}
	var cfg *fakeContainer
	for _, c := range h.rt.containers {
		cfg = c
	}
	hc := cfg.cfg.HostConfig
	if hc.NetworkMode != "dokforge-shop" || !slices.Equal(hc.DNS, []string{"10.240.0.1"}) || !slices.Equal(hc.DNSSearch, []string{"shop.internal"}) {
		t.Fatalf("host config %+v", hc)
	}
	aliases := cfg.cfg.NetworkingConfig.EndpointsConfig["dokforge-shop"].Aliases
	if !slices.Equal(aliases, []string{"shop-web", "web", "web.shop.internal", "photos.web.shop.internal"}) {
		t.Fatalf("aliases %q", aliases)
	}
	if _, legacy := cfg.cfg.NetworkingConfig.EndpointsConfig["dokforge"]; legacy {
		t.Fatal("a mesh workload also joined the shared network")
	}
	if a := h.status.GetWorkloads()[0].GetAddress(); !strings.HasPrefix(a, "10.0.0.") {
		t.Fatalf("address %q", a)
	}
}

func TestExistingContainerMovesToMesh(t *testing.T) {
	h := newHarness()
	h.w.Network = "dokforge"
	spec := workload.Spec{Name: "shop-web", Image: "nginx:1.27"}
	h.set(1, spec)
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	h.rt.takeCalls()
	// The mesh arrives with the spec unchanged. Docker fixes a container's
	// DNS servers when it makes it, so a new container replaces the old one,
	// health-checked like any rollout.
	h.desired = meshDesired(2, spec)
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	calls := h.rt.takeCalls()
	if len(calls) != 5 || !strings.HasPrefix(calls[1], "create c02 dokforge-shop-web-") || calls[4] != "remove c01" {
		t.Fatalf("calls %q", calls)
	}
	// Settled: nothing more to do.
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, h.rt.takeCalls())

	// The mesh goes down: the container stays, and joins the shared network.
	h.desired = h.desired.WithoutMesh()
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, h.rt.takeCalls(), "connect c02 dokforge as shop-web,web,web.shop.internal,photos.web.shop.internal")
}

func TestProxyJoinsMeshNetworks(t *testing.T) {
	h := newProxyHarness(t)
	h.route("www.example.com")
	h.desired.Mesh = &agentv1.Mesh{Networks: []*agentv1.MeshNetwork{{Name: "dokforge-shop"}}}
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if calls := h.rt.takeCalls(); !slices.Contains(calls, "connect c01 dokforge-shop as ") {
		t.Fatalf("calls %q", calls)
	}
	// Unchanged: nothing to do.
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, h.rt.takeCalls())
	// The environment is gone: the proxy leaves its network.
	h.desired.Mesh = &agentv1.Mesh{}
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, h.rt.takeCalls(), "disconnect c01 dokforge-shop")
}

// A new environment may get the subnet of one that is going: its network
// cannot be made until the proxy has left the old one.
func TestProxyLeavesNetworksBeforeItJoins(t *testing.T) {
	h := newProxyHarness(t)
	h.route("shop.example.com")
	h.desired.Mesh = &agentv1.Mesh{NodeAddress: "10.240.0.1", Networks: []*agentv1.MeshNetwork{{Name: "dokforge-old", Subnet: "10.240.0.64/26"}}}
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	h.rt.takeCalls()

	h.desired.Mesh = &agentv1.Mesh{NodeAddress: "10.240.0.1", Networks: []*agentv1.MeshNetwork{
		{Name: "dokforge-new", Subnet: "10.240.0.64/26"}, {Name: "dokforge-other", Subnet: "10.240.0.128/26"}}}
	h.desired.Routes = append(h.desired.Routes, &agentv1.Route{Domain: "other.example.com", Workload: "default-web", Port: 8080})
	h.rt.gone = map[string]bool{"dokforge-new": true}
	loads := len(h.loader.configs)
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	calls := strings.Join(h.rt.takeCalls(), "\n")
	if !strings.Contains(calls, "disconnect c01 dokforge-old") || !strings.Contains(calls, "connect c01 dokforge-other at ") {
		t.Fatalf("calls %q", calls)
	}
	if len(h.loader.configs) == loads {
		t.Fatal("the other environments' new domain was not loaded")
	}

	h.rt.gone = nil
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if calls := strings.Join(h.rt.takeCalls(), "\n"); !strings.Contains(calls, "connect c01 dokforge-new at ") {
		t.Fatalf("calls %q", calls)
	}
}

func TestBuiltImageComesFromItsBuildersRegistry(t *testing.T) {
	h := newHarness()
	image := "dokforge.local/shop-web:b3-0123456789ab"
	h.desired = Desired{Known: true, Generation: 1, Workloads: []workload.Spec{{Name: "shop-web", Image: image}},
		Sources: map[string]string{"shop-web": "10.240.16.1:5443"}}
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	calls := h.rt.takeCalls()
	want := []string{
		"pull 10.240.16.1:5443/shop-web:b3-0123456789ab",
		"tag 10.240.16.1:5443/shop-web:b3-0123456789ab " + image,
		"untag 10.240.16.1:5443/shop-web:b3-0123456789ab",
	}
	if len(calls) < 3 || !slices.Equal(calls[:3], want) {
		t.Fatalf("calls %q", calls)
	}
	if h.status.GetWorkloads()[0].GetState() != agentv1.WorkloadState_WORKLOAD_STATE_RUNNING {
		t.Fatalf("status %v", h.status.GetWorkloads()[0])
	}
}

func TestBuiltImageWithoutARegistryFails(t *testing.T) {
	h := newHarness()
	h.set(1, workload.Spec{Name: "shop-web", Image: "dokforge.local/shop-web:b3-0123456789ab"})
	err := h.pass(t)
	if err == nil || !strings.Contains(err.Error(), "no registry has it") {
		t.Fatalf("err = %v", err)
	}
	if calls := h.rt.takeCalls(); slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, "pull") }) {
		t.Fatalf("pulled: %q", calls)
	}
}
