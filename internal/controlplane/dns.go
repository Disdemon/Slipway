package controlplane

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/DokForge/internal/cloudflare"
	"github.com/Disdemon/DokForge/internal/state"
)

// DNS records for every domain, through Cloudflare. DokForge creates the
// A and AAAA records of a domain in a zone the token can edit, pointing at
// the servers that serve it, and changes or deletes only the records it
// created. A server with a tunnel is pointed at through that. See
// docs/adr/0044-cloud-servers-dns-and-wildcards.md and 0087-cloudflare.md.

const (
	// dnsInterval is how often records are checked without a change.
	dnsInterval = 5 * time.Minute
	// zonesTTL is how long the zone list is kept.
	zonesTTL = 10 * time.Minute
)

// The states of a domain's DNS.
const (
	DNSManaged   = "managed"    // DokForge's records point at its servers
	DNSConflict  = "conflict"   // a record DokForge did not create is there
	DNSNoZone    = "no_zone"    // no zone the token can edit has the domain
	DNSNoAddress = "no_address" // its servers have no known public address
	DNSWaiting   = "waiting"    // its service waits for a server
	DNSError     = "error"      // Cloudflare refused a change
)

type dnsState struct {
	kick    chan struct{}
	mu      sync.Mutex
	zones   []cloudflare.Zone
	zonesAt time.Time
	hosts   map[string]HostDNS
	checked time.Time
	err     string
	// mayTunnel is whether the token may make tunnels, nil if unknown, as of
	// mayTunnelAt.
	mayTunnel   *bool
	mayTunnelAt time.Time
	// tunnels is what Cloudflare last said about each, by tunnel ID, shipped
	// what the servers were last told of them, and next when to look again.
	tunnels map[string]seenTunnel
	shipped string
	next    time.Duration
	// looked is when the records at Cloudflare were last read, and drift what
	// was there in place of DokForge's that differ, by the ID of DokForge's.
	// Both are guarded by dnsBusy.
	looked time.Time
	drift  map[string]cloudflare.Record
}

// HostDNS is what DokForge did about a domain's records.
type HostDNS struct {
	Host        string   `json:"host"`
	Project     string   `json:"project"`
	Environment string   `json:"environment"`
	Service     string   `json:"service"`
	Proxied     bool     `json:"proxied"`
	Zone        string   `json:"zone,omitempty"`
	State       string   `json:"state"`
	Message     string   `json:"message,omitempty"`
	Records     []string `json:"records,omitempty"` // such as "A 203.0.113.10"
	// Kind is dashboard or status_page for a domain of DokForge's own, and
	// empty for a service's.
	Kind string `json:"kind,omitempty"`
	// Tunnel is set when visitors come through a server's tunnel.
	Tunnel bool `json:"tunnel,omitempty"`
	// Note is something to know about it though its records are right.
	Note string `json:"note,omitempty"`
	// CacheClearedAt is when Cloudflare's cache of it was last cleared, and
	// CacheError why that did not work the last time.
	CacheClearedAt *time.Time `json:"cache_cleared_at,omitempty"`
	CacheError     string     `json:"cache_error,omitempty"`
}

// DNSStatus is the DNS automation as the API shows it.
type DNSStatus struct {
	Configured bool              `json:"configured"`
	UpdatedAt  *time.Time        `json:"updated_at,omitempty"`
	Zones      []cloudflare.Zone `json:"zones"`
	Hosts      []HostDNS         `json:"hosts"`
	CheckedAt  *time.Time        `json:"checked_at,omitempty"`
	Error      string            `json:"error,omitempty"`
	// Tunnels is whether the token may make tunnels, and left out while that
	// is not known.
	Tunnels *bool `json:"tunnels,omitempty"`
}

func (cp *ControlPlane) cloudflare(token string) *cloudflare.Client {
	return &cloudflare.Client{Token: token, Base: cp.cloudflareAPI, HTTP: cp.cloudHTTP}
}

