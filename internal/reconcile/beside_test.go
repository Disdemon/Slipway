package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/beside"
	"github.com/Disdemon/DokForge/internal/docker"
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
func (f besideDocker) SwarmServiceAway(context.Context, string) (bool, error) {
	return false, nil
}

func (f besideDocker) ScaleSwarmService(context.Context, string, uint64) error    { return nil }
func (f besideDocker) ContainerChanges(context.Context, string) ([]string, error) { return nil, nil }
func (f besideDocker) ContainerSpec(context.Context, string) (json.RawMessage, error) {
	return json.RawMessage(`{"name":"dokploy-traefik"}`), nil
}
func (f besideDocker) GetVolume(_ context.Context, name string) (docker.Volume, error) {
	return docker.Volume{Name: name}, nil
}
func (f besideDocker) Reattach(context.Context, string, json.RawMessage) error { return nil }
func (f besideDocker) Recreate(context.Context, json.RawMessage) (string, error) {
	old := &fakeContainer{Container: docker.Container{ID: "old", Names: []string{"/dokploy-traefik"}, Image: "traefik", State: "created"}}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.containers["old"] = old
	return "old", nil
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
	if calls := h.rt.takeCalls(); !slices.Contains(calls, "connect "+edge.ID+" dokploy-network as dokforge-edge-node-1") {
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

	// The ports: the old one stops first, and DokForge's has them after.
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

// again is the harness after the agent was killed and started again: only what
// is on the disk and in Docker is left.
func (h *proxyHarness) again(t *testing.T, m *beside.Manager) *beside.Manager {
	t.Helper()
	next, err := beside.New("dokploy", m.Docker, m.NodeID, m.File, m.Log)
	if err != nil {
		t.Fatal(err)
	}
	next.Root, next.Probe = m.Root, m.Probe
	h.p.Beside = next
	return next
}

// Killed while the old proxy is stopped and DokForge's does not have the ports
// yet, nobody would serve: the other platform gets them back.
func TestAnAgentKilledWhileItTakesThePorts(t *testing.T) {
	h, m := besideHarness(t)
	h.route("a.example.com")
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	m.Wake = func() {
		if err := m.StopOld(t.Context()); err != nil {
			t.Error(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := m.Change(ctx, false); err == nil {
		t.Fatal("it says the ports changed hands")
	}
	if h.rt.containers["old"].State == "running" {
		t.Fatal("the old proxy still runs, so this tests nothing")
	}
	next := h.again(t, m)
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if h.rt.containers["old"].State != "running" || h.status.GetBeside().GetPorts() {
		t.Errorf("old = %s, status = %v", h.rt.containers["old"].State, h.status)
	}
	// And it can be tried again.
	if err := h.change(t, next, false); err != nil || !h.status.GetBeside().GetPorts() {
		t.Errorf("the second time: %v, %v", err, h.status)
	}
}

func TestTheWayBackOutlivesACleanUp(t *testing.T) {
	h, m := besideHarness(t)
	h.route("a.example.com")
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if err := h.change(t, m, false); err != nil {
		t.Fatal(err)
	}
	h.rt.mu.Lock()
	delete(h.rt.containers, "old") // docker container prune
	h.rt.mu.Unlock()
	m = h.again(t, m)
	if err := h.pass(t); err != nil || !h.status.GetBeside().GetPorts() {
		t.Fatalf("after the clean-up: %v, %v", err, h.status)
	}
	if err := h.change(t, m, true); err != nil {
		t.Fatal(err)
	}
	if old := h.rt.containers["old"]; old == nil || old.State != "running" {
		t.Errorf("old = %+v", old)
	}
}

func TestTheOldProxyStaysStopped(t *testing.T) {
	h, m := besideHarness(t)
	h.route("a.example.com")
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if err := h.change(t, m, false); err != nil {
		t.Fatal(err)
	}
	h.rt.mu.Lock()
	h.rt.containers["old"].State = "running" // its platform started it
	h.rt.mu.Unlock()
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if h.rt.containers["old"].State == "running" || !h.status.GetBeside().GetPorts() {
		t.Errorf("old = %s, status = %v", h.rt.containers["old"].State, h.status)
	}
}

// The agent is stopped, as for an upgrade, in the middle of it. What undoes it
// must not stop with the agent.
func TestAnAgentStoppedWhileItTakesThePorts(t *testing.T) {
	h, m := besideHarness(t)
	h.route("a.example.com")
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	h.p.Beside.Docker = stopping{besideDocker{h.rt}, stop}
	m.Wake = func() { _ = h.p.Reconcile(ctx) }
	if err := m.Change(t.Context(), false); err == nil {
		t.Skip("the fakes do not mind a context that ended")
	}
	if h.rt.containers["old"].State != "running" {
		t.Error("nobody has the ports")
	}
}

// stopping ends the agent as soon as the old proxy has stopped.
type stopping struct {
	besideDocker
	stop context.CancelFunc
}

func (s stopping) StopContainer(ctx context.Context, id string, d time.Duration) error {
	err := s.besideDocker.StopContainer(ctx, id, d)
	s.stop()
	return errors.Join(err, context.Canceled)
}
func (s stopping) StartContainer(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.besideDocker.StartContainer(ctx, id)
}

// The old proxy does not start again at once: that is tried until it does, and
// never forgotten.
func TestGivingThePortsBackIsTriedAgain(t *testing.T) {
	h, m := besideHarness(t)
	h.route("a.example.com")
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	broken := true
	m.Docker = failing{besideDocker{h.rt}, &broken}
	if err := h.change(t, m, false); err == nil {
		t.Fatal("no error")
	}
	if h.rt.containers["old"].State == "running" {
		t.Fatal("the old proxy runs, so this tests nothing")
	}
	_ = h.pass(t)
	broken = false
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if h.rt.containers["old"].State != "running" || h.status.GetBeside().GetPorts() {
		t.Errorf("old = %s, status = %v", h.rt.containers["old"].State, h.status)
	}
}

// failing stops the old proxy, says it did not, and does not start it while
// broken.
type failing struct {
	besideDocker
	broken *bool
}

func (f failing) StopContainer(ctx context.Context, id string, d time.Duration) error {
	return errors.Join(f.besideDocker.StopContainer(ctx, id, d), errors.New("no answer"))
}
func (f failing) StartContainer(ctx context.Context, id string) error {
	if *f.broken {
		return errors.New("no answer")
	}
	return f.besideDocker.StartContainer(ctx, id)
}
