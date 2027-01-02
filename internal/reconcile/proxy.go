package reconcile

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/beside"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/fileutil"
	"github.com/Disdemon/DokForge/internal/mesh"
	"github.com/Disdemon/DokForge/internal/proxy"
	"github.com/Disdemon/DokForge/internal/workload"
)

// LabelProxy marks the edge proxy container with its node ID. It is not a
// workload, so the workload reconciler never sees it.
const LabelProxy = "dokforge.proxy"

// Defaults for the edge proxy. See docs/adr/0005-edge-proxy-and-tls.md.
const (
	DefaultProxyImage   = "caddy:2.11.9"
	DefaultProxyName    = "dokforge-proxy"
	DefaultProxyVolume  = workload.ProxyVolume
	DefaultProxyNetwork = "dokforge"
)

// AccessLogFile is the edge proxy's request log, in the proxy's directory.
const AccessLogFile = "access.log"

// proxyMount is where the agent's proxy directory appears in the container.
const proxyMount = "/run/dokforge"

// migrateSysctl makes the kernel hand the connections waiting on a
// listening socket that closes to another socket on the same port, instead
// of resetting them (Linux 5.14 and later). Caddy needs it: every
// configuration it loads binds a new SO_REUSEPORT socket on 80 and 443 and
// closes the old one, so without it a reload resets the connections that
// had reached the old socket but were not accepted yet, such as a client in
// the middle of its TLS handshake. The setting belongs to the proxy's own
// network namespace.
const migrateSysctl = "net.ipv4.tcp_migrate_req"

// kernelMigrates reports whether the kernel has migrateSysctl. A container
// asking for a setting the kernel lacks does not start, so an older kernel
// runs the proxy without it.
var kernelMigrates = func() bool {
	_, err := os.Stat("/proc/sys/" + strings.ReplaceAll(migrateSysctl, ".", "/"))
	return err == nil
}

// lookupSocket is the name, in the proxy's directory, of the socket the
// agent answers Caddy's lookups of each route's containers on.
const lookupSocket = "dns.sock"

// switchMargin is added to proxy.LookupRefresh when a switch waits for
// Caddy to look a route's containers up again.
const switchMargin = 500 * time.Millisecond

// dashboardMount is where the directory of dokd's socket appears in the
// container, on the control plane's own node.
const dashboardMount = "/run/dokd"

// DashboardRoute serves dokd's dashboard and API at a domain, through the
// Unix socket dokd listens on (docs/adr/0015-install.md). Containers cannot
// reach the socket: only the proxy has its directory mounted.
type DashboardRoute struct {
	Domain string
	// Socket is the socket's path on the host.
	Socket string
}

// LookupTable takes the addresses Caddy looks each route's upstreams up
// to. *proxy.Resolver implements it.
type LookupTable interface {
	Set(records map[string][]netip.Addr)
}

// ConfigLoader loads a Caddy configuration. *proxy.Admin implements it.
type ConfigLoader interface {
	Load(ctx context.Context, config []byte) error
	// Reload loads a configuration even if Caddy runs it already.
	Reload(ctx context.Context, config []byte) error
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
	// TunnelImage is the image of a tunnel to Cloudflare; DefaultTunnelImage
	// when empty.
	TunnelImage string
	// HTTPPort and HTTPSPort are the host ports published; 80 and 443 when 0.
	HTTPPort  int
	HTTPSPort int
	// Addresses are the host addresses the ports are published on; all of
	// them when empty. See ParseAddresses.
	Addresses []string
	// Serving, if set, names the container serving a workload; "" leaves
	// the workload's domains out. Caddy looks the serving containers'
	// addresses up from the agent (see Lookups), so a switch to another
	// container needs no reload. Without it, routes dial the workload's
	// network alias.
	Serving func(workload string) string
	// Site, if set, gives the website of a workload that no container serves.
	// See docs/adr/0121-sites-without-a-container.md.
	Site func(workload string) (proxy.Site, bool)
	// Lookups takes the addresses Caddy looks routes' upstreams up to; by
	// default a proxy.Resolver on a socket in Dir.
	Lookups LookupTable
	// Sleep, if set, takes the requests to workloads that may sleep, on
	// SleepSocket in Dir.
	Sleep *Sleeper
	// Admin loads configurations; by default the admin socket in Dir.
	Admin ConfigLoader
	// Dashboard, if set, routes a domain to dokd on this node.
	Dashboard *DashboardRoute
	// Beside, if set, is the other platform on this server, whose proxy may
	// have the ports. See docs/adr/0120-beside-another-platform.md.
	Beside *beside.Manager
	// Tracing says that the agent takes what apps record, on TraceSocket in
	// Dir. See docs/adr/0122-following-a-request.md.
	Tracing bool
	// OnStatus, if set, receives the proxy's status after every pass.
	OnStatus    func(*agentv1.ProxyStatus)
	Log         *slog.Logger
	PullTimeout time.Duration
	// LoadTimeout bounds waiting for a new proxy's admin socket.
	LoadTimeout time.Duration
	// SetRoutes, if set, makes the routes in the proxy's network namespace
	// (the process pid's) match: so it reaches the replicas on other
	// nodes. NetnsRoutes by default, which needs Linux.
	SetRoutes func(ctx context.Context, pid int, routes []NetRoute) error

	domains   atomic.Pointer[[]string] // what WatchDomains looks at
	startOver atomic.Bool              // Caddy should ask for its missing certificates again now

	loaded     []byte // the configuration Caddy last accepted
	loadedInto string // the container it was loaded into
	resolver   *proxy.Resolver
	fetches    map[string]*fetching  // images on their way, see fetch
	waiting    string                // why an older proxy still runs, if one does
	older      bool                  // an older proxy still runs
	plan       beside.Plan           // of this pass; without Beside, nobody else has the ports
	shared     *agentv1.BesideStatus // the last there was
}

