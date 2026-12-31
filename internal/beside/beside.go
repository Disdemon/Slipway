// Package beside lets Slipway share a server with another platform, whose
// proxy has ports 80 and 443. That proxy hands the requests for Slipway's
// domains on, because of one file Slipway writes into the folder it watches.
// Nothing else of the other platform is changed until someone has Slipway take
// the ports over. See docs/adr/0120-beside-another-platform.md.
package beside

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/docker"
	"github.com/Disdemon/Slipway/internal/fileutil"
)

// Platform is one Slipway can run beside.
type Platform struct {
	ID, Title string
	// Proxy is the name of its Traefik container.
	Proxy string
	// Dir is the folder that Traefik watches, and Certificates the file it
	// keeps its certificates in.
	Dir, Certificates string
	// Networks are those its proxy reaches its apps on, the likeliest first.
	Networks []string
	// HTTP and HTTPS are its entry points, and Resolver what gets its
	// certificates.
	HTTP, HTTPS, Resolver string
}

// Platforms are those Slipway can run beside.
var Platforms = []Platform{
	{ID: "dokploy", Title: "Dokploy", Proxy: "dokploy-traefik", Dir: "/etc/dokploy/traefik/dynamic", Certificates: "/etc/dokploy/traefik/dynamic/acme.json",
		Networks: []string{"dokploy-network"}, HTTP: "web", HTTPS: "websecure", Resolver: "letsencrypt"},
	{ID: "coolify", Title: "Coolify", Proxy: "coolify-proxy", Dir: "/data/coolify/proxy/dynamic", Certificates: "/data/coolify/proxy/acme.json",
		Networks: []string{"coolify", "coolify-overlay"}, HTTP: "http", HTTPS: "https", Resolver: "letsencrypt"},
}

const (
	// fileName is the one file Slipway writes on the other platform's side.
	fileName = "slipway.yml"
	// goneAfter is how long the other proxy may be missing before Slipway
	// takes the ports by itself: by then the platform was removed.
	goneAfter = 5 * time.Minute
	// stopTimeout is how long the other proxy may finish what it is doing.
	stopTimeout = 10 * time.Second
	// checkEvery is how often requests are sent through the other proxy, and
	// settle how long it gets to read the file.
	checkEvery = 20 * time.Second
	settle     = 30 * time.Second
	// maxListed bounds the domains a status has.
	maxListed = 500
)

const swarmService = "com.docker.swarm.service.name"

// Docker is what a Manager needs from Docker. *docker.Client implements it.
type Docker interface {
	ListAllContainers(ctx context.Context) ([]docker.Container, error)
	SwarmServices(ctx context.Context) ([]docker.SwarmService, error)
	ListNetworks(ctx context.Context, labels map[string]string) ([]docker.Network, error)
	InspectContainer(ctx context.Context, id string) (docker.ContainerDetails, error)
	StartContainer(ctx context.Context, id string) error
	StopContainer(ctx context.Context, id string, timeout time.Duration) error
	SetRestartPolicy(ctx context.Context, id string, p docker.RestartPolicy) error
	ConnectNetwork(ctx context.Context, network, containerID string, aliases []string) error
	DisconnectNetwork(ctx context.Context, network, containerID string) error
}

// Step is what the edge proxy should do about the ports.
type Step int

// The steps.
const (
	// Stay is neither.
	Stay Step = iota
	// Take has the edge proxy take the ports from the other one.
	Take
	// Back has it give them back.
	Back
)

// Plan is how the edge proxy should run.
type Plan struct {
	// Beside is that the other proxy has the ports.
	Beside bool
	// Network is the one the other proxy is on, and Alias the name it finds
	// Slipway's by there. Empty while the other one does not run.
	Network, Alias string
	// Gateways are addresses of the server that a visitor may seem to come
	// from: they are nobody's.
	Gateways []string
	Step     Step
}

// saved is what a Manager remembers.
type saved struct {
	// Ports is that Slipway has them.
	Ports bool `json:"ports"`
	// Restart is the other proxy's own restart policy, while it is stopped.
	Restart string `json:"restart,omitempty"`
	// Folders are where the old apps' files are, by app and then by folder:
	// an app that was stopped has no container to ask.
	Folders map[string]map[string]docker.Mount `json:"folders,omitempty"`
}

