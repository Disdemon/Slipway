package controlplane

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/Slipway/internal/state"
)

// After a move, the old server passes visitors on until the service's
// domains point at the new one. MoveDNS says which still do not.

// Where a domain of a moved service points.
const (
	PointsNew     = "new"     // at the server the service runs on
	PointsOld     = "old"     // at a server it moved off
	PointsOther   = "other"   // somewhere else, such as a proxy in front
	PointsNowhere = "none"    // it has no address record
	PointsUnknown = "unknown" // the lookup failed, or the servers' addresses are not known
)

// MoveHost is where one domain points.
type MoveHost struct {
	Host   string `json:"host"`
	Points string `json:"points"`
	// Free is a name with its server's address in it, which can never point
	// at another one.
	Free bool `json:"free,omitempty"`
	// Managed is true when Slipway changes the domain's records itself.
	Managed bool `json:"managed,omitempty"`
}

// MoveDNS is where a moved service's domains point.
type MoveDNS struct {
	// Address is the public address of the service's server, or empty when
	// Slipway does not know one.
	Address string     `json:"address,omitempty"`
	Hosts   []MoveHost `json:"hosts"`
}

const lookupTimeout = 4 * time.Second

// lookupHost asks this server's DNS for a name's addresses; tests replace it.
func lookupHost(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// MoveDNS looks up the domains of a service that moved.
func (cp *ControlPlane) MoveDNS(ctx context.Context, project, env, name string) (MoveDNS, error) {
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return MoveDNS{}, storeErr(err)
	}
	return cp.moveDNS(ctx, svc)
}

func (cp *ControlPlane) moveDNS(ctx context.Context, svc state.Service) (MoveDNS, error) {
	addrs, err := cp.nodeAddresses(ctx)
	if err != nil {
		return MoveDNS{}, err
	}
	here := addrs[svc.NodeID]
	out := MoveDNS{Address: here.IPv4, Hosts: make([]MoveHost, len(svc.Domains))}
	if out.Address == "" {
		out.Address = here.IPv6
	}
	at := func(ip netip.Addr, a state.NodeAddress) bool {
		s := ip.Unmap().String()
		return s == a.IPv4 || s == a.IPv6
	}
	var wg sync.WaitGroup
	for i, d := range svc.Domains {
		h := &out.Hosts[i]
		h.Host, h.Free = d.Host, sslipRe.MatchString(d.Host)
		if st, ok := cp.HostDNSStatus(d.Host); ok {
			h.Managed = st.State == DNSManaged
		}
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
			defer cancel()
			// Any name under a wildcard has the wildcard's records.
			ips, err := cp.lookupHost(ctx, strings.Replace(d.Host, "*.", "slipway-check.", 1))
			var missing *net.DNSError
			switch {
			case errors.As(err, &missing) && missing.IsNotFound, err == nil && len(ips) == 0:
				h.Points = PointsNowhere
			case err != nil:
				h.Points = PointsUnknown
			case slices.ContainsFunc(ips, func(ip netip.Addr) bool {
				return slices.ContainsFunc(svc.Forwarders(), func(id string) bool { return at(ip, addrs[id]) })
			}):
				// One address of several still at the old server is enough to
				// send visitors there.
				h.Points = PointsOld
			case slices.ContainsFunc(ips, func(ip netip.Addr) bool { return at(ip, here) }):
				h.Points = PointsNew
			case out.Address == "":
				h.Points = PointsUnknown
			default:
				h.Points = PointsOther
			}
		})
	}
	wg.Wait()
	return out, nil
}

// stillVisited refuses to end the passing on while a domain points at the
// old server: its visitors would find nothing there.
func (cp *ControlPlane) stillVisited(ctx context.Context, svc state.Service) error {
	if len(svc.Forwarders()) == 0 {
		return nil
	}
	dns, err := cp.moveDNS(ctx, svc)
	if err != nil {
		return err
	}
	for _, h := range dns.Hosts {
		if h.Points == PointsOld {
			return &invalidArgError{fmt.Errorf("%s still points at the old server, so its visitors would get an error. Change its DNS first, or clean up anyway with force", h.Host)}
		}
	}
	return nil
}
