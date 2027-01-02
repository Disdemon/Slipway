// Package beside lets DokForge share a server with another platform, whose
// proxy has ports 80 and 443. That proxy hands the requests for DokForge's
// domains on, because of one file DokForge writes into the folder it watches.
// Nothing else of the other platform is changed until someone has DokForge take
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
	"slices"
	"strings"
	"sync"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/fileutil"
)

// Platform is one DokForge can run beside.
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
	// Core is the platform itself, a container or a swarm service. While it
	// is there, its proxy may be back any moment.
	Core string
	// Parts are the other containers and swarm services of the platform
	// itself, and Units its systemd units.
	Parts, Units []string
	// Images are the repositories of the platform's own images, wherever it
	// gets them from.
	Images []string
	// Folder is where it keeps its settings and the files of its apps.
	// Deployed are the folders in it that have one for each Compose file.
	Folder   string
	Deployed []string
	// Label is on every container it starts, if it marks them.
	Label string
	// Key is the comment of the SSH key with which it signs in to the server
	// that it runs on, if it does.
	Key string
	// Swarm is that it made the server a swarm.
	Swarm bool
}

// Platforms are those DokForge can run beside.
var Platforms = []Platform{
	{ID: "dokploy", Title: "Dokploy", Proxy: "dokploy-traefik", Dir: "/etc/dokploy/traefik/dynamic", Certificates: "/etc/dokploy/traefik/dynamic/acme.json",
		Networks: []string{"dokploy-network"}, HTTP: "web", HTTPS: "websecure", Resolver: "letsencrypt", Core: "dokploy",
		Parts: []string{"dokploy-postgres", "dokploy-redis", "dokploy-monitoring", "dokploy-traefik-previous", "dokploy-traefik-next"},
		Units: []string{"dokploy-traefik.timer", "dokploy-traefik.service"}, Images: []string{"dokploy/dokploy", "dokploy/monitoring"}, Folder: "/etc/dokploy", Deployed: []string{"/etc/dokploy/compose"}, Swarm: true},
	{ID: "coolify", Title: "Coolify", Proxy: "coolify-proxy", Dir: "/data/coolify/proxy/dynamic", Certificates: "/data/coolify/proxy/acme.json",
		Networks: []string{"coolify", "coolify-overlay"}, HTTP: "http", HTTPS: "https", Resolver: "letsencrypt", Core: "coolify",
		Parts: []string{"coolify-db", "coolify-redis", "coolify-realtime", "coolify-sentinel", "coolify-log-drain",
			"coolify-proxy-logrotate", "coolify-proxy-error-pages"},
		Images: []string{"coollabsio/coolify", "coollabsio/coolify-helper", "coollabsio/coolify-realtime", "coollabsio/sentinel"},
		Folder: "/data/coolify", Deployed: []string{"/data/coolify/applications", "/data/coolify/services", "/data/coolify/databases"}, Label: "coolify.managed", Key: "coolify"},
}

const (
	// fileName is the one file DokForge writes on the other platform's side.
	fileName = "dokforge.yml"
	// goneAfter is how long the other proxy may be missing before DokForge
	// takes the ports by itself: by then the platform was removed.
	goneAfter = 5 * time.Minute
	// giveUp is how often the other proxy may fail to start before DokForge
	// keeps the ports, so that at least someone has them.
	giveUp = 10
	// stopWait is how long a swarm may take to stop it.
	stopWait = time.Minute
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
	ContainerChanges(ctx context.Context, id string) ([]string, error)
	SetRestartPolicy(ctx context.Context, id string, p docker.RestartPolicy) error
	ContainerSpec(ctx context.Context, id string) (json.RawMessage, error)
	Recreate(ctx context.Context, spec json.RawMessage) (string, error)
	Reattach(ctx context.Context, id string, spec json.RawMessage) error
	GetVolume(ctx context.Context, name string) (docker.Volume, error)
	ScaleSwarmService(ctx context.Context, id string, replicas uint64) error
	SwarmServiceAway(ctx context.Context, id string) (bool, error)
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
	// DokForge's by there. Empty while the other one does not run.
	Network, Alias string
	// Gateways are addresses of the server that a visitor may seem to come
	// from: they are nobody's.
	Gateways []string
	Step     Step
}

