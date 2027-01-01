package reconcile

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
)

// containers are the runtime's with a label.
func (f *fakeRuntime) labelled(label string) []*fakeContainer {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*fakeContainer
	for _, c := range f.containers {
		if c.Labels[label] != "" {
			out = append(out, c)
		}
	}
	return out
}

// onTunnelNetwork gives the proxy an address there, as Docker does when it
// joins.
func (f *fakeRuntime) onTunnelNetwork(endpoint string) {
	for _, c := range f.labelled(LabelProxy) {
		f.mu.Lock()
		c.NetworkSettings.Networks[tunnelNetwork] = json.RawMessage(endpoint)
		f.mu.Unlock()
	}
}

// tunnelPasses makes passes until the tunnel's image, which is fetched on the
// side, has arrived and cond holds.
func (h *proxyHarness) tunnelPasses(t *testing.T, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if err := h.pass(t); err != nil {
			t.Fatal(err)
		}
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("still not so: %v; calls %v", h.status, h.rt.takeCalls())
		}
	}
}

func TestTheTunnelRunsBesideTheProxy(t *testing.T) {
	h := newProxyHarness(t)
	h.route("a.example.com")
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(h.loader.last(), "8088") || len(h.rt.labelled(LabelTunnel)) != 0 {
		t.Fatal("a tunnel nobody asked for")
	}

	h.desired.Tunnel = &agentv1.Tunnel{Id: "t1", Token: "secret-1"}
	h.desired.NoCertificates = []string{"a.example.com"}
	h.tunnelPasses(t, func() bool { return len(h.rt.labelled(LabelTunnel)) == 1 })
	cfg := h.rt.labelled(LabelTunnel)[0].cfg
	if !slices.Contains(cfg.Env, "TUNNEL_TOKEN=secret-1") || !slices.Contains(cfg.Env, "TUNNEL_URL=http://edge:8088") {
		t.Errorf("env = %v", cfg.Env)
	}
	if cfg.HostConfig.NetworkMode != tunnelNetwork || len(cfg.HostConfig.PortBindings)+len(cfg.HostConfig.Mounts) != 0 || len(cfg.HostConfig.CapDrop) != 1 {
		t.Errorf("host config = %+v", cfg.HostConfig)
	}
	// The proxy believes nobody until it knows the tunnel's network, and then
	// only that.
	if strings.Contains(h.loader.last(), "trusted_proxies") {
		t.Errorf("a server for an unknown network:\n%s", h.loader.last())
	}
	h.rt.onTunnelNetwork(`{"IPAddress":"172.30.0.2","IPPrefixLen":16}`)
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if conf := strings.Join(strings.Fields(h.loader.last()), ""); !strings.Contains(conf, `"trusted_proxies":{"ranges":["172.30.0.0/16"],"source":"static"}`) ||
		!strings.Contains(conf, `"skip_certificates":["a.example.com"]`) {
		t.Errorf("config:\n%s", conf)
	}

	// Nothing more to do.
	h.rt.takeCalls()
	loads := h.loader.loads()
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if calls := h.rt.takeCalls(); len(calls) != 0 || h.loader.loads() != loads {
		t.Errorf("a pass with nothing to do: %v", calls)
	}

	// Another tunnel replaces the container.
	h.desired.Tunnel = &agentv1.Tunnel{Id: "t2", Token: "secret-2"}
	h.tunnelPasses(t, func() bool {
		cs := h.rt.labelled(LabelTunnel)
		return len(cs) == 1 && slices.Contains(cs[0].cfg.Env, "TUNNEL_TOKEN=secret-2")
	})

	// Turned off, nothing of it is left at work.
	h.desired.Tunnel, h.desired.NoCertificates = nil, nil
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if len(h.rt.labelled(LabelTunnel)) != 0 || strings.Contains(h.loader.last(), "8088") {
		t.Errorf("still there: %s", h.loader.last())
	}
	if _, on := h.rt.labelled(LabelProxy)[0].NetworkSettings.Networks[tunnelNetwork]; on {
		t.Error("the proxy is still on the tunnel's network")
	}
}

// The websites stay up whatever happens to the tunnel.
func TestATunnelThatFailsLeavesTheProxyAlone(t *testing.T) {
	h := newProxyHarness(t)
	h.route("a.example.com")
	h.desired.Tunnel = &agentv1.Tunnel{Id: "t1", Token: "secret"}
	h.rt.failStart = map[string]bool{docker.Container{}.Image: false}
	h.rt.failStart["docker.io/"+DefaultTunnelImage], h.rt.failStart[DefaultTunnelImage] = true, true
	h.tunnelPasses(t, func() bool { return h.status.GetTunnelMessage() != "" })
	if h.status.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_RUNNING || strings.Contains(h.status.GetTunnelMessage(), "secret") {
		t.Errorf("status = %v", h.status)
	}
	if !strings.Contains(h.loader.last(), "a.example.com") {
		t.Error("the proxy has no routes")
	}
	// A network that could be the internet is never believed.
	h.rt.onTunnelNetwork(`{"IPAddress":"203.0.113.5","IPPrefixLen":16}`)
	if err := h.pass(t); err == nil || errors.Is(err, docker.ErrNotFound) {
		t.Errorf("a public network: %v", err)
	}
}