// Manager shares the server with one platform. The edge proxy's passes call
// Plan, StopOld, StartOld, Settled and Publish, one at a time.
type Manager struct {
	Platform Platform
	Docker   Docker
	NodeID   string
	// File is where it remembers what it did.
	File string
	// Root is put before the platform's paths, for tests.
	Root string
	// Wake has the edge proxy make a pass now.
	Wake func()
	// Probe asks for a domain through the other proxy.
	Probe func(ctx context.Context, domain, path string) (Answer, error)
	Log   *slog.Logger
	Now   func() time.Time

	token string

	mu      sync.Mutex
	state   saved
	step    Step
	done    chan error
	goneAt  time.Time
	wrote   time.Time // when the file last changed
	checked time.Time
	busy    bool
	arrived map[string]Answer
}

// New returns a Manager for a platform by its ID, with what it remembers.
func New(platform string, d Docker, nodeID, file string, log *slog.Logger) (*Manager, error) {
	i := slices.IndexFunc(Platforms, func(p Platform) bool { return p.ID == platform })
	if i < 0 {
		return nil, fmt.Errorf("Slipway cannot run beside %q, only beside dokploy or coolify", platform)
	}
	m := &Manager{Platform: Platforms[i], Docker: d, NodeID: nodeID, File: file, Log: log, Now: time.Now}
	m.Probe = m.ask
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	m.token = hex.EncodeToString(b[:])
	raw, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(raw, &m.state)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read %s: %w", file, err)
	}
	return m, nil
}

// Token is what the edge proxy answers a check with.
func (m *Manager) Token() string { return m.token }

// Title is the platform's name.
func (m *Manager) Title() string { return m.Platform.Title }

func (m *Manager) save() error {
	raw, err := json.Marshal(m.state)
	if err != nil {
		return err
	}
	return fileutil.WriteAtomic(m.File, raw, 0o600)
}

func (m *Manager) path(p string) string { return filepath.Join(m.Root, filepath.FromSlash(p)) }

// alias is the edge proxy's name on the other platform's network. Servers of
// one swarm share that network, so it names the node.
func (m *Manager) alias() string {
	id := strings.ToLower(m.NodeID)
	return "slipway-edge-" + id[max(0, len(id)-8):]
}

// proxy finds the other platform's proxy among the containers: the one that
// runs, or else one that is stopped.
func (m *Manager) proxy(list []docker.Container) *docker.Container {
	var found *docker.Container
	for i, c := range list {
		if !slices.Contains(c.Names, "/"+m.Platform.Proxy) && c.Labels[swarmService] != m.Platform.Proxy {
			continue
		}
		if c.Running() {
			return &list[i]
		}
		if found == nil {
			found = &list[i]
		}
	}
	return found
}

// Plan says how the edge proxy should run now.
func (m *Manager) Plan(ctx context.Context) (Plan, error) {
	m.mu.Lock()
	step, ports := m.step, m.state.Ports
	m.mu.Unlock()
	if ports && step != Back {
		return Plan{}, nil
	}
	list, err := m.Docker.ListAllContainers(ctx)
	if err != nil {
		return Plan{}, fmt.Errorf("look for %s's proxy: %w", m.Title(), err)
	}
	old := m.proxy(list)
	out := Plan{Beside: step != Take, Alias: m.alias(), Step: step}
	m.mu.Lock()
	switch {
	case old != nil:
		m.goneAt = time.Time{}
	case step != Stay:
	case m.goneAt.IsZero():
		m.goneAt = m.Now()
	case m.Now().Sub(m.goneAt) > goneAfter:
		m.Log.Info("the other platform's proxy is gone, so the ports are taken over", "platform", m.Platform.ID)
		m.goneAt = m.Now() // should that fail, it is tried again as much later
		m.step, out.Step, out.Beside = Take, Take, false
	}
	m.mu.Unlock()
	if old == nil {
		return out, nil
	}
	out.Network = m.network(*old)
	out.Gateways = m.gateways(ctx, *old)
	return out, nil
}

