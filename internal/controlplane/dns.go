package controlplane

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/Slipway/internal/cloudflare"
	"github.com/Disdemon/Slipway/internal/state"
)

// DNS records for every domain, through Cloudflare. Slipway creates the
// A and AAAA records of a domain in a zone the token can edit, pointing at
// the servers that serve it, and changes or deletes only the records it
// created. See docs/adr/0044-cloud-servers-dns-and-wildcards.md.

const (
	// dnsInterval is how often records are checked without a change.
	dnsInterval = 5 * time.Minute
	// zonesTTL is how long the zone list is kept.
	zonesTTL = 10 * time.Minute
)

// The states of a domain's DNS.
const (
	DNSManaged   = "managed"    // Slipway's records point at its servers
	DNSConflict  = "conflict"   // a record Slipway did not create is there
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
}

// HostDNS is what Slipway did about a domain's records.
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
}

// DNSStatus is the DNS automation as the API shows it.
type DNSStatus struct {
	Configured bool              `json:"configured"`
	UpdatedAt  *time.Time        `json:"updated_at,omitempty"`
	Zones      []cloudflare.Zone `json:"zones"`
	Hosts      []HostDNS         `json:"hosts"`
	CheckedAt  *time.Time        `json:"checked_at,omitempty"`
	Error      string            `json:"error,omitempty"`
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
	cp.dns.mu.Unlock()
	cp.reconcileDNS(ctx)
	cp.kickCerts()
	return cp.DNSStatus(ctx)
}

// DeleteDNSToken forgets the Cloudflare token. The records Slipway made
// stay at Cloudflare; it no longer changes them.
func (cp *ControlPlane) DeleteDNSToken(ctx context.Context) error {
	if err := cp.store.DeleteDNSToken(ctx); err != nil {
		return err
	}
	cp.dns.mu.Lock()
	cp.dns.zones, cp.dns.hosts, cp.dns.err = nil, nil, ""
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
	cp.dns.mu.Lock()
	defer cp.dns.mu.Unlock()
	if cp.dns.zones != nil {
		st.Zones = cp.dns.zones
	}
	for _, h := range cp.dns.hosts {
		st.Hosts = append(st.Hosts, h)
	}
	slices.SortFunc(st.Hosts, func(a, b HostDNS) int { return strings.Compare(a.Host, b.Host) })
	if !cp.dns.checked.IsZero() {
		t := cp.dns.checked
		st.CheckedAt = &t
	}
	st.Error = cp.dns.err
	return st, nil
}

// HostDNSStatus says what was done about one domain's records; ok is false
// if nothing is known.
func (cp *ControlPlane) HostDNSStatus(host string) (HostDNS, bool) {
	cp.dns.mu.Lock()
	defer cp.dns.mu.Unlock()
	h, ok := cp.dns.hosts[strings.ToLower(host)]
	return h, ok
}

// SetDomainProxied says whether a domain's records go through Cloudflare's
// proxy. The service is not deployed again.
func (cp *ControlPlane) SetDomainProxied(ctx context.Context, project, host string, proxied bool) error {
	if err := cp.store.SetDomainProxied(ctx, project, host, proxied); err != nil {
		return err
	}
	cp.kickDNS()
	cp.emit(EventService, project, "", "")
	return nil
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
	t := time.NewTicker(dnsInterval)
	defer t.Stop()
	for {
		cp.reconcileDNS(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-cp.dns.kick:
			// Let a burst of changes settle.
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
			}
		}
	}
}

type recordKey struct{ host, typ, content string }

// reconcileDNS makes the records Slipway manages match the domains.
func (cp *ControlPlane) reconcileDNS(ctx context.Context) {
	c, err := cp.dnsClient(ctx)
	if err != nil || c == nil {
		return
	}
	cp.dnsBusy.Lock()
	defer cp.dnsBusy.Unlock()
	hosts, err := cp.dnsPass(ctx, c)
	cp.dns.mu.Lock()
	defer cp.dns.mu.Unlock()
	cp.dns.checked = cp.now()
	if err != nil {
		cp.dns.err = err.Error()
		cp.log.Warn("dns: update records", "err", err)
		return
	}
	cp.dns.err = ""
	cp.dns.hosts = hosts
}

