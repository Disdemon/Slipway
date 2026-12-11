package reconcile

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/docker"
	"github.com/Disdemon/Slipway/internal/fileutil"
	"github.com/Disdemon/Slipway/internal/proxy"
	"github.com/Disdemon/Slipway/internal/workload"
)

// LabelProxy marks the edge proxy container with its node ID. It is not a
// workload, so the workload reconciler never sees it.
const LabelProxy = "slipway.proxy"

// Defaults for the edge proxy. See docs/adr/0005-edge-proxy-and-tls.md.
const (
	DefaultProxyImage   = "caddy:2.10.2"
	DefaultProxyName    = "slipway-proxy"
	DefaultProxyVolume  = "slipway-proxy-data"
	DefaultProxyNetwork = "slipway"
)

// proxyMount is where the agent's proxy directory appears in the container.
const proxyMount = "/run/slipway"

// dashboardMount is where the directory of slipd's socket appears in the
// container, on the control plane's own node.
const dashboardMount = "/run/slipd"

// DashboardRoute serves slipd's dashboard and API at a domain, through the
// Unix socket slipd listens on (docs/adr/0015-install.md). Containers cannot
// reach the socket: only the proxy has its directory mounted.
type DashboardRoute struct {
	Domain string
	// Socket is the socket's path on the host.
	Socket string
}

// ConfigLoader loads a Caddy configuration. *proxy.Admin implements it.
type ConfigLoader interface {
	Load(ctx context.Context, config []byte) error
}

// Proxy runs the node's Caddy edge proxy and keeps its routes current.
type Proxy struct {
	Runtime Runtime
	NodeID  string
	Desired func() Desired
	// Dir is a directory on the host, only open to the agent, for Caddy's
	// configuration file and admin socket.
	Dir string
	// Image, Name, Volume and Network default to the Default* constants.
	Image   string
	Name    string
	Volume  string
	Network string
	// HTTPPort and HTTPSPort are the host ports published; 80 and 443 when 0.
	HTTPPort  int
	HTTPSPort int
	// Serving, if set, names the container serving a workload, which routes
	// dial; "" leaves the workload's domains out. Without it, routes dial the
	// workload's network alias.
	Serving func(workload string) string
	// Admin loads configurations; by default the admin socket in Dir.
	Admin ConfigLoader
	// Dashboard, if set, routes a domain to slipd on this node.
	Dashboard *DashboardRoute
	// OnStatus, if set, receives the proxy's status after every pass.
	OnStatus    func(*agentv1.ProxyStatus)
	Log         *slog.Logger
	PullTimeout time.Duration
	// LoadTimeout bounds waiting for a new proxy's admin socket.
	LoadTimeout time.Duration

	loaded     []byte // the configuration Caddy last accepted
	loadedInto string // the container it was loaded into
}

func (p *Proxy) defaults() {
	if p.Image == "" {
		p.Image = DefaultProxyImage
	}
	if p.Name == "" {
		p.Name = DefaultProxyName
	}
	if p.Volume == "" {
		p.Volume = DefaultProxyVolume
	}
	if p.Network == "" {
		p.Network = DefaultProxyNetwork
	}
	if p.HTTPPort == 0 {
		p.HTTPPort = 80
	}
	if p.HTTPSPort == 0 {
		p.HTTPSPort = 443
	}
	if p.Admin == nil {
		p.Admin = proxy.NewAdmin(filepath.Join(p.Dir, "admin.sock"))
	}
	if p.LoadTimeout == 0 {
		p.LoadTimeout = 30 * time.Second
	}
	if p.Log == nil {
		p.Log = slog.Default()
	}
}

// Reconcile makes one pass: the proxy container exists and runs, and Caddy
// has the routes of the current desired state.
func (p *Proxy) Reconcile(ctx context.Context) error {
	p.defaults()
	desired := p.Desired()
	if !desired.Known {
		return nil
	}
	st, err := p.reconcile(ctx, desired)
	if err != nil {
		st = &agentv1.ProxyStatus{State: agentv1.WorkloadState_WORKLOAD_STATE_FAILED, Message: err.Error()}
		err = fmt.Errorf("edge proxy: %w", err)
	}
	if p.OnStatus != nil {
		p.OnStatus(st)
	}
	return err
}