// saved is what a Manager remembers.
type saved struct {
	// Platform is the other one's ID.
	Platform string `json:"platform,omitempty"`
	// Ports is that DokForge has them.
	Ports bool `json:"ports"`
	// Changing is that the ports are changing hands. An agent that finds it
	// when it starts was stopped halfway, when nobody may have them.
	Changing bool `json:"changing,omitempty"`
	// Restart is the other proxy's own restart policy, while it is stopped,
	// and Proxy what it was made with: some clean-ups delete what is stopped,
	// Dokploy's nightly one among them.
	Restart string          `json:"restart,omitempty"`
	Proxy   json.RawMessage `json:"proxy,omitempty"`
	// Folders are where the old apps' files are, by app and then by folder:
	// an app that was stopped has no container to ask.
	Folders map[string]map[string]docker.Mount `json:"folders,omitempty"`
	// Replicas is how many of it ran, if it is a swarm service.
	Replicas uint64 `json:"replicas,omitempty"`
	// Theirs are the domains it had at any time.
	Theirs []string `json:"theirs,omitempty"`
	// OffAt is since when the other platform is turned off, and Stopped what
	// ran until then. Failed is why the last thing done to it did not work.
	OffAt   time.Time `json:"off_at,omitzero"`
	Stopped []stopped `json:"stopped,omitempty"`
	Failed  string    `json:"failed,omitempty"`
	// Halted are single apps that are stopped because they moved here, or are
	// moving.
	Halted []halted `json:"halted,omitempty"`
	// Volumes and Outside are the volumes and folders of what was deleted,
	// Services the names of its swarm services, and Projects those of its apps.
	Volumes  []string `json:"volumes,omitempty"`
	Services []string `json:"services,omitempty"`
	Projects []string `json:"projects,omitempty"`
	Outside  []string `json:"outside,omitempty"`
	// Gone is that it was deleted, and Kept what was left.
	Gone bool     `json:"gone,omitempty"`
	Kept []string `json:"kept,omitempty"`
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
	// Secure protects the data of the halted apps from a clean-up, and returns
	// once it is. It is called before an app stops.
	Secure func(ctx context.Context) error
	// Probe asks for a domain through the other proxy.
	Probe func(ctx context.Context, domain, path string) (Answer, error)
	Log   *slog.Logger
	Now   func() time.Time
	// Steady is how long the other proxy is watched before it counts as
	// running.
	Steady time.Duration

	token string

	// turns has a lock for each app that is stopped or started: one waits for
	// the other. It is taken before mu.
	turns sync.Map

	mu      sync.Mutex
	state   saved
	step    Step
	done    chan error
	goneAt  time.Time
	wrote   time.Time // when the file last changed
	checked time.Time
	busy    bool
	arrived map[string]Answer
	doing   string // to the other platform: off, on or delete
	turned  bool   // on, for the command on the server
	tries   int    // how often the ports could not be given back
}

// New returns a Manager for a platform by its ID, with what it remembers.
func New(platform string, d Docker, nodeID, file string, log *slog.Logger) (*Manager, error) {
	i := slices.IndexFunc(Platforms, func(p Platform) bool { return p.ID == platform })
	if i < 0 {
		return nil, fmt.Errorf("DokForge cannot run beside %q, only beside dokploy or coolify", platform)
	}
	m := &Manager{Platform: Platforms[i], Docker: d, NodeID: nodeID, File: file, Log: log, Now: time.Now, Steady: stopTimeout + 5*time.Second}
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
	if m.state.Changing {
		// Whoever had them, the other one gets them: it has the most sites,
		// and giving them back works from wherever it stopped.
		log.Warn("the agent stopped while the ports changed hands, so the other platform gets them back", "platform", platform)
		m.step = Back
	}
	return m, nil
}

// Token is what the edge proxy answers a check with.
func (m *Manager) Token() string { return m.token }

// Title is the platform's name.
func (m *Manager) Title() string { return m.Platform.Title }

