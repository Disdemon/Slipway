package reconcile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/proxy"
)

// fakeLoader stands in for Caddy's admin API.
type fakeLoader struct {
	mu      sync.Mutex
	configs [][]byte
	// failures makes the next calls fail, like a socket that is not open yet.
	failures int
	refuse   bool
	reloads  int // of the loads, how many were a Reload
}

func (f *fakeLoader) Load(_ context.Context, config []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failures > 0 {
		f.failures--
		return errors.New("dial unix admin.sock: no such file or directory")
	}
	if f.refuse {
		return errors.New("caddy refused the configuration")
	}
	f.configs = append(f.configs, bytes.Clone(config))
	return nil
}

func (f *fakeLoader) Reload(ctx context.Context, config []byte) error {
	err := f.Load(ctx, config)
	if err == nil {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.reloads++
	}
	return err
}

func (f *fakeLoader) loads() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.configs)
}

func (f *fakeLoader) last() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.configs) == 0 {
		return ""
	}
	return string(f.configs[len(f.configs)-1])
}

// fakeLookups stands in for the agent's resolver.
type fakeLookups struct {
	mu      sync.Mutex
	records map[string][]netip.Addr
	sets    int
}

func (f *fakeLookups) Set(records map[string][]netip.Addr) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records = records
	f.sets++
}

func (f *fakeLookups) get(name string) ([]netip.Addr, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, ok := f.records[name]
	return a, ok
}

type proxyHarness struct {
	rt      *fakeRuntime
	loader  *fakeLoader
	lookups *fakeLookups
	p       *Proxy
	desired Desired
	status  *agentv1.ProxyStatus
}

func newProxyHarness(t *testing.T) *proxyHarness {
	h := &proxyHarness{rt: newFakeRuntime(), loader: &fakeLoader{}, lookups: &fakeLookups{}}
	h.p = &Proxy{
		Runtime:     h.rt,
		NodeID:      "node-1",
		Desired:     func() Desired { return h.desired },
		Dir:         t.TempDir(),
		Admin:       h.loader,
		Lookups:     h.lookups,
		OnStatus:    func(st *agentv1.ProxyStatus) { h.status = st },
		Log:         slog.New(slog.DiscardHandler),
		LoadTimeout: 2 * time.Second,
	}
	return h
}

func (h *proxyHarness) route(domains ...string) {
	h.desired = Desired{Known: true, Generation: 1}
	for _, d := range domains {
		h.desired.Routes = append(h.desired.Routes, &agentv1.Route{Domain: d, Workload: "default-web", Port: 8080})
	}
}

func (h *proxyHarness) pass(t *testing.T) error {
	t.Helper()
	return h.p.Reconcile(context.Background())
}

func TestProxyNothingWithoutDesiredState(t *testing.T) {
	h := newProxyHarness(t)
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, h.rt.takeCalls())
	if h.status != nil {
		t.Fatalf("status = %v", h.status)
	}
}

func TestProxyStartsAndLoadsRoutes(t *testing.T) {
	h := newProxyHarness(t)
	h.route("www.example.com")
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, h.rt.takeCalls(),
		"create network dokforge",
		"pull "+DefaultProxyImage,
		"create c01 dokforge-proxy",
		"start c01",
	)
	if h.status.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_RUNNING {
		t.Fatalf("status = %v", h.status)
	}
	cfg := h.rt.containers["c01"].cfg
	if cfg.Labels[LabelProxy] != "node-1" || cfg.Labels[LabelNode] != "" {
		t.Fatalf("labels = %v; the workload reconciler must not see the proxy", cfg.Labels)
	}
	if cfg.HostConfig.PortBindings["443/udp"][0].HostPort != "443" || cfg.HostConfig.PortBindings["80/tcp"][0].HostPort != "80" {
		t.Fatalf("ports = %v", cfg.HostConfig.PortBindings)
	}
	if b := cfg.HostConfig.PortBindings["443/tcp"]; len(b) != 1 || b[0].HostIP != "" {
		t.Fatalf("without addresses, 443/tcp = %+v, want every address", b)
	}
	if m := cfg.HostConfig.Mounts; len(m) != 2 || m[0].Source != DefaultProxyVolume || m[1].Source != h.p.Dir || m[1].Type != "bind" {
		t.Fatalf("mounts = %+v", m)
	}

	if !strings.Contains(h.loader.last(), `"dial": "default-web:8080"`) {
		t.Fatalf("loaded config lacks the route:\n%s", h.loader.last())
	}
	file, err := os.ReadFile(filepath.Join(h.p.Dir, "caddy.json"))
	if err != nil || string(file) != h.loader.last() {
		t.Fatalf("caddy.json differs from the loaded config (%v)", err)
	}

	// Nothing changed: nothing happens, not even a reload.
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, h.rt.takeCalls())
	if h.loader.loads() != 1 {
		t.Fatalf("reloaded an unchanged config: %d loads", h.loader.loads())
	}
}