// dnsClient returns the Cloudflare client with the saved token, or nil
// without one.
func (cp *ControlPlane) dnsClient(ctx context.Context) (*cloudflare.Client, error) {
	tok, _, err := cp.store.DNSToken(ctx)
	if errors.Is(err, state.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return cp.cloudflare(tok), nil
}

// zones lists the zones the token can see, cached.
func (cp *ControlPlane) zones(ctx context.Context, c *cloudflare.Client) ([]cloudflare.Zone, error) {
	cp.dns.mu.Lock()
	if cp.dns.zones != nil && cp.now().Sub(cp.dns.zonesAt) < zonesTTL {
		z := cp.dns.zones
		cp.dns.mu.Unlock()
		return z, nil
	}
	cp.dns.mu.Unlock()
	z, err := c.Zones(ctx)
	if err != nil {
		return nil, err
	}
	cp.dns.mu.Lock()
	cp.dns.zones, cp.dns.zonesAt = z, cp.now()
	cp.dns.mu.Unlock()
	return z, nil
}

// SaveDNSToken checks a Cloudflare token and the zones it sees, then saves
// it and sets the domains' records.
func (cp *ControlPlane) SaveDNSToken(ctx context.Context, token string) (DNSStatus, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return DNSStatus{}, &invalidArgError{errors.New("the Cloudflare API token is empty")}
	}
	c := cp.cloudflare(token)
	if err := c.Verify(ctx); err != nil {
		return DNSStatus{}, &invalidArgError{err}
	}
	zones, err := c.Zones(ctx)
	if err != nil {
		return DNSStatus{}, &invalidArgError{err}
	}
	if len(zones) == 0 {
		return DNSStatus{}, &invalidArgError{errors.New("the token sees no zones; give it Zone:Read and DNS:Edit on the zones of your domains")}
	}
	if err := cp.store.SaveDNSToken(ctx, token, cp.now()); err != nil {
		return DNSStatus{}, err
	}
	cp.dns.mu.Lock()
	cp.dns.zones, cp.dns.zonesAt = zones, cp.now()
	cp.dns.mayTunnel, cp.dns.mayTunnelAt = nil, time.Time{}
	cp.dns.mu.Unlock()
	cp.dnsBusy.Lock()
	cp.dns.looked = time.Time{}
	cp.dnsBusy.Unlock()
	cp.reconcileDNS(ctx)
	cp.kickCerts()
	return cp.DNSStatus(ctx)
}

// CheckDNS looks at Cloudflare again at once: which zones the token sees now,
// what it may do, and whether the records are right. It is for somebody who
// just changed something there.
func (cp *ControlPlane) CheckDNS(ctx context.Context) (DNSStatus, error) {
	c, err := cp.dnsClient(ctx)
	if err != nil {
		return DNSStatus{}, err
	}
	if c == nil {
		return DNSStatus{}, &invalidArgError{errors.New("there is no Cloudflare token yet")}
	}
	cp.dns.mu.Lock()
	cp.dns.zonesAt, cp.dns.mayTunnelAt = time.Time{}, time.Time{}
	cp.dns.mu.Unlock()
	cp.dnsBusy.Lock()
	cp.dns.looked = time.Time{}
	cp.dnsBusy.Unlock()
	cp.reconcileDNS(ctx)
	return cp.DNSStatus(ctx)
}

// DeleteDNSToken forgets the Cloudflare token. The records DokForge made
// stay at Cloudflare; it no longer changes them.
func (cp *ControlPlane) DeleteDNSToken(ctx context.Context) error {
	// Nothing could turn them off any more.
	if tunnels, err := cp.store.Tunnels(ctx); err != nil {
		return err
	} else if len(tunnels) > 0 {
		return &invalidArgError{errors.New("a server uses a tunnel to Cloudflare, which needs the token: turn the tunnel off first, on the server's page, and wait until it is gone")}
	}
	if err := cp.store.DeleteDNSToken(ctx); err != nil {
		return err
	}
	cp.dns.mu.Lock()
	cp.dns.zones, cp.dns.hosts, cp.dns.err = nil, nil, ""
	cp.dns.mayTunnel, cp.dns.mayTunnelAt = nil, time.Time{}
	cp.dns.mu.Unlock()
	return nil
}