func (p *Proxy) defaults() {
	if p.Log == nil {
		p.Log = slog.Default()
	}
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
	if p.Lookups == nil {
		p.resolver = &proxy.Resolver{Log: p.Log}
		p.Lookups = p.resolver
	}
	if p.LoadTimeout == 0 {
		p.LoadTimeout = 30 * time.Second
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
		st = &agentv1.ProxyStatus{State: agentv1.WorkloadState_WORKLOAD_STATE_FAILED, Message: err.Error(), Beside: p.shared}
		err = fmt.Errorf("edge proxy: %w", err)
	}
	if p.OnStatus != nil {
		p.OnStatus(st)
	}
	return err
}

// Switch moves traffic to the containers that serve now, as after a
// rollout's new container passed its health check, and returns once Caddy
// no longer sends new requests to the ones before: they may then go.
func (p *Proxy) Switch(ctx context.Context) error {
	if err := p.Reconcile(ctx); err != nil {
		return err
	}
	if p.Serving == nil {
		return nil // routes dial network aliases, which a reload moved
	}
	// Caddy keeps the addresses it looked up for proxy.LookupRefresh.
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(proxy.LookupRefresh + switchMargin):
		return nil
	}
}

// containerFiles is what bringCertificates needs of Docker.
type containerFiles interface {
	ExtractTo(ctx context.Context, containerID, dir string, r io.Reader) error
}

var _ containerFiles = (*docker.Client)(nil)

func (p *Proxy) reconcile(ctx context.Context, desired Desired) (*agentv1.ProxyStatus, error) {
	if p.Beside == nil {
		return p.converge(ctx, desired)
	}
	plan, err := p.Beside.Plan(ctx)
	if err != nil {
		return nil, err
	}
	p.plan = plan
	if plan.Step == beside.Stay {
		return p.converge(ctx, desired)
	}
	return p.changePorts(ctx, desired)
}

// undoTimeout is how long putting the other proxy back may take.
const undoTimeout = time.Minute

// changePorts makes a pass in which the ports go from one proxy to the other.
// If it fails, whoever had them gets them back.
func (p *Proxy) changePorts(ctx context.Context, desired Desired) (*agentv1.ProxyStatus, error) {
	take := p.plan.Step == beside.Take
	var st *agentv1.ProxyStatus
	var err error
	if take {
		p.bringCertificates(ctx, desired)
		if err = p.Beside.StopOld(ctx); err == nil {
			st, err = p.converge(ctx, desired)
		}
	} else {
		st, err = p.converge(ctx, desired)
	}
	if err == nil && p.older {
		err = errors.New("the edge proxy's image is still on its way; try again in a minute")
	}
	if err == nil && !take {
		err = p.Beside.StartOld(ctx)
	}
	if err == nil {
		p.Beside.Settled(take, nil)
		return st, nil
	}
	// The next pass, without a step, makes DokForge's own as it was. It must
	// let go of the ports first. That happens also when the agent is being
	// stopped, which may be why it failed.
	var undone error
	if take {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), undoTimeout)
		defer cancel()
		cs, listErr := p.Runtime.ListContainers(ctx, map[string]string{LabelManaged: "true", LabelProxy: p.NodeID})
		undone = listErr
		for _, c := range cs {
			undone = errors.Join(undone, p.Runtime.RemoveContainer(ctx, c.ID))
		}
		undone = errors.Join(undone, p.Beside.StartOld(ctx))
		err = errors.Join(err, undone)
	}
	p.Beside.Failed(take, err, undone)
	return nil, err
}

// bringCertificates gives the proxy the other one's certificates, for Caddy
// to find when it starts with the ports. Without them it gets its own, which
// takes a moment.
func (p *Proxy) bringCertificates(ctx context.Context, desired Desired) {
	to, ok := p.Runtime.(containerFiles)
	if !ok {
		return
	}
	var domains []string
	if p.Dashboard != nil {
		domains = append(append(domains, p.Dashboard.Domain), desired.StatusDomains...)
	}
	for _, r := range desired.Routes {
		domains = append(domains, r.GetDomain())
	}
	archive, n, err := p.Beside.Certificates(domains)
	if err != nil {
		p.Log.Warn("the other proxy's certificates stay behind", "err", err)
	}
	if err != nil || n == 0 {
		return
	}
	cs, err := p.Runtime.ListContainers(ctx, map[string]string{LabelManaged: "true", LabelProxy: p.NodeID})
	if err != nil || len(cs) == 0 {
		return
	}
	if err := to.ExtractTo(ctx, cs[0].ID, "/data", bytes.NewReader(archive)); err != nil {
		p.Log.Warn("the other proxy's certificates stay behind", "err", err)
		return
	}
	p.Log.Info("the other proxy's certificates came along", "certificates", n)
}