func (p *Proxy) reconcile(ctx context.Context, desired Desired) (*agentv1.ProxyStatus, error) {
	routes := make([]proxy.Route, 0, len(desired.Routes)+1)
	if d := p.Dashboard; d != nil {
		routes = append(routes, proxy.Route{Domain: d.Domain, Upstream: "unix/" + dashboardMount + "/" + filepath.Base(d.Socket)})
		// The socket's directory must exist before Docker can mount it.
		if err := os.MkdirAll(filepath.Dir(d.Socket), 0o700); err != nil {
			return nil, err
		}
	}
	for _, r := range desired.Routes {
		// The dashboard's domain is never a service's.
		if p.Dashboard != nil && strings.EqualFold(r.GetDomain(), p.Dashboard.Domain) {
			continue
		}
		host := r.GetWorkload()
		if p.Serving != nil {
			// Only a container that passed its health check gets traffic.
			// Until one has, the domain answers 404.
			if host = p.Serving(r.GetWorkload()); host == "" {
				continue
			}
		}
		routes = append(routes, proxy.Route{Domain: r.GetDomain(), Upstream: proxy.Upstream(host, r.GetPort())})
	}
	config, err := proxy.Config(routes, proxy.Options{
		AdminSocket: proxyMount + "/admin.sock",
		ACMEEmail:   desired.ACMEEmail,
	})
	if err != nil {
		return nil, err
	}

	// The file is what Caddy loads when it starts, so a restarted proxy has
	// the latest routes even without the agent.
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(p.Dir, 0o700); err != nil {
		return nil, err
	}
	file := filepath.Join(p.Dir, "caddy.json")
	if old, err := os.ReadFile(file); err != nil || !bytes.Equal(old, config) {
		if err := fileutil.WriteAtomic(file, config, 0o644); err != nil {
			return nil, err
		}
	}

	if err := p.Runtime.EnsureNetwork(ctx, p.Network, map[string]string{LabelManaged: "true"}); err != nil {
		return nil, err
	}
	id, started, err := p.ensureContainer(ctx)
	if err != nil {
		return nil, err
	}
	if err := p.joinMeshNetworks(ctx, id, desired.Mesh); err != nil {
		return nil, err
	}

	// A proxy started in this pass reads caddy.json itself, but loading
	// through the socket also confirms that Caddy came up.
	if started || id != p.loadedInto || !bytes.Equal(config, p.loaded) {
		if err := p.load(ctx, config, started); err != nil {
			return nil, err
		}
		p.loaded, p.loadedInto = config, id
		p.Log.Info("edge proxy configured", "routes", len(routes))
	}
	return &agentv1.ProxyStatus{State: agentv1.WorkloadState_WORKLOAD_STATE_RUNNING}, nil
}