// DNSStatus says what the DNS automation did for each domain.
func (cp *ControlPlane) DNSStatus(ctx context.Context) (DNSStatus, error) {
	_, at, err := cp.store.DNSToken(ctx)
	if errors.Is(err, state.ErrNotFound) {
		return DNSStatus{Zones: []cloudflare.Zone{}, Hosts: []HostDNS{}}, nil
	}
	if err != nil {
		return DNSStatus{}, err
	}
	st := DNSStatus{Configured: true, UpdatedAt: &at, Zones: []cloudflare.Zone{}, Hosts: []HostDNS{}}
	cached, err := cp.store.CachedHosts(ctx)
	if err != nil {
		return DNSStatus{}, err
	}
	cleared := map[string]*time.Time{}
	for _, h := range cached {
		cleared[h.Host] = h.ClearedAt
	}
	cp.dns.mu.Lock()
	defer cp.dns.mu.Unlock()
	if cp.dns.zones != nil {
		st.Zones = cp.dns.zones
	}
	for _, h := range cp.dns.hosts {
		h.CacheClearedAt, h.CacheError = cleared[h.Host], cp.cache.errs[h.Host]
		st.Hosts = append(st.Hosts, h)
	}
	slices.SortFunc(st.Hosts, func(a, b HostDNS) int { return strings.Compare(a.Host, b.Host) })
	if !cp.dns.checked.IsZero() {
		t := cp.dns.checked
		st.CheckedAt = &t
	}
	st.Error, st.Tunnels = cp.dns.err, cp.dns.mayTunnel
	return st, nil
}

// ProjectDNS says what was done about the records of a project's domains, and
// about what Cloudflare stores of them. Without a token there is nothing.
func (cp *ControlPlane) ProjectDNS(ctx context.Context, project string) (DNSStatus, error) {
	st, err := cp.DNSStatus(ctx)
	if err != nil {
		return DNSStatus{}, err
	}
	out := DNSStatus{Configured: st.Configured, CheckedAt: st.CheckedAt, Zones: []cloudflare.Zone{}, Hosts: []HostDNS{}}
	for _, h := range st.Hosts {
		if h.Kind == "" && h.Project == project {
			out.Hosts = append(out.Hosts, h)
		}
	}
	return out, nil
}

// HostDNSStatus says what was done about one domain's records; ok is false
// if nothing is known.
func (cp *ControlPlane) HostDNSStatus(host string) (HostDNS, bool) {
	cp.dns.mu.Lock()
	defer cp.dns.mu.Unlock()
	h, ok := cp.dns.hosts[strings.ToLower(host)]
	return h, ok
}

// kickDNS asks for the records to be checked soon.
func (cp *ControlPlane) kickDNS() {
	select {
	case cp.dns.kick <- struct{}{}:
	default:
	}
}

// dnsLoop keeps the records in step until ctx ends.
func (cp *ControlPlane) dnsLoop(ctx context.Context) {
	for {
		cp.reconcileDNS(ctx)
		cp.dns.mu.Lock()
		t := time.NewTimer(cmp.Or(cp.dns.next, dnsInterval))
		cp.dns.mu.Unlock()
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		case <-cp.dns.kick:
			t.Stop()
			// Let a burst of changes settle.
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
			}
		}
	}
}

// reconcileDNS makes the records DokForge manages match the domains.
func (cp *ControlPlane) reconcileDNS(ctx context.Context) {
	c, err := cp.dnsClient(ctx)
	if err != nil || c == nil {
		return
	}
	cp.dnsBusy.Lock()
	defer cp.dnsBusy.Unlock()
	cp.askMayTunnel(ctx, c)
	tunnels, err := cp.dnsTunnels(ctx)
	var hosts map[string]HostDNS
	next := dnsInterval
	if err == nil {
		cp.lookAtTunnels(ctx, c, tunnels)
		if hosts, err = cp.dnsPass(ctx, c, tunnels); err == nil {
			next = cp.afterTunnels(ctx, c, tunnels)
		}
	}
	cp.dns.mu.Lock()
	defer cp.dns.mu.Unlock()
	cp.dns.checked, cp.dns.next = cp.now(), next
	if err != nil {
		cp.dns.err = err.Error()
		cp.log.Warn("dns: update records", "err", err)
		return
	}
	cp.dns.err = ""
	cp.dns.hosts = hosts
}