func (p *Proxy) converge(ctx context.Context, desired Desired) (*agentv1.ProxyStatus, error) {
	// Containers' addresses, for Caddy's lookups.
	var addrs map[string]netip.Addr
	if p.Serving != nil {
		var err error
		if addrs, err = p.containerAddrs(ctx, desired.Mesh); err != nil {
			return nil, err
		}
	}
	lookups := map[string][]netip.Addr{}
	routes := make([]proxy.Route, 0, len(desired.Routes)+1)
	if d := p.Dashboard; d != nil {
		routes = append(routes, proxy.Route{Domain: d.Domain, Upstream: "unix/" + dashboardMount + "/" + filepath.Base(d.Socket), NoAccessLog: true})
		// The socket's directory must exist before Docker can mount it.
		if err := os.MkdirAll(filepath.Dir(d.Socket), 0o700); err != nil {
			return nil, err
		}
		// Status pages are dokd's too (ADR-041).
		for _, domain := range desired.StatusDomains {
			if domain != "" && !strings.EqualFold(domain, d.Domain) {
				routes = append(routes, proxy.Route{Domain: strings.ToLower(domain), Upstream: "unix/" + dashboardMount + "/" + filepath.Base(d.Socket), NoAccessLog: true})
			}
		}
	}
	var sleepers []sleepRoute
	for _, r := range desired.Routes {
		// The dashboard's and status pages' domains are never a service's.
		if p.Dashboard != nil && (strings.EqualFold(r.GetDomain(), p.Dashboard.Domain) ||
			slices.ContainsFunc(desired.StatusDomains, func(d string) bool { return strings.EqualFold(d, r.GetDomain()) })) {
			continue
		}
		if s, route, ok := p.sleepRoute(r, desired, addrs); ok {
			sleepers = append(sleepers, s)
			routes = append(routes, throughCloudflare(withRules(route, r), r))
			continue
		}
		route, ok := p.upstreams(r, addrs, lookups)
		if !ok && answersAlone(r) {
			// Its maintenance page, redirects and paths need nothing running.
			route, ok = proxy.Route{Domain: r.GetDomain(), ACMEPeers: r.GetAcmePeers()}, true
		}
		if ok { // or else the domain answers 404 until something serves it
			routes = append(routes, throughCloudflare(withRules(route, r), r))
		}
	}
	// Who answers their paths, once every domain has its own addresses.
	for i := range routes {
		n := slices.IndexFunc(desired.Routes, func(r *agentv1.Route) bool { return r.GetDomain() == routes[i].Domain })
		if n < 0 || routes[i].NoAccessLog {
			continue
		}
		for _, x := range desired.Routes[n].GetPaths() {
			to, _ := p.upstreams(x.GetRoute(), addrs, lookups)
			routes[i].Paths = append(routes[i].Paths, proxy.Path{Path: x.GetPath(), Strip: x.GetStrip(), To: withRules(to, x.GetRoute())})
		}
	}
	var certs []proxy.Certificate
	for _, c := range desired.Certificates {
		certs = append(certs, proxy.Certificate{Names: c.GetNames(), CertPEM: c.GetCertPem(), KeyPEM: c.GetKeyPem()})
	}
	// An allowlist is only as good as knowing which addresses are Docker's
	// own, and those are the proxy container's.
	allows := slices.ContainsFunc(routes, hasAllowlist)
	var gateways []string
	if allows {
		var err error
		if gateways, err = p.gateways(ctx); err != nil {
			return nil, err
		}
	}
	var from []string
	if p.plan.Beside {
		var err error
		if from, err = p.networkOf(ctx, p.plan.Network); err != nil {
			return nil, err
		}
	}
	opts := proxy.Options{
		AdminSocket:    proxyMount + "/admin.sock",
		Resolver:       "unix/" + proxyMount + "/" + lookupSocket,
		ACMEEmail:      desired.ACMEEmail,
		Certificates:   certs,
		NoCertificates: desired.NoCertificates,
	}
	if desired.Tunnel != nil {
		var err error
		if opts.Tunnel, err = p.tunnelNetwork(ctx); err != nil {
			return nil, err
		}
	}
	if p.plan.Beside {
		opts.Beside = &proxy.Beside{From: from, Token: p.Beside.Token()}
	}
	if desired.HTTPLogs {
		opts.AccessLog = proxyMount + "/" + AccessLogFile
	}
	if p.Tracing && slices.ContainsFunc(desired.Workloads, func(s workload.Spec) bool { return s.Trace != nil }) {
		opts.Traces = "unix/" + proxyMount + "/" + TraceSocket
		opts.TracePort = TracePort
	}
	if traced := slices.ContainsFunc(routes, isTraced); traced && !desired.HTTPLogs {
		// Only for the recorder: what the visitor waited for. The agent
		// stores no request log of it.
		opts.AccessLog = proxyMount + "/" + AccessLogFile
		for i := range routes {
			routes[i].NoAccessLog = routes[i].NoAccessLog || !isTraced(routes[i])
		}
	}
	config, err := proxy.Config(guardAllowlists(routes, gateways), opts)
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
	if p.resolver != nil {
		// Caddy dials it at every lookup; a socket an earlier agent left
		// is replaced.
		if err := p.resolver.Listen(filepath.Join(p.Dir, lookupSocket)); err != nil {
			return nil, fmt.Errorf("listen for the proxy's lookups: %w", err)
		}
	}
	// Before a configuration that looks the names up is loaded.
	p.Lookups.Set(lookups)
	if p.Sleep != nil {
		p.Sleep.setRoutes(sleepers)
	}

	file := filepath.Join(p.Dir, "caddy.json")
	save := func(config []byte) error {
		if old, err := os.ReadFile(file); err == nil && bytes.Equal(old, config) {
			return nil
		}
		// It may hold certificate keys: only root, as Caddy runs, reads it.
		return fileutil.WriteAtomic(file, config, 0o600)
	}
	if err := save(config); err != nil {
		return nil, err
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
	if err := p.routeMesh(ctx, id, desired.Mesh); err != nil {
		return nil, err
	}
	if err := p.joinBeside(ctx, id); err != nil {
		return nil, err
	}
	// The proxy serves with or without the tunnel.
	tunnelErr := p.joinTunnel(ctx, id, desired.Tunnel)
	// A proxy started or joined to a network in this pass has gateways, and a
	// tunnel's network, that the configuration was made without.
	if allows || desired.Tunnel != nil || p.plan.Beside {
		now, network, nextFrom := gateways, opts.Tunnel, from
		if p.plan.Beside {
			if nextFrom, err = p.networkOf(ctx, p.plan.Network); err != nil {
				return nil, err
			}
		}
		if allows {
			if now, err = p.gateways(ctx); err != nil {
				return nil, err
			}
		}
		if desired.Tunnel != nil {
			if network, err = p.tunnelNetwork(ctx); err != nil {
				return nil, err
			}
		}
		if !slices.Equal(now, gateways) || !slices.Equal(network, opts.Tunnel) || !slices.Equal(from, nextFrom) {
			opts.Tunnel = network
			if p.plan.Beside {
				opts.Beside = &proxy.Beside{From: nextFrom, Token: p.Beside.Token()}
			}
			if config, err = proxy.Config(guardAllowlists(routes, now), opts); err != nil {
				return nil, err
			}
			if err := save(config); err != nil {
				return nil, err
			}
		}
	}

	// A proxy started in this pass reads caddy.json itself, but loading
	// through the socket also confirms that Caddy came up.
	if started || id != p.loadedInto || !bytes.Equal(config, p.loaded) {
		if err := p.load(ctx, config, started); err != nil {
			return nil, err
		}
		p.startOver.Store(false) // it just did
		p.loaded, p.loadedInto = config, id
		p.Log.Info("edge proxy configured", "routes", len(routes))
	} else if p.startOver.Swap(false) {
		if err := p.Admin.Reload(ctx, config); err != nil {
			p.startOver.Store(true)
			return nil, err
		}
		p.Log.Info("a domain points somewhere else now: asking for the missing certificates again")
	}
	p.waitFor(desired)
	st := &agentv1.ProxyStatus{State: agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, Message: p.waiting}
	if p.Beside != nil {
		var domains []string
		for _, r := range routes {
			domains = append(domains, r.Domain)
		}
		paths := map[string][]string{}
		for _, r := range desired.Routes {
			for _, x := range r.GetPaths() {
				paths[r.GetDomain()] = append(paths[r.GetDomain()], strings.TrimRight(x.GetPath(), "/"))
			}
		}
		st.Beside = p.Beside.Publish(ctx, p.plan, domains, paths, desired.Switched)
		p.shared = st.Beside
	}
	// Once the proxy takes its requests.
	if tunnelErr == nil {
		tunnelErr = p.runTunnel(ctx, desired.Tunnel)
	}
	if tunnelErr != nil {
		p.Log.Warn("tunnel to Cloudflare", "err", tunnelErr)
		st.TunnelMessage = tunnelErr.Error()
	}
	return st, nil
}

// upstreams makes the route to those who answer r; ok is false while nobody
// does.
func (p *Proxy) upstreams(r *agentv1.Route, addrs map[string]netip.Addr, lookups map[string][]netip.Addr) (proxy.Route, bool) {
	if r.GetWorkload() == "" {
		return proxy.Route{}, false // a path that leads nowhere
	}
	names := append([]string{r.GetWorkload()}, r.GetLocalWorkloads()...)
	// What serves the first of the service's replicas here that is served at
	// all: files need no more than one.
	for _, name := range names {
		if p.Site == nil || p.Serving != nil && p.Serving(name) != "" {
			break
		}
		if s, ok := p.Site(name); ok {
			return proxy.Route{Domain: r.GetDomain(), ACMEPeers: r.GetAcmePeers(), Site: &s}, true
		}
	}
	if p.Serving != nil {
		return p.lookupRoute(r, names, addrs, lookups)
	}
	var ups []string
	for _, name := range names {
		ups = append(ups, proxy.Upstream(name, r.GetPort()))
	}
	// Replicas on other nodes, over the mesh.
	ups = append(ups, r.GetRemoteUpstreams()...)
	return proxy.Route{Domain: r.GetDomain(), ACMEPeers: r.GetAcmePeers(), Upstream: ups[0], More: ups[1:]}, true
}

// TracePort is where apps send what they record, on the edge proxy's address
// on their network. It is not published on the server.
const TracePort = 4318

// isTraced reports whether requests of a domain, or of one of its paths, are
// recorded.
func isTraced(r proxy.Route) bool {
	return r.TraceEvery > 0 || slices.ContainsFunc(r.Paths, func(p proxy.Path) bool { return isTraced(p.To) })
}

func hasAllowlist(r proxy.Route) bool {
	return r.Maintenance != nil && len(r.Maintenance.Allow) > 0 ||
		slices.ContainsFunc(r.Paths, func(p proxy.Path) bool { return hasAllowlist(p.To) })
}

// guardAllowlists returns the routes with each maintenance allowlist shut to
// the gateways. With no gateway known, the allowlist is left out: everyone
// gets the page.
func guardAllowlists(routes []proxy.Route, gateways []string) []proxy.Route {
	out := slices.Clone(routes)
	for i, r := range out {
		if !hasAllowlist(r) {
			continue
		}
		if r.Maintenance != nil {
			m := *r.Maintenance
			if m.Gateways = gateways; len(gateways) == 0 {
				m.Allow = nil
			}
			out[i].Maintenance = &m
		}
		out[i].Paths = slices.Clone(r.Paths)
		for k, x := range out[i].Paths {
			out[i].Paths[k].To = guardAllowlists([]proxy.Route{x.To}, gateways)[0]
		}
	}
	return out
}

// gateways returns the host's addresses on the networks of the running proxy
// container.
func (p *Proxy) gateways(ctx context.Context) ([]string, error) {
	cs, err := p.Runtime.ListContainers(ctx, map[string]string{LabelManaged: "true", LabelProxy: p.NodeID})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	var out []string
	for _, c := range cs {
		if !c.Running() {
			continue
		}
		for _, raw := range c.NetworkSettings.Networks {
			var ep struct{ Gateway, IPv6Gateway string }
			if json.Unmarshal(raw, &ep) != nil {
				continue
			}
			for _, g := range []string{ep.Gateway, ep.IPv6Gateway} {
				if a, err := netip.ParseAddr(g); err == nil {
					out = append(out, a.String())
				}
			}
		}
	}
	if p.plan.Beside {
		out = append(out, p.plan.Gateways...)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// answersAlone reports whether a route answers some requests with nothing
// running behind it.
func answersAlone(r *agentv1.Route) bool {
	return r.GetMaintenance() != nil || len(r.GetRedirects())+len(r.GetPaths()) > 0
}

// withRules adds what the proxy does for r's domain beyond routing it.
func withRules(route proxy.Route, r *agentv1.Route) proxy.Route {
	for _, x := range r.GetRedirects() {
		route.Redirects = append(route.Redirects, proxy.Redirect{From: x.GetFrom(), To: x.GetTo(), Status: int(x.GetStatus())})
	}
	route.TraceEvery = int(r.GetTraceEvery())
	route.Protected = r.GetProtected()
	for _, u := range r.GetBasicAuth() {
		route.Users = append(route.Users, proxy.User{Name: u.GetUsername(), Hash: u.GetPasswordHash()})
	}
	for _, h := range r.GetHeaders() {
		route.Headers = append(route.Headers, proxy.Header{Action: h.GetAction(), Name: h.GetName(), Value: h.GetValue()})
	}
	if m := r.GetMaintenance(); m != nil {
		route.Maintenance = &proxy.Maintenance{Title: m.GetTitle(), Message: m.GetMessage(),
			RetryAfter: int(m.GetRetryAfterSeconds()), Allow: m.GetAllow()}
	}
	return route
}

// throughCloudflare adds what a domain behind Cloudflare's proxy needs.
func throughCloudflare(route proxy.Route, r *agentv1.Route) proxy.Route {
	route.Proxied, route.NoCache = r.GetProxied(), r.GetNoCache()
	return route
}

// sleepRoute makes the route for r when its workload may sleep: through the
// agent, which wakes it for a visitor. ok is false for any other, and for one
// that nothing serves yet.
func (p *Proxy) sleepRoute(r *agentv1.Route, desired Desired, addrs map[string]netip.Addr) (s sleepRoute, route proxy.Route, ok bool) {
	name := r.GetWorkload()
	if p.Sleep == nil || p.Serving == nil || desired.Sleep[name] == 0 || len(r.GetLocalWorkloads())+len(r.GetRemoteUpstreams()) > 0 {
		return s, route, false
	}
	container := p.Serving(name)
	if container == "" {
		return s, route, false
	}
	s = sleepRoute{domain: r.GetDomain(), workload: name, port: r.GetPort(), container: container}
	if a, ok := addrs[container]; ok {
		s.ip = a.String()
	}
	return s, proxy.Route{Domain: r.GetDomain(), Upstream: proxy.Upstream(name, r.GetPort()),
		Socket: proxyMount + "/" + SleepSocket, ACMEPeers: r.GetAcmePeers()}, true
}

// lookupRoute makes the route for r, which Caddy looks the upstreams of up
// under a name of the workload's, and adds that name's addresses to
// lookups: the containers serving names that passed their health checks,
// and the replicas on other nodes. Only a domain with none is left out, so
// the configuration changes when a workload starts or stops being served,
// not when it moves to another container.
func (p *Proxy) lookupRoute(r *agentv1.Route, names []string, addrs map[string]netip.Addr, lookups map[string][]netip.Addr) (proxy.Route, bool) {
	name := proxy.LookupName(r.GetWorkload())
	found := lookups[name]
	add := func(a netip.Addr) {
		if !slices.Contains(found, a) {
			found = append(found, a)
		}
	}
	for _, n := range names {
		if c := p.Serving(n); c != "" {
			if a, ok := addrs[c]; ok {
				add(a)
			}
		}
	}
	for _, u := range r.GetRemoteUpstreams() {
		host, port, err := net.SplitHostPort(u)
		a, aerr := netip.ParseAddr(host)
		if err != nil || aerr != nil || port != strconv.FormatUint(uint64(r.GetPort()), 10) {
			p.Log.Warn("edge proxy: replica address left out", "domain", r.GetDomain(), "upstream", u)
			continue
		}
		add(a)
	}
	if found == nil {
		found = []netip.Addr{}
	}
	lookups[name] = found
	if len(found) == 0 {
		return proxy.Route{}, false // the domain answers 404 until a replica serves
	}
	// Should the agent not answer, as while it restarts, Caddy dials the
	// workloads' network aliases, which Docker resolves.
	var static []string
	for _, n := range names {
		static = append(static, proxy.Upstream(n, r.GetPort()))
	}
	return proxy.Route{
		Domain: r.GetDomain(), Upstream: static[0], More: static[1:],
		Lookup: name, Port: r.GetPort(),
		Balance:   len(names) > 1 || len(r.GetRemoteUpstreams()) > 0,
		ACMEPeers: r.GetAcmePeers(),
	}, true
}

// containerAddrs returns the address of each of the node's running
// workload containers, by name, on a network the proxy is on.
func (p *Proxy) containerAddrs(ctx context.Context, m *agentv1.Mesh) (map[string]netip.Addr, error) {
	cs, err := p.Runtime.ListContainers(ctx, map[string]string{LabelManaged: "true", LabelNode: p.NodeID})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	reach := map[string]bool{p.Network: true}
	for _, n := range m.GetNetworks() {
		reach[n.GetName()] = true
	}
	out := map[string]netip.Addr{}
	for _, c := range cs {
		if !c.Running() {
			continue
		}
		for _, n := range slices.Sorted(maps.Keys(c.NetworkSettings.Networks)) {
			var ep struct{ IPAddress string }
			if !reach[n] || json.Unmarshal(c.NetworkSettings.Networks[n], &ep) != nil {
				continue
			}
			if a, err := netip.ParseAddr(ep.IPAddress); err == nil && a.Is4() {
				out[c.Name()] = a
				break
			}
		}
	}
	return out, nil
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
	// The old proxy holds ports 80 and 443, so it goes before the new one is
	// made. But not before the new one's image is here: every site on the
	// node would be down while it is on its way, or for good if it cannot be
	// had, as when the registry limits how much the node may pull.
	p.waiting, p.older = "", false
	if keep == nil {
		if i := slices.IndexFunc(old, func(c docker.Container) bool { return c.Running() }); i >= 0 {
			if ok, err := p.fetch(ctx, cfg.Image); err != nil {
				p.older = true
				p.waiting = "an older proxy keeps running, as the new one could not be had: " + err.Error()
				return old[i].ID, false, nil
			} else if !ok {
				p.older = true
				return old[i].ID, false, nil
			}
		}
	}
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
		err := p.Runtime.StartContainer(ctx, keep.ID)
		if err == nil {
			p.Log.Info("edge proxy restarted", "container", short(keep.ID))
			return keep.ID, true, nil
		}
		if !isGone(err) {
			return "", false, fmt.Errorf("start proxy: %w", err)
		}
		// Its network was deleted while it was stopped. Docker looks for that
		// by an ID the new one does not have, so this one never starts again.
		p.Log.Warn("the edge proxy lost its network, so it is made again", "container", short(keep.ID), "err", err)
		if err := p.Runtime.RemoveContainer(ctx, keep.ID); err != nil {
			return "", false, fmt.Errorf("remove old proxy: %w", err)
		}
	}

	id, err := p.startNew(ctx, cfg)
	// Dokploy and Coolify clean Docker up, and that deletes what nothing uses at
	// the moment. While the proxy is replaced, this can be its network, its
	// image and the new proxy itself. Every website on the node waits for it, so
	// this is not left to the next pass.
	for try := 0; err != nil && isGone(err) && try < 3; try++ {
		p.Log.Warn("what the edge proxy needs was deleted, so it is made again", "err", err)
		if err := p.Runtime.EnsureNetwork(ctx, p.Network, map[string]string{LabelManaged: "true"}); err != nil {
			return "", false, err
		}
		id, err = p.startNew(ctx, cfg)
	}
	if err != nil {
		return "", false, err
	}
	p.Log.Info("edge proxy started", "container", short(id), "image", p.Image)
	return id, true, nil
}

// startNew makes the proxy's container and starts it.
func (p *Proxy) startNew(ctx context.Context, cfg docker.ContainerConfig) (string, error) {
	if err := p.ensureImage(ctx); err != nil {
		return "", err
	}
	p.removeStaleSocket()
	id, err := p.Runtime.CreateContainer(ctx, p.Name, cfg)
	if err != nil {
		return "", err
	}
	if err := p.Runtime.StartContainer(ctx, id); err != nil {
		if rmErr := p.Runtime.RemoveContainer(ctx, id); rmErr != nil {
			p.Log.Warn("remove proxy that failed to start", "container", short(id), "err", rmErr)
		}
		return "", fmt.Errorf("start proxy: %w", err)
	}
	return id, nil
}

// isGone reports whether Docker refused because something a container needs, or
// the container itself, does not exist. For a network it says so in words only.
func isGone(err error) bool {
	return errors.Is(err, docker.ErrNotFound) || strings.Contains(err.Error(), "not found")
}

// removeStaleSocket deletes a socket left by a proxy that did not shut down
// cleanly, which would stop the new one from listening.
func (p *Proxy) removeStaleSocket() {
	if err := os.Remove(filepath.Join(p.Dir, "admin.sock")); err != nil && !errors.Is(err, os.ErrNotExist) {
		p.Log.Warn("remove old admin socket", "err", err)
	}
}

func (p *Proxy) ensureImage(ctx context.Context) error {
	return p.pull(ctx, workload.NormalizeImage(p.Image))
}

// fetchAgain is how long fetch waits before it tries an image again that it
// could not get.
const fetchAgain = time.Minute

// fetching is an image on its way, or one that could not be had.
type fetching struct {
	done  chan error
	err   error
	ended time.Time
}

// fetch reports whether the node has an image. If not, it gets it while the
// proxy goes on: a deploy waits for the proxy's passes, and must not wait for
// this. A later pass finds the image, or why there is none.
func (p *Proxy) fetch(ctx context.Context, image string) (bool, error) {
	f := p.fetches[image]
	if f != nil && f.ended.IsZero() {
		select {
		case f.err = <-f.done:
			f.ended = time.Now()
			if f.err != nil {
				p.Log.Warn("an image could not be pulled", "image", image, "again_in", fetchAgain, "err", f.err)
			}
		default:
			return false, nil
		}
	}
	if ok, err := p.Runtime.ImageExists(ctx, image); err != nil || ok {
		delete(p.fetches, image)
		return ok, err
	}
	if f != nil && f.err != nil && time.Since(f.ended) < fetchAgain {
		return false, f.err
	}
	f = &fetching{done: make(chan error, 1)}
	if p.fetches == nil {
		p.fetches = map[string]*fetching{}
	}
	p.fetches[image] = f
	go func() { f.done <- p.pull(context.WithoutCancel(ctx), image) }()
	return false, nil
}

// pull makes sure the node has an image.
func (p *Proxy) pull(ctx context.Context, image string) error {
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

// ParseAddresses reads a comma-separated list of the server's IP addresses,
// as dok-agent --edge-address takes it. An empty list is every address.
func ParseAddresses(list string) ([]string, error) {
	var out []string
	for _, s := range strings.Split(list, ",") {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		ip, err := netip.ParseAddr(s)
		if err != nil || ip.Zone() != "" {
			return nil, fmt.Errorf("%q is not an IP address", s)
		}
		if at := ip.String(); !slices.Contains(out, at) {
			out = append(out, at)
		}
	}
	return out, nil
}

// publish binds a host port on every one of the proxy's addresses.
func (p *Proxy) publish(hostPort string) []docker.PortBinding {
	if len(p.Addresses) == 0 {
		return []docker.PortBinding{{HostPort: hostPort}}
	}
	var out []docker.PortBinding
	for _, at := range p.Addresses {
		out = append(out, docker.PortBinding{HostIP: at, HostPort: hostPort})
	}
	return out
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
				"80/tcp":  p.publish(http),
				"443/tcp": p.publish(https),
				"443/udp": p.publish(https),
			},
			Mounts: []docker.Mount{
				{Type: "volume", Source: p.Volume, Target: "/data"},
				{Type: "bind", Source: p.Dir, Target: proxyMount},
			},
			RestartPolicy: docker.RestartPolicy{Name: "unless-stopped"},
			NetworkMode:   p.Network,
		},
	}
	if p.plan.Beside {
		cfg.HostConfig.PortBindings = nil // the other proxy has them
	}
	if p.Dashboard != nil {
		cfg.HostConfig.Mounts = append(cfg.HostConfig.Mounts,
			docker.Mount{Type: "bind", Source: filepath.Dir(p.Dashboard.Socket), Target: dashboardMount})
	}
	if kernelMigrates() {
		cfg.HostConfig.Sysctls = map[string]string{migrateSysctl: "1"}
	}
	raw, _ := json.Marshal(cfg)
	sum := sha256.Sum256(append([]byte("dokforge.proxy.v1\n"), raw...))
	cfg.Labels[LabelSpecHash] = hex.EncodeToString(sum[:])
	return cfg
}