// network is the one of the other proxy's networks that Slipway's joins.
func (m *Manager) network(old docker.Container) string {
	var names []string
	for n := range old.NetworkSettings.Networks {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range m.Platform.Networks {
		if slices.Contains(names, n) {
			return n
		}
	}
	for _, n := range names {
		if joinable(n) {
			return n
		}
	}
	return ""
}

// joinable reports whether containers can be put on a network of that name.
func joinable(n string) bool {
	return !slices.Contains([]string{"bridge", "host", "none", "ingress", "docker_gwbridge"}, n)
}

func (m *Manager) gateways(ctx context.Context, old docker.Container) []string {
	var out []string
	add := func(s string) {
		if a, err := netip.ParseAddr(s); err == nil && !slices.Contains(out, a.String()) {
			out = append(out, a.String())
		}
	}
	for _, raw := range old.NetworkSettings.Networks {
		var ep struct{ Gateway, IPv6Gateway string }
		if json.Unmarshal(raw, &ep) == nil {
			add(ep.Gateway)
			add(ep.IPv6Gateway)
		}
	}
	// A swarm's own bridge is not among them.
	if nets, err := m.Docker.ListNetworks(ctx, nil); err == nil {
		for _, n := range nets {
			if n.Name == "docker_gwbridge" || n.Name == "ingress" {
				for _, c := range n.IPAM.Config {
					add(c.Gateway)
				}
			}
		}
	}
	slices.Sort(out)
	return out
}

// Change takes the ports over, or gives them back, and returns once that is
// done or undone.
func (m *Manager) Change(ctx context.Context, back bool) error {
	m.mu.Lock()
	if m.step != Stay {
		m.mu.Unlock()
		return errors.New("the ports are changing hands already")
	}
	if m.state.Ports != back {
		m.mu.Unlock()
		if back {
			return fmt.Errorf("%s has the ports already", m.Title())
		}
		return errors.New("Slipway has the ports already")
	}
	m.mu.Unlock()
	list, err := m.Docker.ListAllContainers(ctx)
	if err != nil {
		return err
	}
	old := m.proxy(list)
	switch {
	case back && old == nil:
		return fmt.Errorf("%s's proxy is not on this server any more, so nothing would take the ports", m.Title())
	case old != nil && old.Running() && old.Labels[swarmService] != "":
		return fmt.Errorf("%s runs its proxy as a swarm service here, which starts again by itself. Stop it first, on the server: docker service scale %s=0", m.Title(), old.Labels[swarmService])
	}
	done := make(chan error, 1)
	m.mu.Lock()
	if m.step != Stay {
		m.mu.Unlock()
		return errors.New("the ports are changing hands already")
	}
	m.step, m.done = Take, done
	if back {
		m.step = Back
	}
	m.mu.Unlock()
	if m.Wake != nil {
		m.Wake()
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return errors.New("it takes longer than expected; look again in a minute")
	}
}

// StopOld stops the other platform's proxy, also for when the server starts
// again.
func (m *Manager) StopOld(ctx context.Context) error {
	list, err := m.Docker.ListAllContainers(ctx)
	if err != nil {
		return err
	}
	old := m.proxy(list)
	if old == nil {
		return nil
	}
	d, err := m.Docker.InspectContainer(ctx, old.ID)
	if err != nil {
		return err
	}
	m.mu.Lock()
	if p := d.HostConfig.RestartPolicy.Name; p != "" && p != "no" {
		m.state.Restart = p
	}
	err = m.save()
	m.mu.Unlock()
	if err != nil {
		return err
	}
	if old.Labels[swarmService] == "" {
		if err := m.Docker.SetRestartPolicy(ctx, old.ID, docker.RestartPolicy{Name: "no"}); err != nil {
			return fmt.Errorf("keep %s's proxy from starting again: %w", m.Title(), err)
		}
	}
	if err := m.Docker.StopContainer(ctx, old.ID, stopTimeout); err != nil {
		return fmt.Errorf("stop %s's proxy: %w", m.Title(), err)
	}
	m.Log.Info("the other platform's proxy stopped", "platform", m.Platform.ID)
	return nil
}

// StartOld starts the other platform's proxy as it was.
func (m *Manager) StartOld(ctx context.Context) error {
	list, err := m.Docker.ListAllContainers(ctx)
	if err != nil {
		return err
	}
	old := m.proxy(list)
	if old == nil {
		return fmt.Errorf("%s's proxy is not on this server any more", m.Title())
	}
	m.mu.Lock()
	policy := m.state.Restart
	m.mu.Unlock()
	if policy != "" {
		if err := m.Docker.SetRestartPolicy(ctx, old.ID, docker.RestartPolicy{Name: policy}); err != nil {
			return err
		}
	}
	if old.Running() {
		return nil
	}
	if err := m.Docker.StartContainer(ctx, old.ID); err != nil {
		return fmt.Errorf("start %s's proxy: %w", m.Title(), err)
	}
	m.Log.Info("the other platform's proxy started", "platform", m.Platform.ID)
	return nil
}

// Settled ends a step: Slipway has the ports, or does not. err is why the
// step failed.
func (m *Manager) Settled(ports bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state.Ports = ports
	if saveErr := m.save(); saveErr != nil {
		m.Log.Error("who has the ports is not remembered", "err", saveErr)
	}
	m.step, m.checked, m.arrived = Stay, time.Time{}, nil
	if m.done != nil {
		m.done <- err
		m.done = nil
	}
}

var ruleRe = regexp.MustCompile(`\bHost\(([^)]*)\)`)
var nameRe = regexp.MustCompile("[`\"']([A-Za-z0-9._-]+)[\\\\`\"']")

// hostsIn are the domains a rule of Traefik names.
func hostsIn(text string) []string {
	var out []string
	for _, rule := range ruleRe.FindAllStringSubmatch(text, -1) {
		for _, n := range nameRe.FindAllStringSubmatch(rule[1], -1) {
			out = append(out, strings.ToLower(n[1]))
		}
	}
	return out
}

// claims are the domains the other platform's proxy answers itself: those in
// its files, and those in the labels of what runs there.
func (m *Manager) claims(ctx context.Context) (map[string]bool, error) {
	out := map[string]bool{}
	add := func(text string) {
		for _, h := range hostsIn(text) {
			out[h] = true
		}
	}
	dir := m.path(m.Platform.Dir)
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read the folder of %s's proxy: %w", m.Title(), err)
	}
	for _, f := range files {
		ext := strings.ToLower(filepath.Ext(f.Name()))
		if f.IsDir() || f.Name() == fileName || ext != ".yml" && ext != ".yaml" && ext != ".toml" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, f.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue // it went meanwhile
		}
		if err != nil {
			return nil, fmt.Errorf("read a file of %s's proxy: %w", m.Title(), err)
		}
		add(string(raw))
	}
	labels := func(l map[string]string) {
		for k, v := range l {
			if strings.HasPrefix(k, "traefik.http.routers.") && strings.HasSuffix(k, ".rule") {
				add(v)
			}
		}
	}
	list, err := m.Docker.ListAllContainers(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range list {
		if c.Running() {
			labels(c.Labels)
		}
	}
	services, err := m.Docker.SwarmServices(ctx)
	if err != nil {
		return nil, err
	}
	for _, s := range services {
		labels(s.Spec.Labels)
	}
	return out, nil
}