// askMayTunnel finds out now and then whether the token may make tunnels, so
// that the dashboard can say so before somebody tries. One account of those
// whose zones it sees is enough.
func (cp *ControlPlane) askMayTunnel(ctx context.Context, c *cloudflare.Client) {
	cp.dns.mu.Lock()
	known := !cp.dns.mayTunnelAt.IsZero() && cp.now().Sub(cp.dns.mayTunnelAt) < zonesTTL
	cp.dns.mu.Unlock()
	if known {
		return
	}
	zones, err := cp.zones(ctx, c)
	if err != nil {
		return // the pass that follows says why
	}
	var may *bool
	for _, a := range accountsOf(zones) {
		ok, err := c.MayTunnel(ctx, a.ID)
		if err != nil {
			cp.log.Info("dns: ask whether the token may make tunnels", "err", err)
			may = nil
			break
		}
		if may = &ok; ok {
			break
		}
	}
	cp.dns.mu.Lock()
	defer cp.dns.mu.Unlock()
	cp.dns.mayTunnel, cp.dns.mayTunnelAt = may, cp.now()
}

// dnsTunnels returns the tunnels, with those of servers that were removed
// marked as leaving.
func (cp *ControlPlane) dnsTunnels(ctx context.Context) ([]state.Tunnel, error) {
	tunnels, err := cp.store.Tunnels(ctx)
	if err != nil || len(tunnels) == 0 {
		return nil, err
	}
	nodes, err := cp.store.ListNodes(ctx)
	if err != nil {
		return nil, err
	}
	for i, t := range tunnels {
		if !slices.ContainsFunc(nodes, func(n state.Node) bool { return n.ID == t.NodeID }) {
			tunnels[i].Removing = true
		}
	}
	return tunnels, nil
}

// afterTunnels tells the servers what changed, ends the tunnels that are
// done, and returns when to look again.
func (cp *ControlPlane) afterTunnels(ctx context.Context, c *cloudflare.Client, tunnels []state.Tunnel) time.Duration {
	cp.shipTunnels(ctx)
	if len(tunnels) == 0 {
		return dnsInterval
	}
	next := tunnelInterval
	if cp.endTunnels(ctx, c, tunnels) {
		next = tunnelSoon
	}
	cp.dns.mu.Lock()
	defer cp.dns.mu.Unlock()
	for _, t := range tunnels {
		if !cp.dns.tunnels[t.TunnelID].up && cp.now().Sub(t.CreatedAt) < tunnelPatience {
			next = tunnelSoon
		}
	}
	return next
}

// managedHost is a domain whose records DokForge may keep.
type managedHost struct {
	state.PublicHost
	kind string
}

// managedHosts are the services' domains, and DokForge's own: those an Admin
// added in the dashboard, and the one it was installed with and the status
// pages' on a server with a tunnel, as somebody set the records of those before.
func (cp *ControlPlane) managedHosts(ctx context.Context, byNode map[string]state.Tunnel, owned map[string][]state.DNSRecord) ([]managedHost, error) {
	public, err := cp.store.PublicHosts(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]managedHost, 0, len(public))
	for _, h := range public {
		h.Host = strings.ToLower(h.Host)
		out = append(out, managedHost{PublicHost: h})
	}
	dashboards, err := cp.store.Dashboards(ctx)
	if err != nil || len(dashboards) == 0 {
		return out, err
	}
	pages, err := cp.store.StatusDomains(ctx)
	if err != nil {
		return nil, err
	}
	own := map[string]*managedHost{}
	add := func(host, kind, node string, always bool) {
		host = strings.ToLower(host)
		// Once DokForge has them, it keeps them, with a tunnel or without.
		if _, tunnel := byNode[node]; !always && !tunnel && len(owned[host]) == 0 {
			return
		}
		if own[host] == nil {
			own[host] = &managedHost{PublicHost: state.PublicHost{Host: host}, kind: kind}
		}
		own[host].NodeIDs = append(own[host].NodeIDs, node)
	}
	for _, node := range slices.Sorted(maps.Keys(dashboards)) {
		add(dashboards[node], "dashboard", node, false)
		for _, a := range cp.addressList() {
			add(a.Domain, "dashboard", node, true)
		}
		for _, p := range pages {
			add(p, "status_page", node, false)
		}
	}
	for _, host := range slices.Sorted(maps.Keys(own)) {
		if !slices.ContainsFunc(out, func(h managedHost) bool { return h.Host == host }) {
			out = append(out, *own[host])
		}
	}
	return out, nil
}