func (cp *ControlPlane) dnsPass(ctx context.Context, c *cloudflare.Client) (map[string]HostDNS, error) {
	zones, err := cp.zones(ctx, c)
	if err != nil {
		return nil, err
	}
	public, err := cp.store.PublicHosts(ctx)
	if err != nil {
		return nil, err
	}
	addrs, err := cp.store.NodeAddresses(ctx)
	if err != nil {
		return nil, err
	}
	owned, err := cp.store.DNSRecords(ctx)
	if err != nil {
		return nil, err
	}
	have := map[recordKey]state.DNSRecord{}
	ownedHosts := map[string]bool{}
	for _, r := range owned {
		have[recordKey{r.Host, r.Type, r.Content}] = r
		ownedHosts[r.Host] = true
	}

	status := map[string]HostDNS{}
	want := map[recordKey]state.DNSRecord{}
	for _, h := range public {
		host := strings.ToLower(h.Host)
		st := HostDNS{Host: host, Project: h.Project, Environment: h.Environment, Service: h.Service, Proxied: h.Proxied}
		zone, ok := cloudflare.ZoneFor(zones, host)
		if !ok {
			st.State, st.Message = DNSNoZone, "No Cloudflare zone the token can edit has this domain: set its record yourself."
			status[host] = st
			continue
		}
		st.Zone = zone.Name
		if len(h.NodeIDs) == 0 {
			st.State, st.Message = DNSWaiting, "Its service waits for a server."
			status[host] = st
			continue
		}
		var targets []recordKey
		for _, id := range h.NodeIDs {
			a := addrs[id]
			if a.IPv4 != "" && !slices.Contains(targets, recordKey{host, "A", a.IPv4}) {
				targets = append(targets, recordKey{host, "A", a.IPv4})
			}
			if a.IPv6 != "" && !slices.Contains(targets, recordKey{host, "AAAA", a.IPv6}) {
				targets = append(targets, recordKey{host, "AAAA", a.IPv6})
			}
		}
		if len(targets) == 0 {
			st.State, st.Message = DNSNoAddress, "Its server has no known public address: set the record yourself."
			status[host] = st
			continue
		}
		if !ownedHosts[host] {
			// Take a name over only if nobody else has records for it.
			existing, err := c.Records(ctx, zone.ID, host)
			if err != nil {
				st.State, st.Message = DNSError, err.Error()
				status[host] = st
				continue
			}
			var others []string
			for _, r := range existing {
				if r.Type == "A" || r.Type == "AAAA" || r.Type == "CNAME" {
					others = append(others, r.Type+" "+r.Content)
				}
			}
			if len(others) > 0 {
				st.State = DNSConflict
				st.Message = fmt.Sprintf("Cloudflare already has %s for it, which Slipway did not create. Delete it there and Slipway takes over, or keep it.",
					strings.Join(others, ", "))
				status[host] = st
				continue
			}
		}
		for _, k := range targets {
			want[k] = state.DNSRecord{Host: host, Type: k.typ, Content: k.content, ZoneID: zone.ID, Proxied: h.Proxied}
			st.Records = append(st.Records, k.typ+" "+k.content)
		}
		st.State = DNSManaged
		status[host] = st
	}

	now := cp.now()
	fail := func(host string, err error) {
		st := status[host]
		st.State, st.Message = DNSError, err.Error()
		status[host] = st
	}
	// Create what is missing; fix what changed.
	for k, w := range want {
		r, ok := have[k]
		switch {
		case !ok:
			rec, err := c.Create(ctx, w.ZoneID, cloudflare.Record{Type: w.Type, Name: w.Host, Content: w.Content, Proxied: w.Proxied, Comment: cloudflare.Comment})
			if err != nil {
				fail(w.Host, err)
				continue
			}
			w.RecordID, w.CreatedAt = rec.ID, now
			if err := cp.store.SaveDNSRecord(ctx, w); err != nil {
				return nil, err
			}
			cp.log.Info("dns: record created", "host", w.Host, "type", w.Type, "content", w.Content)
		case r.Proxied != w.Proxied:
			if err := c.Update(ctx, r.ZoneID, cloudflare.Record{ID: r.RecordID, Type: r.Type, Name: r.Host, Content: r.Content,
				Proxied: w.Proxied, Comment: cloudflare.Comment}); err != nil {
				fail(w.Host, err)
				continue
			}
			r.Proxied = w.Proxied
			if err := cp.store.SaveDNSRecord(ctx, r); err != nil {
				return nil, err
			}
		}
	}
	// Delete Slipway's records that no domain wants any more.
	for k, r := range have {
		if _, ok := want[k]; ok {
			continue
		}
		if st, ok := status[r.Host]; ok && (st.State == DNSError || st.State == DNSNoAddress || st.State == DNSWaiting) {
			continue // keep pointing somewhere until it is known where
		}
		if err := c.Delete(ctx, r.ZoneID, r.RecordID); err != nil {
			cp.log.Warn("dns: delete a record", "host", r.Host, "err", err)
			continue
		}
		if err := cp.store.DeleteDNSRecord(ctx, r); err != nil {
			return nil, err
		}
		cp.log.Info("dns: record deleted", "host", r.Host, "type", r.Type, "content", r.Content)
	}
	return status, nil
}
