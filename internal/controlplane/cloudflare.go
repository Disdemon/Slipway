package controlplane

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/cloudflare"
	"github.com/Disdemon/DokForge/internal/state"
)

// Cloudflare's cache, cleared after each deploy, and the servers' tunnels. See
// docs/adr/0087-cloudflare.md.

const (
	// cacheInterval is how often domains are checked for a cache to clear
	// without anything telling.
	cacheInterval = 5 * time.Minute
	// cacheAgain is how long after the first time a cache is cleared once
	// more: the containers before a deploy answer their last requests in
	// between.
	cacheAgain = time.Minute
	// tunnelSoon is how often a tunnel that starts or goes is looked at,
	// for tunnelPatience, and tunnelInterval any other.
	tunnelSoon     = 5 * time.Second
	tunnelPatience = 15 * time.Minute
	tunnelInterval = time.Minute
	// certificateGrace is how long a domain that moved to a tunnel keeps its
	// certificate: until no resolver remembers where it was.
	certificateGrace = 10 * time.Minute
)

// ---- Domains ----

// SetDomainCloudflare says whether a domain goes through Cloudflare's proxy
// and whether that may store its answers. The service is not deployed again.
func (cp *ControlPlane) SetDomainCloudflare(ctx context.Context, project, host string, ch state.CloudflareChange) error {
	if ch.Proxied == nil && ch.NoCache == nil {
		return &invalidArgError{errors.New("say whether the domain is proxied, or whether nothing of it may be stored")}
	}
	change, err := cp.store.SetDomainCloudflare(ctx, project, host, ch)
	if err != nil {
		return storeErr(err)
	}
	cp.notify(change)
	cp.emit(EventService, project, "", "")
	return nil
}

// ---- The cache ----

type cacheState struct {
	kick chan struct{}
	// errs says why the cache of a host could not be cleared. Guarded by
	// dnsState.mu.
	errs map[string]string
}

// kickCache asks for a look at whose cache is out of date.
func (cp *ControlPlane) kickCache() {
	select {
	case cp.cache.kick <- struct{}{}:
	default:
	}
}

// cacheLoop clears Cloudflare's cache of the domains whose answers changed,
// until ctx ends.
func (cp *ControlPlane) cacheLoop(ctx context.Context) {
	for {
		wait := cp.clearCaches(ctx)
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		case <-cp.cache.kick:
			t.Stop()
			// The deploys of one push finish together, and Cloudflare takes
			// few calls a minute.
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}
}

// clearCaches clears what is out of date, and returns when to look again.
func (cp *ControlPlane) clearCaches(ctx context.Context) time.Duration {
	c, err := cp.dnsClient(ctx)
	if err != nil || c == nil {
		return cacheInterval
	}
	hosts, err := cp.store.CachedHosts(ctx)
	if err != nil {
		cp.log.Error("cloudflare cache: look up domains", "err", err)
		return cacheInterval
	}
	now := cp.now()
	var first, again []state.CachedHost
	next := now.Add(cacheInterval)
	for _, h := range hosts {
		switch {
		case h.Cleared != h.Version:
			first = append(first, h)
		case h.AgainAt == nil:
		case !now.Before(*h.AgainAt):
			again = append(again, h)
		case h.AgainAt.Before(next):
			next = *h.AgainAt
		}
	}
	if len(first)+len(again) == 0 {
		return next.Sub(now)
	}
	zones, err := cp.zones(ctx, c)
	if err != nil {
		cp.log.Warn("cloudflare cache: list zones", "err", err)
		return cacheInterval
	}
	later := now.Add(cacheAgain)
	if cp.purge(ctx, c, zones, first, &later) && later.Before(next) {
		next = later
	}
	cp.purge(ctx, c, zones, again, nil)
	return next.Sub(now)
}