func (cp *ControlPlane) dnsPass(ctx context.Context, c *cloudflare.Client, tunnels []state.Tunnel) (map[string]HostDNS, error) {
	zones, err := cp.zones(ctx, c)
	if err != nil {
		return nil, err
	}
	addrs, err := cp.nodeAddresses(ctx)
	if err != nil {
		return nil, err
	}
	records, err := cp.store.DNSRecords(ctx)
	if err != nil {
		return nil, err
	}
	var spare []cloudflare.Record
	if cp.now().Sub(cp.dns.looked) >= dnsInterval {
		cp.dns.looked = cp.now()
		if records, spare, err = cp.lookAtRecords(ctx, c, records); err != nil {
			return nil, err
		}
	}
	owned := map[string][]state.DNSRecord{}
	for _, r := range records {
		owned[r.Host] = append(owned[r.Host], r)
	}
	byNode, leaving := map[string]state.Tunnel{}, map[string]bool{}
	for _, t := range tunnels {
		if t.Removing {
			leaving[t.Target()] = true
		} else {
			byNode[t.NodeID] = t
		}
	}
	hosts, err := cp.managedHosts(ctx, byNode, owned)
	if err != nil {
		return nil, err
	}

	status := map[string]HostDNS{}
	for _, h := range hosts {
		st, want := cp.hostRecords(h, zones, addrs, byNode, owned[h.Host])
		switch st.State {
		case DNSManaged:
			if err := cp.setRecords(ctx, c, &st, owned[h.Host], want, spare); err != nil {
				return nil, err
			}
		case DNSNoZone:
			if err := cp.dropRecords(ctx, c, owned[h.Host]); err != nil {
				return nil, err
			}
		default:
			// Its records keep pointing somewhere until it is known where to,
			// except to a tunnel that is going.
			var gone []state.DNSRecord
			for _, r := range owned[h.Host] {
				if leaving[r.Content] {
					gone = append(gone, r)
				}
			}
			if err := cp.dropRecords(ctx, c, gone); err != nil {
				return nil, err
			}
		}
		status[h.Host] = st
	}
	// DokForge's records that no domain wants any more.
	for host, rs := range owned {
		if _, ok := status[host]; !ok {
			if err := cp.dropRecords(ctx, c, rs); err != nil {
				return nil, err
			}
		}
	}
	return status, nil
}

// lookAtRecords compares DokForge's records with what Cloudflare has, where
// people change things too. It returns those that are still there or that
// somebody put another in the place of, and the ones that DokForge made and
// does not know of: it stopped before it wrote them down.
func (cp *ControlPlane) lookAtRecords(ctx context.Context, c *cloudflare.Client, records []state.DNSRecord) ([]state.DNSRecord, []cloudflare.Record, error) {
	live := map[string][]cloudflare.Record{}
	drift := map[string]cloudflare.Record{}
	var out []state.DNSRecord
	var spare []cloudflare.Record
	for _, r := range records {
		if _, done := live[r.ZoneID]; done {
			continue
		}
		there, err := c.ZoneRecords(ctx, r.ZoneID)
		if err != nil {
			cp.log.Warn("dns: read the records at Cloudflare", "zone", r.ZoneID, "err", err)
		}
		live[r.ZoneID] = there
		for _, l := range there {
			if madeHere(l) && !slices.ContainsFunc(records, func(r state.DNSRecord) bool { return r.RecordID == l.ID }) {
				spare = append(spare, l)
			}
		}
	}
	for _, r := range records {
		there := live[r.ZoneID]
		if there == nil { // it could not be read
			if d, ok := cp.dns.drift[r.RecordID]; ok {
				drift[r.RecordID] = d
			}
			out = append(out, r)
			continue
		}
		i := slices.IndexFunc(there, func(l cloudflare.Record) bool { return l.ID == r.RecordID && strings.EqualFold(l.Name, r.Host) })
		if i < 0 {
			// Deleted, or deleted and made again by hand.
			i = slices.IndexFunc(there, func(l cloudflare.Record) bool {
				return strings.EqualFold(l.Name, r.Host) && pointsSomewhere(l) && !madeHere(l) &&
					!slices.ContainsFunc(records, func(r state.DNSRecord) bool { return r.RecordID == l.ID })
			})
		}
		if i < 0 {
			if err := cp.store.DeleteDNSRecord(ctx, r); err != nil {
				return nil, nil, err
			}
			cp.log.Info("dns: a record was deleted at Cloudflare", "host", r.Host, "type", r.Type, "content", r.Content)
			continue
		}
		if l := there[i]; l.ID != r.RecordID || !sameRecord(l, r) || l.Proxied != r.Proxied {
			drift[r.RecordID] = l
		}
		out = append(out, r)
	}
	cp.dns.drift = drift
	return out, spare, nil
}