func TestProxyRouteChangeOnlyReloads(t *testing.T) {
	h := newProxyHarness(t)
	h.route("www.example.com")
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	h.rt.takeCalls()
	h.route("www.example.com", "api.example.com")
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, h.rt.takeCalls()) // no container changes
	if h.loader.loads() != 2 || !strings.Contains(h.loader.last(), "api.example.com") {
		t.Fatalf("loads = %d, last:\n%s", h.loader.loads(), h.loader.last())
	}
}

func TestProxyRestartedAndReplaced(t *testing.T) {
	h := newProxyHarness(t)
	h.route("www.example.com")
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	h.rt.takeCalls()

	// Stopped by someone: started again, and the config is loaded into it,
	// waiting for its socket to open.
	h.rt.containers["c01"].State = "exited"
	h.loader.failures = 2
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, h.rt.takeCalls(), "start c01")
	if h.loader.loads() != 2 {
		t.Fatalf("loads = %d, want a reload into the restarted proxy", h.loader.loads())
	}

	// A new image replaces the container, removing the old one first since
	// it holds ports 80 and 443, but only once the image is here. Its
	// certificates live on in the volume.
	h.p.Image = "caddy:2.11.0"
	h.untilProxy(t, "c02")
	assertCalls(t, h.rt.takeCalls(), "pull caddy:2.11.0", "remove c01", "create c02 dokforge-proxy", "start c02")
}

// Dokploy and Coolify delete what nothing uses at the moment. While the proxy is
// replaced, that is its network and its image. It starts in the same pass.
func TestProxyStartsDuringACleanUp(t *testing.T) {
	h := newProxyHarness(t)
	h.route("www.example.com")
	h.rt.cleanups = 2
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if c := h.rt.containers["c03"]; len(h.rt.containers) != 1 || c == nil || !c.Running() {
		t.Fatalf("containers %v, want only the third, running", h.rt.containers)
	}

	// It was stopped, and lost its network: the same container cannot start.
	h.rt.containers["c03"].State = "exited"
	h.rt.cleanups = 1
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if c := h.rt.containers["c04"]; len(h.rt.containers) != 1 || c == nil || !c.Running() {
		t.Fatalf("containers %v, want only a new one, running", h.rt.containers)
	}

	// Somebody who deletes them for good does not keep the pass from ending.
	h.rt.containers["c04"].State = "exited"
	h.rt.cleanups = 100
	if err := h.pass(t); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("err = %v", err)
	}
	if h.rt.cleanups < 90 || len(h.rt.containers) != 0 {
		t.Fatalf("%d starts, containers %v", 100-h.rt.cleanups, h.rt.containers)
	}
}