// load sends the configuration to Caddy, waiting for a proxy that was just
// started to open its admin socket.
func (p *Proxy) load(ctx context.Context, config []byte, justStarted bool) error {
	deadline := time.Now().Add(p.LoadTimeout)
	for {
		err := p.Admin.Load(ctx, config)
		if err == nil || !justStarted || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// ensureContainer makes sure the proxy container with the current settings
// runs, and returns its ID and whether it was (re)started in this pass.
func (p *Proxy) ensureContainer(ctx context.Context) (string, bool, error) {
	cfg := p.containerConfig()
	hash := cfg.Labels[LabelSpecHash]

	containers, err := p.Runtime.ListContainers(ctx, map[string]string{LabelManaged: "true", LabelProxy: p.NodeID})
	if err != nil {
		return "", false, fmt.Errorf("list containers: %w", err)
	}
	var keep *docker.Container
	var old []docker.Container
	for _, c := range containers {
		if c.Labels[LabelSpecHash] == hash && keep == nil {
			c := c
			keep = &c
		} else {
			old = append(old, c)
		}
	}
	// The old proxy holds ports 80 and 443, so it goes first.
	for _, c := range old {
		if err := p.Runtime.RemoveContainer(ctx, c.ID); err != nil {
			return "", false, fmt.Errorf("remove old proxy: %w", err)
		}
		p.Log.Info("old edge proxy removed", "container", short(c.ID))
	}

	if keep != nil {
		if keep.Running() {
			return keep.ID, false, nil
		}
		p.removeStaleSocket()
		if err := p.Runtime.StartContainer(ctx, keep.ID); err != nil {
			return "", false, fmt.Errorf("start proxy: %w", err)
		}
		p.Log.Info("edge proxy restarted", "container", short(keep.ID))
		return keep.ID, true, nil
	}

	if err := p.ensureImage(ctx); err != nil {
		return "", false, err
	}
	p.removeStaleSocket()
	id, err := p.Runtime.CreateContainer(ctx, p.Name, cfg)
	if err != nil {
		return "", false, err
	}
	if err := p.Runtime.StartContainer(ctx, id); err != nil {
		if rmErr := p.Runtime.RemoveContainer(ctx, id); rmErr != nil {
			p.Log.Warn("remove proxy that failed to start", "container", short(id), "err", rmErr)
		}
		return "", false, fmt.Errorf("start proxy: %w", err)
	}
	p.Log.Info("edge proxy started", "container", short(id), "image", p.Image)
	return id, true, nil
}

// removeStaleSocket deletes a socket left by a proxy that did not shut down
// cleanly, which would stop the new one from listening.
func (p *Proxy) removeStaleSocket() {
	if err := os.Remove(filepath.Join(p.Dir, "admin.sock")); err != nil && !errors.Is(err, os.ErrNotExist) {
		p.Log.Warn("remove old admin socket", "err", err)
	}
}

func (p *Proxy) ensureImage(ctx context.Context) error {
	image := workload.NormalizeImage(p.Image)
	ok, err := p.Runtime.ImageExists(ctx, image)
	if err != nil || ok {
		return err
	}
	pullCtx := ctx
	if p.PullTimeout > 0 {
		var cancel context.CancelFunc
		pullCtx, cancel = context.WithTimeout(ctx, p.PullTimeout)
		defer cancel()
	}
	p.Log.Info("pulling image", "image", image)
	if err := p.Runtime.PullImage(pullCtx, image); err != nil {
		return fmt.Errorf("pull %s: %w", image, err)
	}
	return nil
}

func (p *Proxy) containerConfig() docker.ContainerConfig {
	http, https := strconv.Itoa(p.HTTPPort), strconv.Itoa(p.HTTPSPort)
	cfg := docker.ContainerConfig{
		Image: workload.NormalizeImage(p.Image),
		Cmd:   []string{"caddy", "run", "--config", proxyMount + "/caddy.json"},
		Labels: map[string]string{
			LabelManaged: "true",
			LabelProxy:   p.NodeID,
		},
		ExposedPorts: map[string]struct{}{"80/tcp": {}, "443/tcp": {}, "443/udp": {}},
		HostConfig: docker.HostConfig{
			PortBindings: map[string][]docker.PortBinding{
				"80/tcp":  {{HostPort: http}},
				"443/tcp": {{HostPort: https}},
				"443/udp": {{HostPort: https}},
			},
			Mounts: []docker.Mount{
				{Type: "volume", Source: p.Volume, Target: "/data"},
				{Type: "bind", Source: p.Dir, Target: proxyMount},
			},
			RestartPolicy: docker.RestartPolicy{Name: "unless-stopped"},
			NetworkMode:   p.Network,
		},
	}
	if p.Dashboard != nil {
		cfg.HostConfig.Mounts = append(cfg.HostConfig.Mounts,
			docker.Mount{Type: "bind", Source: filepath.Dir(p.Dashboard.Socket), Target: dashboardMount})
	}
	raw, _ := json.Marshal(cfg)
	sum := sha256.Sum256(append([]byte("slipway.proxy.v1\n"), raw...))
	cfg.Labels[LabelSpecHash] = hex.EncodeToString(sum[:])
	return cfg
}

// joinMeshNetworks attaches the proxy to every environment's mesh network,
// where it reaches workloads by name, and detaches it from networks no longer
// wanted so they can be removed. See docs/adr/0016-mesh.md.
func (p *Proxy) joinMeshNetworks(ctx context.Context, id string, m *agentv1.Mesh) error {
	if m == nil {
		return nil
	}
	d, err := p.Runtime.InspectContainer(ctx, id)
	if err != nil {
		return fmt.Errorf("inspect proxy: %w", err)
	}
	wanted := map[string]bool{}
	for _, n := range m.GetNetworks() {
		wanted[n.GetName()] = true
		if _, ok := d.NetworkSettings.Networks[n.GetName()]; ok {
			continue
		}
		if err := p.Runtime.ConnectNetwork(ctx, n.GetName(), id, nil); err != nil {
			return err
		}
		p.Log.Info("edge proxy joined network", "network", n.GetName())
	}
	for name := range d.NetworkSettings.Networks {
		if strings.HasPrefix(name, meshNetworkPrefix) && !wanted[name] {
			if err := p.Runtime.DisconnectNetwork(ctx, name, id); err != nil {
				return err
			}
			p.Log.Info("edge proxy left network", "network", name)
		}
	}
	return nil
}

// meshNetworkPrefix starts the name of every environment's mesh network.
const meshNetworkPrefix = "slipway-"