func madeHere(r cloudflare.Record) bool { return r.Comment == cloudflare.Comment }

func pointsSomewhere(r cloudflare.Record) bool {
	return r.Type == "A" || r.Type == "AAAA" || r.Type == "CNAME"
}

// sameRecord reports whether a record at Cloudflare points where r does. An
// IPv6 address can be written in more than one way.
func sameRecord(l cloudflare.Record, r state.DNSRecord) bool {
	if l.Type != r.Type {
		return false
	}
	a, errA := netip.ParseAddr(l.Content)
	b, errB := netip.ParseAddr(r.Content)
	if errA == nil && errB == nil {
		return a == b
	}
	return strings.EqualFold(strings.TrimSuffix(l.Content, "."), strings.TrimSuffix(r.Content, "."))
}

// hostRecords works out the records a domain should have, or why it gets
// none. have are those DokForge made for it.
func (cp *ControlPlane) hostRecords(h managedHost, zones []cloudflare.Zone, addrs map[string]state.NodeAddress, byNode map[string]state.Tunnel, have []state.DNSRecord) (HostDNS, []state.DNSRecord) {
	st := HostDNS{Host: h.Host, Project: h.Project, Environment: h.Environment, Service: h.Service, Proxied: h.Proxied, Kind: h.kind}
	zone, ok := cloudflare.ZoneFor(zones, h.Host)
	if !ok {
		st.State, st.Message = DNSNoZone, "Your Cloudflare token cannot see this domain: set its record yourself."
		if len(h.NodeIDs) > 0 && !slices.ContainsFunc(h.NodeIDs, func(id string) bool { _, has := byNode[id]; return !has }) {
			st.Message = "Your Cloudflare token cannot see this domain, so it cannot use the server's tunnel."
		}
		return st, nil
	}
	st.Zone = zone.Name
	if len(h.NodeIDs) == 0 {
		st.State, st.Message = DNSWaiting, "Its service waits for a server."
		return st, nil
	}
	now := ""
	for _, r := range have {
		if r.Type == "CNAME" {
			now = r.Content
		}
	}
	target, message, wait, tunnel := cp.throughTunnel(h.NodeIDs, byNode, zone, now)
	// Moving a name that Cloudflare has no certificate for would break it, so
	// that takes somebody who says they have one: the domain's switch.
	deep := deepName(h.Host, zone.Name)
	if tunnel && deep && !h.Proxied {
		tunnel, byNode = false, nil
		st.Note = "It does not use the server's tunnel: Cloudflare's free certificate does not cover a name with this many dots. " +
			"Use a shorter name, or buy a certificate for it at Cloudflare and then turn on Cloudflare for this domain."
	}
	if tunnel && target == "" {
		if st.State, st.Message = DNSError, message; wait {
			st.State = DNSWaiting
		}
		st.Tunnel = now != ""
		return st, nil
	}
	var want []state.DNSRecord
	add := func(typ, content string, proxied bool) {
		if content != "" && !slices.ContainsFunc(want, func(r state.DNSRecord) bool { return r.Type == typ && r.Content == content }) {
			want = append(want, state.DNSRecord{Host: h.Host, Type: typ, Content: content, ZoneID: zone.ID, Proxied: proxied})
		}
	}
	if tunnel {
		st.Tunnel = true
		add("CNAME", target, true)
	} else {
		for _, id := range h.NodeIDs {
			// A server with a tunnel may take visitors no other way.
			if _, has := byNode[id]; !has {
				add("A", addrs[id].IPv4, h.Proxied)
				add("AAAA", addrs[id].IPv6, h.Proxied)
			}
		}
	}
	if len(want) == 0 {
		st.State, st.Message = DNSNoAddress, "Its server has no known public address: set the record yourself."
		return st, nil
	}
	if deep && h.Proxied {
		st.Note = "Visitors see a security warning unless you bought a certificate for it at Cloudflare: the free one does not cover a name with this many dots."
	}
	st.State = DNSManaged
	return st, want
}