func (m *Manager) save() error {
	m.state.Platform = m.Platform.ID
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
	return "dokforge-edge-" + id[max(0, len(id)-8):]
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
	m.asked(ctx)
	m.mu.Lock()
	step, ports, gone := m.step, m.state.Ports, m.state.Gone
	m.mu.Unlock()
	if gone {
		return Plan{}, nil
	}
	list, err := m.Docker.ListAllContainers(ctx)
	if err != nil {
		return Plan{}, fmt.Errorf("look for %s's proxy: %w", m.Title(), err)
	}
	old := m.proxy(list)
	if ports && step != Back {
		// Something may have started it: the platform itself, which tries
		// every minute, or Docker with the server. It would take the ports
		// the next time DokForge's proxy is replaced, or has them already.
		if old != nil && old.Running() {
			m.Log.Warn("the other platform's proxy started although DokForge has the ports: stopping it", "platform", m.Platform.ID)
			if err := m.StopOld(ctx); err != nil {
				m.Log.Warn("the other platform's proxy still runs", "err", err)
			}
		}
		return Plan{}, nil
	}
	out := Plan{Beside: step != Take, Alias: m.alias(), Step: step}
	m.mu.Lock()
	switch {
	case old != nil:
		m.goneAt = time.Time{}
	case step != Stay:
	case m.goneAt.IsZero():
		m.goneAt = m.Now()
	case m.Now().Sub(m.goneAt) > goneAfter && !m.platformThere(ctx, list):
		m.Log.Info("the other platform's proxy is gone, so the ports are taken over", "platform", m.Platform.ID)
		m.goneAt = m.Now() // should that fail, it is tried again as much later
		m.step, out.Step, out.Beside = Take, Take, false
		m.state.Changing = true
		if err := m.save(); err != nil {
			m.Log.Error("that the ports change hands is not remembered", "err", err)
		}
	}
	m.mu.Unlock()
	if old == nil {
		return out, nil
	}
	out.Network = m.network(*old)
	out.Gateways = m.gateways(ctx, *old)
	return out, nil
}

// platformThere reports whether the other platform itself is on the server,
// running or not. If that cannot be said, it is.
func (m *Manager) platformThere(ctx context.Context, list []docker.Container) bool {
	for _, c := range list {
		if c.Name() == m.Platform.Core || c.Labels[swarmService] == m.Platform.Core {
			return true
		}
	}
	services, err := m.Docker.SwarmServices(ctx)
	return err != nil || slices.ContainsFunc(services, func(s docker.SwarmService) bool { return s.Spec.Name == m.Platform.Core })
}

// network is the one of the other proxy's networks that DokForge's joins.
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
	done := make(chan error, 1)
	if err := m.begins(ctx, back, done); err != nil {
		return err
	}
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

// begins has the next pass take the ports over or give them back, if that can
// work. done gets how it went.
func (m *Manager) begins(ctx context.Context, back bool, done chan error) error {
	svc, err := m.service(ctx)
	if err != nil {
		return err
	}
	list, err := m.Docker.ListAllContainers(ctx)
	if err != nil {
		return err
	}
	old := m.proxy(list)
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case m.step != Stay:
		return errors.New("the ports are changing hands already")
	case m.moving():
		return errors.New("an app is moving over right now")
	case m.state.Gone:
		return errors.New(m.Title() + " is gone")
	case back && (m.doing != "" || !m.state.OffAt.IsZero()):
		return fmt.Errorf("%s is turned off, so its proxy would reach nothing. Turn it on again first", m.Title())
	case m.state.Ports && !back:
		return errors.New("DokForge has the ports already")
	case !m.state.Ports && back:
		return fmt.Errorf("%s has the ports already", m.Title())
	case back && old == nil && m.state.Proxy == nil && (svc == nil || m.state.Replicas == 0):
		return fmt.Errorf("%s's proxy is not on this server any more, so nothing would take the ports", m.Title())
	case !back && svc != nil && (svc.Spec.Mode.Replicated == nil || svc.Spec.Mode.Replicated.Replicas > 1):
		return fmt.Errorf("%s runs its proxy on several servers at once, so DokForge cannot stop it on this one alone. Stop it first, on the server: docker service scale %s=0", m.Title(), svc.Spec.Name)
	}
	// Before anything stops: should the agent, it knows what to put right.
	m.state.Changing = true
	if err := m.save(); err != nil {
		m.state.Changing = false
		return fmt.Errorf("remember that the ports change hands: %w", err)
	}
	m.step, m.done, m.tries = Take, done, 0
	if back {
		m.step = Back
	}
	return nil
}

// service is the swarm service that runs the other proxy, as it did on servers
// set up long ago; nil where a plain container does.
func (m *Manager) service(ctx context.Context) (*docker.SwarmService, error) {
	services, err := m.Docker.SwarmServices(ctx)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(services, func(s docker.SwarmService) bool { return s.Spec.Name == m.Platform.Proxy })
	if i < 0 {
		return nil, nil
	}
	return &services[i], nil
}

// spec is what the other proxy was made with, if that is known.
func (m *Manager) spec() json.RawMessage {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state.Proxy
}

