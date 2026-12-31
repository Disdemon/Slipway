package reconcile

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/beside"
	"github.com/Disdemon/Slipway/internal/docker"
)

// besideDocker has another platform's proxy among the fake containers.
type besideDocker struct{ *fakeRuntime }

func (f besideDocker) ListAllContainers(ctx context.Context) ([]docker.Container, error) {
	return f.ListContainers(ctx, nil)
}
func (f besideDocker) SwarmServices(context.Context) ([]docker.SwarmService, error) { return nil, nil }
func (f besideDocker) ListNetworks(context.Context, map[string]string) ([]docker.Network, error) {
	return nil, nil
}
func (f besideDocker) SetRestartPolicy(context.Context, string, docker.RestartPolicy) error {
	return nil
}

func besideHarness(t *testing.T) (*proxyHarness, *beside.Manager) {
	t.Helper()
	h := newProxyHarness(t)
	old := &fakeContainer{Container: docker.Container{ID: "old", Names: []string{"/dokploy-traefik"}, Image: "traefik", State: "running"}}
	old.NetworkSettings.Networks = map[string]json.RawMessage{"dokploy-network": json.RawMessage(`{"Gateway":"10.0.1.1"}`)}
	h.rt.containers["old"] = old
	root := t.TempDir()
	m, err := beside.New("dokploy", besideDocker{h.rt}, "node-1", filepath.Join(root, "beside.json"), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	m.Root = root
	m.Probe = func(context.Context, string, string) (beside.Answer, error) {
		return beside.Answer{Body: m.Token()}, nil
	}
	if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(m.Platform.Dir)), 0o755); err != nil {
		t.Fatal(err)
	}
	h.p.Beside = m
	return h, m
}

// change has the ports change hands in one pass.
func (h *proxyHarness) change(t *testing.T, m *beside.Manager, back bool) error {
	t.Helper()
	m.Wake = func() { _ = h.pass(t) }
	return m.Change(t.Context(), back)
}

func (h *proxyHarness) edge(t *testing.T) *fakeContainer {
	t.Helper()
	list := h.rt.labelled(LabelProxy)
	if len(list) != 1 {
		t.Fatalf("%d proxies", len(list))
	}
	return list[0]
}

func TestBesideAnotherPlatform(t *testing.T) {
	h, m := besideHarness(t)
	h.route("a.example.com")
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	edge := h.edge(t)
	if len(edge.cfg.HostConfig.PortBindings) != 0 {
		t.Errorf("it wants the other one's ports: %v", edge.cfg.HostConfig.PortBindings)
	}
	if calls := h.rt.takeCalls(); !slices.Contains(calls, "connect "+edge.ID+" dokploy-network as slipway-edge-node-1") {
		t.Errorf("calls = %v", calls)
	}
	// It serves once it knows whose requests to believe.
	h.rt.mu.Lock()
	edge.NetworkSettings.Networks["dokploy-network"] = json.RawMessage(`{"IPAddress":"10.0.1.7","IPPrefixLen":24}`)
	h.rt.mu.Unlock()
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if conf := strings.Join(strings.Fields(h.loader.last()), ""); !strings.Contains(conf, `"ranges":["10.0.1.0/24"]`) || !strings.Contains(conf, "a.example.com") {
		t.Errorf("config:\n%s", conf)
	}
	if b := h.status.GetBeside(); b.GetPlatform() != "dokploy" || b.GetPorts() || !slices.Equal(b.GetHere(), []string{"a.example.com"}) {
		t.Errorf("status = %v", b)
	}
	h.rt.takeCalls()
	loads := h.loader.loads()
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if calls := h.rt.takeCalls(); len(calls) != 0 || h.loader.loads() != loads {
		t.Errorf("a pass with nothing to do: %v", calls)
	}

	// The ports: the old one stops first, and Slipway's has them after.
	if err := h.change(t, m, false); err != nil {
		t.Fatal(err)
	}
	if calls := h.rt.takeCalls(); calls[0] != "stop old" {
		t.Errorf("calls = %v", calls)
	}
	if edge := h.edge(t); edge.cfg.HostConfig.PortBindings["443/tcp"] == nil || edge.State != "running" {
		t.Errorf("edge = %+v", edge)
	}
	if !h.status.GetBeside().GetPorts() || strings.Contains(h.loader.last(), "8089") {
		t.Errorf("status = %v", h.status)
	}

	// And back.
	if err := h.change(t, m, true); err != nil {
		t.Fatal(err)
	}
	if calls := h.rt.takeCalls(); calls[len(calls)-1] != "start old" {
		t.Errorf("calls = %v", calls)
	}
	if edge := h.edge(t); len(edge.cfg.HostConfig.PortBindings) != 0 || h.rt.containers["old"].State != "running" || h.status.GetBeside().GetPorts() {
		t.Errorf("edge = %+v, status = %v", edge, h.status)
	}
}

// Whatever goes wrong, the websites of the other platform are back.
func TestAFailedTakeOverIsUndone(t *testing.T) {
	h, m := besideHarness(t)
	h.route("a.example.com")
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	for name, fail := range map[string]func() func(){
		"the container does not start": func() func() {
			h.rt.failStart = map[string]bool{DefaultProxyImage: true}
			return func() { h.rt.failStart = nil }
		},
		"the config is refused": func() func() {
			h.loader.refuse = true
			return func() { h.loader.refuse = false }
		},
	} {
		undo := fail()
		if err := h.change(t, m, false); err == nil {
			t.Errorf("%s: no error", name)
		}
		undo()
		if h.rt.containers["old"].State != "running" {
			t.Errorf("%s: the old proxy is %s", name, h.rt.containers["old"].State)
		}
		if err := h.pass(t); err != nil {
			t.Fatal(err)
		}
		if edge := h.edge(t); len(edge.cfg.HostConfig.PortBindings) != 0 || edge.State != "running" || h.status.GetBeside().GetPorts() ||
			h.status.GetState() != agentv1.WorkloadState_WORKLOAD_STATE_RUNNING {
			t.Errorf("%s: edge = %+v, status = %v", name, edge, h.status)
		}
	}
}