// untilProxy passes until the proxy is the container id and no other.
func (h *proxyHarness) untilProxy(t *testing.T, id string) {
	t.Helper()
	for range 200 {
		if err := h.pass(t); err != nil {
			t.Fatal(err)
		}
		h.rt.mu.Lock()
		_, there := h.rt.containers[id]
		h.rt.mu.Unlock()
		if there {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("the proxy never became %s", id)
}

// Every website on the node goes through the proxy, so an update of it whose
// image cannot be had must not take the running one away.
func TestProxyStaysWhileItsUpdateCannotBeHad(t *testing.T) {
	h := newProxyHarness(t)
	h.route("www.example.com")
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	h.rt.takeCalls()

	h.p.Image = "caddy:2.11.0"
	h.rt.private = map[string]string{h.p.Image: "nobody has this"}
	for range 200 {
		if err := h.pass(t); err != nil {
			t.Fatal(err)
		}
		if h.status.GetMessage() != "" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !strings.Contains(h.status.GetMessage(), "denied") || h.status.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_RUNNING {
		t.Fatalf("status = %v, want it running and saying why it is an older one", h.status)
	}
	// It still takes new routes, and the registry is not asked at every pass.
	h.route("www.example.com", "new.example.com")
	for range 5 {
		if err := h.pass(t); err != nil {
			t.Fatal(err)
		}
	}
	assertCalls(t, h.rt.takeCalls(), "pull caddy:2.11.0")
	if !strings.Contains(h.loader.last(), "new.example.com") {
		t.Error("the older proxy got no new routes")
	}

	// Later the image can be had.
	h.rt.mu.Lock()
	h.rt.private = nil
	h.rt.mu.Unlock()
	h.p.fetches[h.p.Image].ended = time.Now().Add(-2 * fetchAgain)
	h.untilProxy(t, "c02")
	assertCalls(t, h.rt.takeCalls(), "pull caddy:2.11.0", "remove c01", "create c02 dokforge-proxy", "start c02")
	if h.status.GetMessage() != "" {
		t.Errorf("message = %q after the update", h.status.GetMessage())
	}
}

func TestProxyFailureIsReported(t *testing.T) {
	h := newProxyHarness(t)
	h.route("www.example.com")
	h.loader.refuse = true
	if err := h.pass(t); err == nil {
		t.Fatal("pass succeeded")
	}
	if h.status.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_FAILED || !strings.Contains(h.status.GetMessage(), "refused") {
		t.Fatalf("status = %v", h.status)
	}
	// The next pass retries.
	h.loader.refuse = false
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if h.status.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_RUNNING || h.loader.loads() != 1 {
		t.Fatalf("status = %v, loads = %d", h.status, h.loader.loads())
	}
}

func TestDesiredFrom(t *testing.T) {
	if DesiredFrom(nil).Known {
		t.Fatal("nil document is known")
	}
	d := DesiredFrom(&agentv1.DesiredState{
		Generation: 3,
		Workloads:  []*agentv1.Workload{{Name: "default-web", Image: "nginx"}},
		Routes:     []*agentv1.Route{{Domain: "www.example.com", Workload: "default-web", Port: 80}},
		Proxy:      &agentv1.ProxySettings{AcmeEmail: "ops@example.com"},
	})
	if !d.Known || d.Generation != 3 || len(d.Workloads) != 1 || len(d.Routes) != 1 || d.ACMEEmail != "ops@example.com" {
		t.Fatalf("desired = %+v", d)
	}
}

// workload adds a running container of the node's, named name, at ip on
// network.
func (h *proxyHarness) workload(name, network, ip string) {
	h.rt.mu.Lock()
	defer h.rt.mu.Unlock()
	c := &fakeContainer{Container: docker.Container{ID: "w-" + name, Names: []string{"/" + name}, State: "running",
		Labels: map[string]string{LabelManaged: "true", LabelNode: "node-1"}}}
	c.NetworkSettings.Networks = map[string]json.RawMessage{network: json.RawMessage(`{"IPAddress":"` + ip + `"}`)}
	h.rt.containers[c.ID] = c
}

func addrs(s ...string) []netip.Addr {
	out := []netip.Addr{}
	for _, a := range s {
		out = append(out, netip.MustParseAddr(a))
	}
	return out
}

func TestProxyRoutesOnlyToServingContainers(t *testing.T) {
	h := newProxyHarness(t)
	serving := map[string]string{}
	h.p.Serving = func(w string) string { return serving[w] }
	h.workload("dokforge-default-web-0123abcd", "dokforge", "172.18.0.5")
	h.route("www.example.com")
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(h.loader.last(), "www.example.com") {
		t.Fatalf("a workload with no healthy container got a route:\n%s", h.loader.last())
	}
	name := "default-web.upstreams.dokforge."
	if a, ok := h.lookups.get(name); !ok || len(a) != 0 {
		t.Fatalf("lookup %s = %v, %v; want it known without addresses", name, a, ok)
	}

	serving["default-web"] = "dokforge-default-web-0123abcd"
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	conf := h.loader.last()
	for _, want := range []string{`"name": "default-web.upstreams.dokforge."`, `"port": "8080"`, `"refresh": "1s"`,
		`"unix//run/dokforge/dns.sock"`, `"dial": "default-web:8080"`} {
		if !strings.Contains(conf, want) {
			t.Errorf("config lacks %s:\n%s", want, conf)
		}
	}
	if strings.Contains(conf, "load_balancing") {
		t.Errorf("one container is balanced:\n%s", conf)
	}
	if a, _ := h.lookups.get(name); !slices.Equal(a, addrs("172.18.0.5")) {
		t.Fatalf("lookup %s = %v", name, a)
	}
}

// A blue/green switch changes what Caddy looks up, not its configuration:
// every reload would drop HTTP/1.1 requests read as the old servers shut
// down.
func TestProxySwitchNeedsNoReload(t *testing.T) {
	h := newProxyHarness(t)
	serving := map[string]string{"default-web": "blue"}
	h.p.Serving = func(w string) string { return serving[w] }
	h.workload("blue", "dokforge", "172.18.0.5")
	h.workload("green", "dokforge", "172.18.0.6")
	h.route("www.example.com")
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	loads := h.loader.loads()
	serving["default-web"] = "green"
	start := time.Now()
	if err := h.p.Switch(context.Background()); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took < proxy.LookupRefresh {
		t.Errorf("switch returned after %s, before Caddy looks the containers up again", took)
	}
	if h.loader.loads() != loads {
		t.Fatalf("the switch reloaded Caddy")
	}
	if a, _ := h.lookups.get("default-web.upstreams.dokforge."); !slices.Equal(a, addrs("172.18.0.6")) {
		t.Fatalf("lookup = %v, want green", a)
	}
}

func TestProxyServesDashboard(t *testing.T) {
	h := newProxyHarness(t)
	sock := filepath.Join(t.TempDir(), "run", "dokd.sock")
	h.p.Dashboard = &DashboardRoute{Domain: "dok.example.com", Socket: sock}
	h.route("www.example.com", "DOK.example.com") // a service cannot take the dashboard's domain
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	cfg := h.rt.containers["c01"].cfg
	if m := cfg.HostConfig.Mounts; len(m) != 3 || m[2].Source != filepath.Dir(sock) || m[2].Target != "/run/dokd" {
		t.Fatalf("mounts = %+v", m)
	}
	if fi, err := os.Stat(filepath.Dir(sock)); err != nil || !fi.IsDir() {
		t.Fatalf("socket directory not made: %v", err)
	}
	conf := h.loader.last()
	if !strings.Contains(conf, `"dial": "unix//run/dokd/dokd.sock"`) || !strings.Contains(conf, `"dok.example.com"`) {
		t.Fatalf("config:\n%s", conf)
	}
	if strings.Contains(conf, "DOK.example.com") {
		t.Fatalf("a service took the dashboard's domain:\n%s", conf)
	}

	// Status pages go to dokd too, and a service cannot take their domain.
	h.route("status.example.com")
	h.desired.StatusDomains = []string{"Status.Example.com"}
	h.desired.Generation = 2
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	conf = h.loader.last()
	if strings.Count(conf, `"dial": "unix//run/dokd/dokd.sock"`) != 2 || !strings.Contains(conf, `"status.example.com"`) {
		t.Fatalf("config:\n%s", conf)
	}
	// Without the dashboard, the node does not serve them.
	h.p.Dashboard = nil
	h.desired.Generation++
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if conf = h.loader.last(); strings.Contains(conf, "unix//run/dokd") {
		t.Fatalf("served status page without the dashboard:\n%s", conf)
	}
}

func TestProxyBalancesReplicas(t *testing.T) {
	h := newProxyHarness(t)
	serving := map[string]string{"shop-web": "c-web", "shop-web-r3": "c-web-r3"}
	h.p.Serving = func(w string) string { return serving[w] }
	h.workload("c-web", "dokforge-shop", "10.240.0.66")
	h.workload("c-web-r3", "dokforge-shop", "10.240.0.67")
	h.workload("c-other", "elsewhere", "10.9.9.9") // on no network of the proxy's
	var routed []NetRoute
	h.p.SetRoutes = func(_ context.Context, pid int, routes []NetRoute) error {
		routed = routes
		return nil
	}
	h.desired = Desired{Known: true, Generation: 1,
		Routes: []*agentv1.Route{{Domain: "web.example.com", Workload: "shop-web", Port: 80,
			LocalWorkloads: []string{"shop-web-r3"}, RemoteUpstreams: []string{"10.240.16.70:80"}, AcmePeers: []string{"10.240.16.126"}}},
		Mesh: &agentv1.Mesh{Networks: []*agentv1.MeshNetwork{{Name: "dokforge-shop", Subnet: "10.240.0.64/26",
			PeerSubnets: []string{"10.240.16.64/26"}}}},
	}
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	cfg := h.loader.last()
	for _, want := range []string{`"name": "shop-web.upstreams.dokforge."`, `"dial": "shop-web:80"`, `"dial": "shop-web-r3:80"`,
		`"dial": "10.240.16.126:80"`, `"load_balancing"`, `"passive"`} {
		if !strings.Contains(cfg, want) {
			t.Errorf("config lacks %s:\n%s", want, cfg)
		}
	}
	if a, _ := h.lookups.get("shop-web.upstreams.dokforge."); !slices.Equal(a, addrs("10.240.0.66", "10.240.0.67", "10.240.16.70")) {
		t.Errorf("lookup = %v", a)
	}
	// A replica on another node that moves needs no reload.
	loads := h.loader.loads()
	h.desired.Routes[0].RemoteUpstreams = []string{"10.240.16.71:80"}
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if h.loader.loads() != loads {
		t.Error("a replica's new address reloaded Caddy")
	}
	if a, _ := h.lookups.get("shop-web.upstreams.dokforge."); !slices.Contains(a, netip.MustParseAddr("10.240.16.71")) {
		t.Errorf("lookup = %v", a)
	}
	if !slices.Contains(h.rt.takeCalls(), "connect c01 dokforge-shop at 10.240.0.126") {
		t.Error("the proxy did not take its fixed address")
	}
	if !slices.Equal(routed, []NetRoute{{Dest: "10.240.16.64/26", Via: "10.240.0.65"}}) {
		t.Errorf("routes = %v", routed)
	}

	// No replica serves yet: no route.
	serving = map[string]string{}
	h.desired.Routes[0].RemoteUpstreams = nil
	h.desired.Generation = 2
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(h.loader.last(), "web.example.com") {
		t.Fatal("routed with no replica serving")
	}
}

// A reload must not reset connections queued on Caddy's old socket: the
// kernel moves them to the new one when the proxy's network namespace
// allows it, and on a kernel without the setting the proxy still starts.
func TestProxyMigratesQueuedConnections(t *testing.T) {
	for _, has := range []bool{true, false} {
		old := kernelMigrates
		kernelMigrates = func() bool { return has }
		t.Cleanup(func() { kernelMigrates = old })

		h := newProxyHarness(t)
		h.route("www.example.com")
		if err := h.pass(t); err != nil {
			t.Fatal(err)
		}
		got := h.rt.containers["c01"].cfg.HostConfig.Sysctls
		if has && (len(got) != 1 || got["net.ipv4.tcp_migrate_req"] != "1") {
			t.Fatalf("sysctls = %v; want net.ipv4.tcp_migrate_req=1", got)
		}
		if !has && got != nil {
			t.Fatalf("sysctls = %v on a kernel without the setting; the proxy would not start", got)
		}
		kernelMigrates = old
	}
}

func TestProxyPublishesOnItsAddresses(t *testing.T) {
	everywhere := (&Proxy{HTTPPort: 80, HTTPSPort: 443}).containerConfig()
	p := &Proxy{HTTPPort: 80, HTTPSPort: 443, Addresses: []string{"203.0.113.7", "2001:db8::7"}}
	cfg := p.containerConfig()
	for port, host := range map[string]string{"80/tcp": "80", "443/tcp": "443", "443/udp": "443"} {
		b := cfg.HostConfig.PortBindings[port]
		if len(b) != 2 || b[0].HostIP != "203.0.113.7" || b[1].HostIP != "2001:db8::7" || b[0].HostPort != host || b[1].HostPort != host {
			t.Errorf("%s = %+v", port, b)
		}
	}
	if cfg.Labels[LabelSpecHash] == everywhere.Labels[LabelSpecHash] {
		t.Error("a change of address does not replace the proxy")
	}
}

func TestParseAddresses(t *testing.T) {
	for in, want := range map[string]string{
		"":                            "",
		"203.0.113.7":                 "203.0.113.7",
		" 203.0.113.7, 2001:DB8::7 ,": "203.0.113.7 2001:db8::7",
		"203.0.113.7,203.0.113.7":     "203.0.113.7",
	} {
		got, err := ParseAddresses(in)
		if err != nil || strings.Join(got, " ") != want {
			t.Errorf("ParseAddresses(%q) = %v, %v", in, got, err)
		}
	}
	for _, in := range []string{"example.com", "203.0.113.7:443", "fe80::1%eth0", "203.0.113.0/24"} {
		if got, err := ParseAddresses(in); err == nil {
			t.Errorf("ParseAddresses(%q) = %v, want an error", in, got)
		}
	}
}