// StopOld stops the other platform's proxy, also for when the server starts
// again.
func (m *Manager) StopOld(ctx context.Context) error {
	svc, err := m.service(ctx)
	if err != nil {
		return err
	}
	if svc != nil && svc.Spec.Mode.Replicated != nil && svc.Spec.Mode.Replicated.Replicas > 0 {
		m.mu.Lock()
		m.state.Replicas = svc.Spec.Mode.Replicated.Replicas
		err := m.save()
		m.mu.Unlock()
		if err != nil {
			return err
		}
		if err := m.Docker.ScaleSwarmService(ctx, svc.ID, 0); err != nil {
			return fmt.Errorf("stop %s's proxy: %w", m.Title(), err)
		}
	}
	for end := time.Now().Add(stopWait); ; {
		list, err := m.Docker.ListAllContainers(ctx)
		if err != nil {
			return err
		}
		old := m.proxy(list)
		switch {
		case old == nil:
			return nil
		case old.Labels[swarmService] == "":
			return m.stopContainer(ctx, *old)
		case !old.Running():
			return nil
		case time.Now().After(end):
			return fmt.Errorf("%s's proxy does not stop", m.Title())
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func (m *Manager) stopContainer(ctx context.Context, old docker.Container) error {
	d, err := m.Docker.InspectContainer(ctx, old.ID)
	if err != nil {
		return err
	}
	spec, err := m.Docker.ContainerSpec(ctx, old.ID)
	if err != nil {
		return err
	}
	m.mu.Lock()
	if p := d.HostConfig.RestartPolicy.Name; p != "" && p != "no" {
		m.state.Restart = p
	}
	m.state.Proxy = spec
	err = m.save()
	m.mu.Unlock()
	if err != nil {
		return err
	}
	if err := m.Docker.SetRestartPolicy(ctx, old.ID, docker.RestartPolicy{Name: "no"}); err != nil {
		return fmt.Errorf("keep %s's proxy from starting again: %w", m.Title(), err)
	}
	if err := m.Docker.StopContainer(ctx, old.ID, stopTimeout); err != nil {
		return fmt.Errorf("stop %s's proxy: %w", m.Title(), err)
	}
	m.Log.Info("the other platform's proxy stopped", "platform", m.Platform.ID)
	return nil
}

// StartOld starts the other platform's proxy as it was.
func (m *Manager) StartOld(ctx context.Context) error {
	svc, err := m.service(ctx)
	if err != nil {
		return err
	}
	m.mu.Lock()
	policy, spec, replicas := m.state.Restart, m.state.Proxy, m.state.Replicas
	m.mu.Unlock()
	if svc != nil && replicas > 0 {
		if err := m.Docker.ScaleSwarmService(ctx, svc.ID, replicas); err != nil {
			return fmt.Errorf("start %s's proxy: %w", m.Title(), err)
		}
		return nil
	}
	list, err := m.Docker.ListAllContainers(ctx)
	if err != nil {
		return err
	}
	old := m.proxy(list)
	if old == nil {
		if spec == nil {
			return fmt.Errorf("%s's proxy is not on this server any more", m.Title())
		}
		id, err := m.Docker.Recreate(ctx, spec)
		if err != nil {
			return fmt.Errorf("%s's proxy was deleted, and making it again failed: %w", m.Title(), err)
		}
		m.Log.Info("the other platform's proxy was deleted, so it was made again", "platform", m.Platform.ID)
		old, spec = &docker.Container{ID: id, State: "created"}, nil
	}
	if policy != "" {
		if err := m.Docker.SetRestartPolicy(ctx, old.ID, docker.RestartPolicy{Name: policy}); err != nil {
			return err
		}
	}
	if old.Running() {
		if stays, err := m.staysUp(ctx, old.ID); err != nil || stays {
			return err
		}
	}
	// Coolify's clean-up leaves its proxy, but deletes the networks that only
	// the stopped one was on, such as those of apps that moved over.
	if spec != nil {
		if err := m.Docker.Reattach(ctx, old.ID, spec); err != nil {
			return fmt.Errorf("start %s's proxy: %w", m.Title(), err)
		}
	}
	if err := m.Docker.StartContainer(ctx, old.ID); err != nil {
		return fmt.Errorf("start %s's proxy: %w", m.Title(), err)
	}
	m.Log.Info("the other platform's proxy started", "platform", m.Platform.ID)
	return nil
}

// staysUp watches a proxy that runs. Docker may be stopping it still, for an
// agent that was itself stopped after asking for that, and nobody would have
// the ports once it did.
func (m *Manager) staysUp(ctx context.Context, id string) (bool, error) {
	for end := time.Now().Add(m.Steady); ; {
		list, err := m.Docker.ListAllContainers(ctx)
		if err != nil {
			return false, err
		}
		if !slices.ContainsFunc(list, func(c docker.Container) bool { return c.ID == id && c.Running() }) {
			return false, nil
		}
		if time.Now().After(end) {
			return true, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// Failed ends a step that did not work, because of err. undone is why what it
// had changed could not be put back, if it could not.
func (m *Manager) Failed(take bool, err, undone error) {
	m.mu.Lock()
	ports := m.state.Ports
	m.tries++
	again := m.tries < giveUp
	if take && undone == nil {
		m.mu.Unlock()
		m.Settled(false, err)
		return
	}
	if !take && (ports || !again) {
		// DokForge had them and takes them again. Or the other proxy does not
		// start at all: better DokForge than nobody.
		m.mu.Unlock()
		m.Settled(true, err)
		return
	}
	// Nobody may have them. It stays remembered, and the next pass, of this
	// agent or the next one, starts the other proxy again.
	m.step = Back
	done := m.done
	m.done = nil
	m.mu.Unlock()
	m.Log.Warn("the other platform's proxy does not have its ports back yet", "platform", m.Platform.ID, "err", errors.Join(err, undone))
	if done != nil {
		done <- err
	}
}

// Settled ends a step: DokForge has the ports, or does not. err is why the
// step failed.
func (m *Manager) Settled(ports bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state.Ports, m.state.Changing = ports, false
	if saveErr := m.save(); saveErr != nil {
		m.Log.Error("who has the ports is not remembered", "err", saveErr)
	}
	m.step, m.checked, m.arrived = Stay, time.Time{}, nil
	m.tries = 0
	if m.done != nil {
		m.done <- err
		m.done = nil
	}
}

// Publish has the other proxy hand on the requests for DokForge's domains:
// those it does not answer itself, and those that were switched although it
// does. paths are those of a domain that DokForge has an app of its own for. It
// returns how the server does.
func (m *Manager) Publish(ctx context.Context, plan Plan, domains []string, paths map[string][]string, switched []string) *agentv1.BesideStatus {
	m.mu.Lock()
	gone, off, kept := m.state.Gone, !m.state.OffAt.IsZero(), slices.Clone(m.state.Kept)
	m.mu.Unlock()
	if gone {
		return &agentv1.BesideStatus{Platform: m.Platform.ID, Ports: true, Gone: true, Kept: kept[:min(len(kept), maxListed)]}
	}
	st := &agentv1.BesideStatus{Platform: m.Platform.ID, Ports: !plan.Beside, Off: off}
	old, err := m.theirs(ctx)
	if err != nil {
		if plan.Beside {
			// Better the file as it is than a domain taken by mistake.
			st.Message = err.Error()
		}
		return st
	}
	mine := make([]string, 0, len(domains))
	for _, d := range domains {
		mine = append(mine, strings.ToLower(d))
	}
	slices.Sort(mine)
	mine = slices.Compact(mine)
	known := m.remember(old.hosts())
	var here []string
	for _, d := range mine {
		if plan.Beside && (known[d] || old.has(d)) && !slices.ContainsFunc(switched, func(s string) bool { return strings.EqualFold(s, d) }) {
			st.There = append(st.There, d)
		} else {
			here = append(here, d)
		}
		st.LostPaths = append(st.LostPaths, old.paths(d, paths[d])...)
		if old.plain(d) {
			st.PlainHttp = append(st.PlainHttp, d)
		}
	}
	// What only the other platform has, nobody reaches once DokForge has the
	// ports.
	for _, d := range old.hosts() {
		if !slices.Contains(mine, d) {
			st.Others = append(st.Others, d)
		}
	}
	for _, r := range old.routes {
		for _, re := range r.match {
			st.AlsoLost = append(st.AlsoLost, "domains like "+strings.TrimPrefix(re.String(), "(?i)"))
		}
	}
	for _, more := range old.more {
		st.AlsoLost = append(st.AlsoLost, more)
	}
	for _, list := range []*[]string{&st.There, &st.Others, &st.LostPaths, &st.PlainHttp, &st.AlsoLost} {
		*list = (*list)[:min(len(*list), maxListed)]
	}
	if !plan.Beside {
		// The other proxy does not run: should it, it has nothing of ours.
		m.drop()
		return st
	}
	st.Here = here[:min(len(here), maxListed)]
	st.NewCertificates = m.withoutCertificate(mine)
	st.NewCertificates = st.NewCertificates[:min(len(st.NewCertificates), maxListed)]
	if plan.Network == "" {
		st.Message = m.Title() + "'s proxy does not run, so nobody reaches DokForge"
		return st
	}
	if err := m.write(render(m.Platform, plan.Alias, here, old.plain)); err != nil {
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
	if cur, err := readTheirs(file); err == nil && string(cur) == string(content) {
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
		m.Log.Warn("DokForge's file is still in the other proxy's folder", "err", err)
	}
}