// purge clears the hosts' cache, those of a zone together, and remembers it,
// or why it did not work. It reports whether any was cleared.
func (cp *ControlPlane) purge(ctx context.Context, c *cloudflare.Client, zones []cloudflare.Zone, hosts []state.CachedHost, again *time.Time) bool {
	byZone := map[string][]state.CachedHost{}
	for _, h := range hosts {
		// In no zone of the token's, there is nothing to do and nothing wrong.
		if z, ok := cloudflare.ZoneFor(zones, h.Host); ok {
			byZone[z.ID] = append(byZone[z.ID], h)
		}
	}
	any := false
	for _, zone := range slices.Sorted(maps.Keys(byZone)) {
		for part := range slices.Chunk(byZone[zone], cloudflare.MaxPurge) {
			names := make([]string, len(part))
			for i, h := range part {
				names[i] = h.Host
			}
			err := c.Purge(ctx, zone, names)
			if err == nil {
				any = true
				if err := cp.store.CacheCleared(ctx, part, cp.now(), again); err != nil {
					cp.log.Error("cloudflare cache: remember", "err", err)
				}
				cp.log.Info("cloudflare cache cleared", "hosts", names)
			} else {
				cp.log.Warn("cloudflare cache: clear", "hosts", names, "err", err)
			}
			cp.dns.mu.Lock()
			for _, h := range names {
				if delete(cp.cache.errs, h); err != nil {
					cp.cache.errs[h] = err.Error()
				}
			}
			cp.dns.mu.Unlock()
		}
	}
	return any
}