// joinMeshNetworks attaches the proxy to every environment's mesh network,
// where it reaches workloads by name, and detaches it from networks no longer
// wanted so they can be removed. It leaves before it joins: a new network may
// have to wait for the subnet of one that is going. See docs/adr/0016-mesh.md.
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
	}
	for name := range d.NetworkSettings.Networks {
		if strings.HasPrefix(name, meshNetworkPrefix) && !wanted[name] {
			if err := p.Runtime.DisconnectNetwork(ctx, name, id); err != nil {
				return err
			}
			p.Log.Info("edge proxy left network", "network", name)
		}
	}
	for _, n := range m.GetNetworks() {
		// A fixed address, so the proxies on other nodes can pass on ACME
		// challenges for the domains they share with this one.
		at, err := mesh.ProxyAddress(n.GetSubnet())
		if err != nil {
			at = ""
		}
		cur, ok := d.NetworkSettings.Networks[n.GetName()]
		if ok && (at == "" || cur.IPAddress == at) {
			continue
		}
		if ok {
			if err := p.Runtime.DisconnectNetwork(ctx, n.GetName(), id); err != nil {
				return err
			}
		}
		if at != "" {
			err = p.Runtime.ConnectNetworkAt(ctx, n.GetName(), id, at)
			if err == nil {
				p.Log.Info("edge proxy joined network", "network", n.GetName(), "address", at)
				continue
			}
			// Its workloads say why it could not be made. The proxy goes on
			// serving the other environments, and joins in a later pass.
			if errors.Is(err, docker.ErrNotFound) {
				p.Log.Warn("edge proxy waits for a network", "network", n.GetName())
				continue
			}
			p.Log.Warn("edge proxy could not take its address on a network", "network", n.GetName(), "address", at, "err", err)
		}
		if err := p.Runtime.ConnectNetwork(ctx, n.GetName(), id, nil); err != nil {
			return err
		}
		p.Log.Info("edge proxy joined network", "network", n.GetName())
	}
	return nil
}