// Publish has the other proxy hand on the requests for Slipway's domains:
// those it does not answer itself, and those that were switched although it
// does. It returns how the server does.
func (m *Manager) Publish(ctx context.Context, plan Plan, domains, switched []string) *agentv1.BesideStatus {
	st := &agentv1.BesideStatus{Platform: m.Platform.ID, Ports: !plan.Beside}
	if !plan.Beside {
		// The other proxy does not run: should it, it has nothing of ours.
		m.drop()
		// What only the other platform has, nobody reaches now.
		if claimed, err := m.claims(ctx); err == nil {
			for d := range claimed {
				if len(st.Others) < maxListed && !slices.ContainsFunc(domains, func(o string) bool { return strings.EqualFold(o, d) }) {
					st.Others = append(st.Others, d)
				}
			}
			slices.Sort(st.Others)
		}
		return st
	}
	claimed, err := m.claims(ctx)
	if err != nil {
		// Better the file as it is than a domain taken by mistake.
		st.Message = err.Error()
		return st
	}
	var here []string
	for _, d := range domains {
		d = strings.ToLower(d)
		if claimed[d] && !slices.ContainsFunc(switched, func(s string) bool { return strings.EqualFold(s, d) }) {
			st.There = append(st.There, d)
		} else {
			here = append(here, d)
		}
	}
	for d := range claimed {
		if !slices.Contains(st.There, d) && !slices.Contains(here, d) {
			st.Others = append(st.Others, d)
		}
	}
	slices.Sort(here)
	slices.Sort(st.There)
	slices.Sort(st.Others)
	here = slices.Compact(here)
	st.Here = here[:min(len(here), maxListed)]
	st.There, st.Others = st.There[:min(len(st.There), maxListed)], st.Others[:min(len(st.Others), maxListed)]
	if plan.Network == "" {
		st.Message = m.Title() + "'s proxy does not run, so nobody reaches Slipway"
		return st
	}
	if err := m.write(render(m.Platform, plan.Alias, here)); err != nil {
		st.Message = err.Error()
		return st
	}
	m.check(ctx, here, st)
	return st
}

func (m *Manager) write(content []byte) error {
	if len(content) == 0 {
		m.drop()
		return nil
	}
	file := filepath.Join(m.path(m.Platform.Dir), fileName)
	if cur, err := os.ReadFile(file); err == nil && string(cur) == string(content) {
		return nil
	}
	if err := fileutil.WriteAtomic(file, content, 0o644); err != nil {
		return fmt.Errorf("write to the folder of %s's proxy: %w", m.Title(), err)
	}
	m.mu.Lock()
	m.wrote, m.checked = m.Now(), time.Time{}
	m.mu.Unlock()
	return nil
}

func (m *Manager) drop() {
	if err := os.Remove(filepath.Join(m.path(m.Platform.Dir), fileName)); err != nil && !errors.Is(err, os.ErrNotExist) {
		m.Log.Warn("Slipway's file is still in the other proxy's folder", "err", err)
	}
}