// ClearCache clears Cloudflare's cache of a domain of a project now.
func (cp *ControlPlane) ClearCache(ctx context.Context, project, host string) error {
	c, err := cp.dnsClient(ctx)
	if err != nil {
		return err
	}
	if c == nil {
		return &invalidArgError{errors.New("connect Cloudflare first, in Settings under Cloud and DNS")}
	}
	hosts, err := cp.store.CachedHosts(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(hosts, func(h state.CachedHost) bool { return h.Project == project && strings.EqualFold(h.Host, host) })
	if i < 0 {
		return &invalidArgError{fmt.Errorf("%s does not go through Cloudflare in this project, so nothing of it is stored there", host)}
	}
	zones, err := cp.zones(ctx, c)
	if err != nil {
		return unavailableError{err.Error()}
	}
	if _, ok := cloudflare.ZoneFor(zones, host); !ok {
		return &invalidArgError{fmt.Errorf("no Cloudflare zone the token can see has %s", host)}
	}
	if !cp.purge(ctx, c, zones, hosts[i:i+1], hosts[i].AgainAt) {
		cp.dns.mu.Lock()
		defer cp.dns.mu.Unlock()
		return unavailableError{cp.cache.errs[hosts[i].Host]}
	}
	return nil
}

// ---- Tunnels ----

// The states of a server's tunnel.
const (
	TunnelStarting     = "starting"     // it has not connected yet
	TunnelConnected    = "connected"    // visitors get through it
	TunnelDisconnected = "disconnected" // it was connected, and is not now
	TunnelFailed       = "failed"       // it cannot work until somebody does something
	TunnelStopping     = "stopping"     // its domains are leaving it
)

// NodeTunnel is a server's tunnel to Cloudflare.
type NodeTunnel struct {
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
	// Name is what it is called at Cloudflare.
	Name string `json:"name"`
	// Domains are those whose visitors come through it.
	Domains   []string  `json:"domains"`
	CreatedAt time.Time `json:"created_at"`
}

// seenTunnel is what Cloudflare last said about a tunnel.
type seenTunnel struct {
	up   bool
	ever bool // it was up before
	gone bool // somebody deleted it there
	err  string
}

// EnableTunnel makes a tunnel for a server and has its domains move to it once
// it is connected. account may be empty if the token sees zones of only one.
func (cp *ControlPlane) EnableTunnel(ctx context.Context, nodeID, account string) (NodeStatus, error) {
	nodes, err := cp.store.ListNodes(ctx)
	if err != nil {
		return NodeStatus{}, err
	}
	i := slices.IndexFunc(nodes, func(n state.Node) bool { return n.ID == nodeID })
	switch {
	case i < 0:
		return NodeStatus{}, state.ErrNotFound
	case !cp.connected(nodeID):
		return NodeStatus{}, unavailableError{"the server is not connected"}
	case cp.hub.lacksTunnel(nodeID):
		return NodeStatus{}, unavailableError{"the agent on this server is too old for a tunnel; update it under Settings, Updates"}
	}
	c, err := cp.dnsClient(ctx)
	if err != nil {
		return NodeStatus{}, err
	}
	if c == nil {
		return NodeStatus{}, &invalidArgError{errors.New("connect Cloudflare first, in Settings under Cloud and DNS")}
	}
	zones, err := c.Zones(ctx)
	if err != nil {
		return NodeStatus{}, unavailableError{err.Error()}
	}
	accounts := accountsOf(zones)
	switch {
	case len(accounts) == 0:
		return NodeStatus{}, &invalidArgError{errors.New("the Cloudflare token sees no zones")}
	case account == "" && len(accounts) == 1:
		account = accounts[0].ID
	case !slices.ContainsFunc(accounts, func(a cloudflare.Account) bool { return a.ID == account }):
		names := make([]string, len(accounts))
		for i, a := range accounts {
			names[i] = a.Name + " (" + a.ID + ")"
		}
		return NodeStatus{}, &invalidArgError{fmt.Errorf("the token sees domains of several Cloudflare accounts; say whose the tunnel is: %s", strings.Join(names, ", "))}
	}
	have, err := cp.store.Tunnels(ctx)
	if err != nil {
		return NodeStatus{}, err
	}
	if i := slices.IndexFunc(have, func(t state.Tunnel) bool { return t.NodeID == nodeID }); i >= 0 {
		if have[i].Removing {
			return NodeStatus{}, unavailableError{"the server's last tunnel is still being removed; try again in a minute"}
		}
		return NodeStatus{}, fmt.Errorf("%w: the server already has a tunnel", ErrConflict)
	}

	// Two tunnels of an account cannot have the same name.
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	name := "dokforge-" + cmp.Or(nodes[i].Hostname, nodeID) + "-" + hex.EncodeToString(b)
	made, err := c.CreateTunnel(ctx, account, name)
	if err != nil {
		return NodeStatus{}, unavailableError{err.Error()}
	}
	t := state.Tunnel{NodeID: nodeID, AccountID: account, TunnelID: made.ID, Name: name, CreatedAt: cp.now()}
	if t.Token, err = c.TunnelToken(ctx, account, made.ID); err != nil {
		err = unavailableError{err.Error()}
	} else {
		err = cp.store.AddTunnel(ctx, t)
	}
	if err != nil {
		// Nothing is left at Cloudflare that DokForge does not know of.
		if derr := c.DeleteTunnel(context.WithoutCancel(ctx), account, made.ID); derr != nil {
			cp.log.Warn("tunnel: delete one that was not used", "name", name, "err", derr)
		}
		return NodeStatus{}, storeErr(err)
	}
	cp.log.Info("tunnel made", "node_id", nodeID, "name", name)
	cp.shipTunnels(ctx)
	cp.kickDNS()
	cp.emitNode(EventNode, nodeID)
	return cp.nodeWithTunnel(ctx, nodes[i])
}

// DisableTunnel moves a server's domains off its tunnel and then deletes it.
func (cp *ControlPlane) DisableTunnel(ctx context.Context, nodeID string) error {
	if err := cp.store.RemoveTunnel(ctx, nodeID); err != nil {
		return storeErr(err)
	}
	cp.log.Info("tunnel turned off", "node_id", nodeID)
	cp.kickDNS()
	cp.emitNode(EventNode, nodeID)
	return nil
}

func accountsOf(zones []cloudflare.Zone) []cloudflare.Account {
	var out []cloudflare.Account
	for _, z := range zones {
		if z.Account.ID != "" && !slices.Contains(out, z.Account) {
			out = append(out, z.Account)
		}
	}
	return out
}

func (cp *ControlPlane) nodeWithTunnel(ctx context.Context, n state.Node) (NodeStatus, error) {
	tunnels, err := cp.nodeTunnels(ctx)
	st := cp.nodeStatus(n)
	st.Tunnel = tunnels[n.ID]
	return st, err
}

// nodeTunnels describes the servers' tunnels, by node ID.
func (cp *ControlPlane) nodeTunnels(ctx context.Context) (map[string]*NodeTunnel, error) {
	list, err := cp.store.Tunnels(ctx)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	records, err := cp.store.DNSRecords(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]*NodeTunnel{}
	for _, t := range list {
		cp.dns.mu.Lock()
		seen := cp.dns.tunnels[t.TunnelID]
		cp.dns.mu.Unlock()
		v := &NodeTunnel{State: TunnelStarting, Name: t.Name, Domains: []string{}, CreatedAt: t.CreatedAt}
		for _, r := range records {
			if r.Content == t.Target() {
				v.Domains = append(v.Domains, r.Host)
			}
		}
		onServer := ""
		if p := cp.reports.proxy(t.NodeID); p != nil {
			onServer = p.TunnelMessage
		}
		switch {
		case t.Removing:
			v.State, v.Message = TunnelStopping, seen.err
		case seen.gone:
			v.State, v.Message = TunnelFailed, "It was deleted at Cloudflare. Turn it off here, and on again for a new one."
		case seen.up:
			v.State = TunnelConnected
		case onServer != "":
			v.State, v.Message = TunnelFailed, onServer
		case seen.ever || len(v.Domains) > 0:
			v.State, v.Message = TunnelDisconnected, "Cloudflare has no connection from this server. It connects again by itself once the server reaches the internet."
		default:
			v.Message = seen.err
			if v.Message == "" && cp.now().Sub(t.CreatedAt) > tunnelPatience {
				v.State, v.Message = TunnelFailed, "It never connected. The server must be allowed to open connections to the internet on port 7844. It keeps trying, so nothing else needs doing here once it may."
			}
		}
		out[t.NodeID] = v
	}
	return out, nil
}

// lookAtTunnels asks Cloudflare which tunnels are connected.
func (cp *ControlPlane) lookAtTunnels(ctx context.Context, c *cloudflare.Client, tunnels []state.Tunnel) {
	now := map[string]seenTunnel{}
	changed := []string{}
	for _, t := range tunnels {
		cp.dns.mu.Lock()
		before := cp.dns.tunnels[t.TunnelID]
		cp.dns.mu.Unlock()
		is := seenTunnel{up: before.up, ever: before.ever, gone: before.gone}
		at, err := c.Tunnel(ctx, t.AccountID, t.TunnelID)
		switch {
		case cloudflare.NotFound(err):
			is.up, is.gone = false, true
		case err != nil: // as it was: Cloudflare's API and its network fail apart
			is.err = err.Error()
		default:
			is.up, is.gone = at.Up(), false
			is.ever = is.ever || is.up
		}
		if now[t.TunnelID] = is; is != before {
			changed = append(changed, t.NodeID)
			cp.log.Info("tunnel", "name", t.Name, "up", is.up, "err", is.err)
		}
	}
	cp.dns.mu.Lock()
	cp.dns.tunnels = now
	cp.dns.mu.Unlock()
	for _, id := range changed {
		cp.emitNode(EventNode, id)
	}
}

// tunnelPlan is what the servers are told about tunnels.
type tunnelPlan struct {
	// tunnels are those that run, by node ID.
	tunnels map[string]state.Tunnel
	// alone are the domains that visitors only reach through a tunnel, and
	// for long enough that nobody looks for them elsewhere.
	alone []string
	// dashboards is the dashboard's domain by the node that serves it.
	dashboards map[string]string
}

func (cp *ControlPlane) planTunnels(ctx context.Context) (tunnelPlan, error) {
	p := tunnelPlan{tunnels: map[string]state.Tunnel{}}
	list, err := cp.store.Tunnels(ctx)
	if err != nil || len(list) == 0 {
		return p, err
	}
	records, err := cp.store.DNSRecords(ctx)
	if err != nil {
		return p, err
	}
	if p.dashboards, err = cp.store.Dashboards(ctx); err != nil {
		return p, err
	}
	for _, t := range list {
		used := false
		for _, r := range records {
			if r.Content != t.Target() {
				continue
			}
			used = true
			if !t.Removing && cp.now().Sub(r.CreatedAt) >= certificateGrace {
				p.alone = append(p.alone, r.Host)
			}
		}
		// One that is turned off runs until its last domain has left.
		if !t.Removing || used {
			p.tunnels[t.NodeID] = t
		}
	}
	slices.Sort(p.alone)
	return p, nil
}

// shipTunnels tells the servers when what they should know about tunnels has
// changed.
func (cp *ControlPlane) shipTunnels(ctx context.Context) {
	p, err := cp.planTunnels(ctx)
	if err != nil {
		cp.log.Error("tunnels: look them up", "err", err)
		return
	}
	is := strings.Join(p.alone, " ")
	for _, id := range slices.Sorted(maps.Keys(p.tunnels)) {
		is += "\n" + id + " " + p.tunnels[id].TunnelID
	}
	cp.dns.mu.Lock()
	same := cp.dns.shipped == is
	cp.dns.mu.Unlock()
	if same {
		return
	}
	ids, err := cp.store.BumpAllGenerations(ctx)
	if err != nil {
		cp.log.Error("tunnels: tell the servers", "err", err)
		return
	}
	cp.dns.mu.Lock()
	cp.dns.shipped = is
	cp.dns.mu.Unlock()
	for _, id := range ids {
		cp.hub.notify(id)
	}
}

// tunnelState adds to a node's desired state its tunnel, and which of its
// domains need no certificate because of one.
func (cp *ControlPlane) tunnelState(ctx context.Context, doc *agentv1.DesiredState) error {
	p, err := cp.planTunnels(ctx)
	if err != nil {
		return err
	}
	t, ok := p.tunnels[doc.GetNodeId()]
	if !ok || cp.hub.lacksTunnel(doc.GetNodeId()) {
		return nil
	}
	if doc.Proxy == nil {
		doc.Proxy = &agentv1.ProxySettings{}
	}
	doc.Proxy.Tunnel = &agentv1.Tunnel{Id: t.TunnelID, Token: t.Token}
	for _, host := range p.alone {
		if strings.EqualFold(p.dashboards[doc.GetNodeId()], host) || slices.Contains(doc.GetStatusDomains(), host) ||
			slices.ContainsFunc(doc.GetRoutes(), func(r *agentv1.Route) bool { return r.GetDomain() == host }) {
			doc.Proxy.NoCertificates = append(doc.Proxy.NoCertificates, host)
		}
	}
	return nil
}

// endTunnels deletes the tunnels that are turned off, or whose server is gone,
// once no domain leads to them. It reports whether any is left to delete.
func (cp *ControlPlane) endTunnels(ctx context.Context, c *cloudflare.Client, tunnels []state.Tunnel) bool {
	if !slices.ContainsFunc(tunnels, func(t state.Tunnel) bool { return t.Removing }) {
		return false
	}
	records, err := cp.store.DNSRecords(ctx)
	if err != nil {
		return true
	}
	left := false
	for _, t := range tunnels {
		if !t.Removing {
			continue
		}
		if slices.ContainsFunc(records, func(r state.DNSRecord) bool {
			_, changed := cp.dns.drift[r.RecordID]
			return r.Content == t.Target() && !changed
		}) {
			left = true
			continue
		}
		err := c.DeleteTunnel(ctx, t.AccountID, t.TunnelID)
		if err == nil {
			err = cp.store.DeleteTunnel(ctx, t.TunnelID)
		}
		if err != nil {
			// Such as while the server has yet to hang up.
			left = true
			cp.log.Info("tunnel: not deleted yet", "name", t.Name, "err", err)
			cp.dns.mu.Lock()
			seen := cp.dns.tunnels[t.TunnelID]
			seen.err = err.Error()
			cp.dns.tunnels[t.TunnelID] = seen
			cp.dns.mu.Unlock()
			continue
		}
		cp.log.Info("tunnel deleted", "name", t.Name)
		cp.emitNode(EventNode, t.NodeID)
	}
	return left
}

// throughTunnel picks the tunnel a domain's visitors come through: ok is false
// when it has servers they reach without one. With ok and no target, message
// says why there is none.
func (cp *ControlPlane) throughTunnel(nodes []string, byNode map[string]state.Tunnel, zone cloudflare.Zone, now string) (target, message string, wait, ok bool) {
	var ours []state.Tunnel
	for _, id := range nodes {
		t, has := byNode[id]
		if !has {
			return "", "", false, false
		}
		if t.AccountID == zone.Account.ID {
			ours = append(ours, t)
		}
	}
	if len(ours) == 0 {
		return "", "Its server's tunnel belongs to another Cloudflare account than " + zone.Name + ", so its visitors cannot come through it.", false, true
	}
	cp.dns.mu.Lock()
	defer cp.dns.mu.Unlock()
	for _, t := range ours {
		if cp.dns.tunnels[t.TunnelID].up && (target == "" || t.Target() == now) {
			target = t.Target()
		}
	}
	if target == "" {
		return "", "Its server's tunnel is not connected.", true, true
	}
	return target, "", false, true
}

// deepName reports whether a domain is more than one level below its zone:
// Cloudflare's free certificate does not cover it.
func deepName(host, zone string) bool {
	sub, ok := strings.CutSuffix(host, "."+strings.ToLower(zone))
	return ok && strings.Contains(sub, ".")
}
