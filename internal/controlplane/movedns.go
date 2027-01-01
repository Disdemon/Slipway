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

	"github.com/Disdemon/DokForge/internal/state"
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
	// Managed is true when DokForge changes the domain's records itself.
	Managed bool `json:"managed,omitempty"`
}

// MoveDNS is where a moved service's domains point.
type MoveDNS struct {
	// Address is the public address of the service's server, or empty when
	// DokForge does not know one.
	Address string     `json:"address,omitempty"`
	Hosts   []MoveHost `json:"hosts"`
	// Keep is every reason not to delete yet what the moves left, for whoever
	// is about to insist on it.
	Keep []string `json:"keep,omitempty"`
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
	out, err := cp.moveDNS(ctx, svc)
	if err == nil {
		out.Keep = cp.notYet(ctx, svc, out)
	}
	return out, err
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
			ips, err := cp.lookupHost(ctx, strings.Replace(d.Host, "*.", "dokforge-check.", 1))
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

// notYet says why what a service's moves left should stay for now.
func (cp *ControlPlane) notYet(ctx context.Context, svc state.Service, dns MoveDNS) []string {
	var out []string
	kept := slices.ContainsFunc(svc.Moves, func(m state.Move) bool { return m.Cleanup == state.CopyKept })
	if svc.Strayed() {
		out = append(out, fmt.Sprintf("the copy of %s's files on the other server may be the only one with what is in it, and deleting it is final", svc.Name))
	}
	if kept && svc.NodeID != "" && !cp.connected(svc.NodeID) {
		out = append(out, fmt.Sprintf("server %s, which has the files %s uses, is not connected; if it does not come back, the other copy is all there is", cp.serverName(ctx, svc.NodeID), svc.Name))
	}
	// Once the passing on ends, visitors find nothing at the old server.
	var visited []string
	for _, h := range dns.Hosts {
		if h.Points == PointsOld {
			visited = append(visited, h.Host)
		}
	}
	if len(visited) > 0 {
		out = append(out, "the DNS of "+strings.Join(visited, ", ")+" still points at the old server, so visitors would get an error. Change it first")
	}
	return out
}