// NetRoute sends traffic for Dest, a subnet, through Via.
type NetRoute struct {
	Dest string
	Via  string
}

// routeMesh routes, inside the proxy's network namespace, each
// environment's subnets on other nodes through that environment's network
// on this node, so the proxy reaches replicas there over the mesh with its
// own address on the environment's network: the mesh firewall lets that
// through. See docs/adr/0034-replicas.md.
func (p *Proxy) routeMesh(ctx context.Context, id string, m *agentv1.Mesh) error {
	var routes []NetRoute
	for _, n := range m.GetNetworks() {
		prefix, err := netip.ParsePrefix(n.GetSubnet())
		if err != nil {
			continue
		}
		gw := prefix.Masked().Addr().Next().String() // Docker's gateway: see docker.EnsureMeshNetwork
		for _, peer := range n.GetPeerSubnets() {
			routes = append(routes, NetRoute{Dest: peer, Via: gw})
		}
	}
	if len(routes) == 0 {
		return nil
	}
	set := p.SetRoutes
	if set == nil {
		set = NetnsRoutes
	}
	d, err := p.Runtime.InspectContainer(ctx, id)
	if err != nil {
		return fmt.Errorf("inspect proxy: %w", err)
	}
	if d.State.Pid == 0 {
		return nil // not running; the next pass routes it
	}
	if err := set(ctx, d.State.Pid, routes); err != nil {
		// Without these routes only replicas on other nodes go
		// unreached: the proxy still serves the rest.
		p.Log.Warn("edge proxy: route to other nodes' replicas", "err", err)
	}
	return nil
}

// meshNetworkPrefix starts the name of every environment's mesh network.
const meshNetworkPrefix = "dokforge-"