// setRecords makes a domain's records those in want. What Cloudflare refuses
// ends up in st. spare are records that DokForge made and does not know of.
func (cp *ControlPlane) setRecords(ctx context.Context, c *cloudflare.Client, st *HostDNS, have, want []state.DNSRecord, spare []cloudflare.Record) error {
	var changed []string
	have = slices.Clone(have)
	for i, r := range have {
		l, ok := cp.dns.drift[r.RecordID]
		if !ok {
			continue
		}
		w := slices.IndexFunc(want, func(w state.DNSRecord) bool { return sameRecord(l, w) })
		switch {
		case l.ID == r.RecordID && w >= 0 && !sameRecord(l, r):
			// Changed to what it should be by now.
			if err := cp.store.DeleteDNSRecord(ctx, r); err != nil {
				return err
			}
			r.Type, r.Content, r.Proxied = want[w].Type, want[w].Content, l.Proxied
			if err := cp.store.SaveDNSRecord(ctx, r); err != nil {
				return err
			}
			have[i] = r
			delete(cp.dns.drift, r.RecordID)
		case l.ID != r.RecordID || !sameRecord(l, r):
			changed = append(changed, l.Type+" "+l.Content)
		case w >= 0 && want[w].Proxied != r.Proxied: // somebody used the switch here since
		case st.Kind != "": // DokForge's own has no switch for it, and works either way
		case l.Proxied:
			st.Note = cmp.Or(st.Note, "Somebody turned on Cloudflare's proxy for it at Cloudflare. Turn on Cloudflare for this domain here too, so that both say the same.")
		default:
			st.Note = cmp.Or(st.Note, "Somebody turned off Cloudflare's proxy for it at Cloudflare. Turn off Cloudflare for this domain here too, so that both say the same.")
		}
	}
	if len(changed) > 0 {
		st.State = DNSConflict
		st.Message = fmt.Sprintf("Somebody changed it at Cloudflare to %s, and DokForge leaves that alone. Delete it there and DokForge sets its own again, or keep it.",
			strings.Join(slices.Compact(changed), ", "))
		return nil
	}
	refused := func(err error) { st.State, st.Message = DNSError, err.Error() }
	is := func(a state.DNSRecord) func(state.DNSRecord) bool {
		return func(b state.DNSRecord) bool { return a.Type == b.Type && a.Content == b.Content }
	}
	cname := func(r state.DNSRecord) bool { return r.Type == "CNAME" }
	// A name with a CNAME has no other record, so they change places at once.
	atOnce := len(have) > 0 && (slices.ContainsFunc(have, cname) || slices.ContainsFunc(want, cname)) &&
		(len(have) != len(want) || slices.ContainsFunc(want, func(w state.DNSRecord) bool { return !slices.ContainsFunc(have, is(w)) }))
	if len(have) == 0 || atOnce {
		// Take a name over only if nobody else has records for it.
		existing, err := c.Records(ctx, want[0].ZoneID, st.Host)
		if err != nil {
			refused(err)
			return nil
		}
		var others, ours []string
		for _, r := range existing {
			switch {
			case slices.ContainsFunc(have, func(h state.DNSRecord) bool { return h.RecordID == r.ID }):
				ours = append(ours, r.ID)
			case madeHere(r) && slices.ContainsFunc(want, func(w state.DNSRecord) bool { return sameRecord(r, w) }):
				spare = append(spare, r)
				ours = append(ours, r.ID)
			case pointsSomewhere(r):
				others = append(others, r.Type+" "+r.Content)
			}
		}
		if len(others) > 0 {
			st.State = DNSConflict
			st.Message = fmt.Sprintf("Cloudflare already has %s for it, which DokForge did not create. Delete it there and DokForge takes over, or keep it.",
				strings.Join(others, ", "))
			return nil
		}
		if atOnce {
			return cp.replaceRecords(ctx, c, st, ours, want)
		}
	}
	for _, w := range want {
		st.Records = append(st.Records, w.Type+" "+w.Content)
		i := slices.IndexFunc(have, is(w))
		switch {
		case i < 0:
			var rec cloudflare.Record
			var err error
			if s := slices.IndexFunc(spare, func(r cloudflare.Record) bool {
				return strings.EqualFold(r.Name, w.Host) && sameRecord(r, w)
			}); s >= 0 {
				rec = spare[s]
				w.Proxied = rec.Proxied
			} else if rec, err = c.Create(ctx, w.ZoneID, record(w)); err != nil {
				refused(err)
				continue
			}
			w.RecordID, w.CreatedAt = rec.ID, cp.now()
			if err := cp.store.SaveDNSRecord(ctx, w); err != nil {
				return err
			}
			cp.log.Info("dns: record created", "host", w.Host, "type", w.Type, "content", w.Content)
		case have[i].Proxied != w.Proxied:
			r := have[i]
			r.Proxied = w.Proxied
			rec := record(r)
			rec.ID = r.RecordID
			if err := c.Update(ctx, r.ZoneID, rec); err != nil {
				refused(err)
				continue
			}
			delete(cp.dns.drift, r.RecordID)
			if err := cp.store.SaveDNSRecord(ctx, r); err != nil {
				return err
			}
		}
	}
	if st.State != DNSManaged {
		return nil // the old ones stay until the new ones are there
	}
	var gone []state.DNSRecord
	for _, r := range have {
		if !slices.ContainsFunc(want, is(r)) {
			gone = append(gone, r)
		}
	}
	return cp.dropRecords(ctx, c, gone)
}

// replaceRecords puts want in the place of the records with the IDs, in one
// step.
func (cp *ControlPlane) replaceRecords(ctx context.Context, c *cloudflare.Client, st *HostDNS, ids []string, want []state.DNSRecord) error {
	add := make([]cloudflare.Record, len(want))
	for i, w := range want {
		add[i] = record(w)
	}
	made, err := c.Replace(ctx, want[0].ZoneID, ids, add)
	if err != nil {
		st.State, st.Message = DNSError, err.Error()
		return nil
	}
	for i, r := range made {
		want[i].RecordID, want[i].CreatedAt = r.ID, cp.now()
		st.Records = append(st.Records, want[i].Type+" "+want[i].Content)
	}
	cp.log.Info("dns: records replaced", "host", st.Host, "with", st.Records)
	return cp.store.ReplaceDNSRecords(ctx, st.Host, want)
}

func record(r state.DNSRecord) cloudflare.Record {
	return cloudflare.Record{Type: r.Type, Name: r.Host, Content: r.Content, Proxied: r.Proxied, Comment: cloudflare.Comment}
}

// dropRecords deletes records DokForge made. One that somebody changed since is
// theirs: it stays.
func (cp *ControlPlane) dropRecords(ctx context.Context, c *cloudflare.Client, records []state.DNSRecord) error {
	for _, r := range records {
		if l, ok := cp.dns.drift[r.RecordID]; ok && !sameRecord(l, r) {
			if err := cp.store.DeleteDNSRecord(ctx, r); err != nil {
				return err
			}
			continue
		}
		if err := c.Delete(ctx, r.ZoneID, r.RecordID); err != nil {
			cp.log.Warn("dns: delete a record", "host", r.Host, "err", err)
			continue
		}
		if err := cp.store.DeleteDNSRecord(ctx, r); err != nil {
			return err
		}
		cp.log.Info("dns: record deleted", "host", r.Host, "type", r.Type, "content", r.Content)
	}
	return nil
}
