package controlplane

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strings"

	"github.com/Disdemon/Slipway/internal/state"
)

// checkDomain refuses a domain that something of Slipway's already serves.
func (cp *ControlPlane) checkDomain(ctx context.Context, host string) error {
	if own := cp.dashboardHost(); own != "" && strings.EqualFold(host, own) {
		return fmt.Errorf("%w: %s is the dashboard's own domain", ErrInvalidArgument, host)
	}
	if cp.statusDomainTaken(ctx, host) {
		return fmt.Errorf("%w: %s is a status page's domain", ErrInvalidArgument, host)
	}
	return nil
}

// SetServiceDomain adds a domain to a service, or changes the port of one.
func (cp *ControlPlane) SetServiceDomain(ctx context.Context, project, env, name string, d state.Domain) (ServiceView, error) {
	if err := cp.checkDomain(ctx, strings.TrimSpace(d.Host)); err != nil {
		return ServiceView{}, err
	}
	svc, change, err := cp.store.SetServiceDomain(ctx, project, env, name, d, cp.now())
	return cp.serviceChanged(svc, change, err, "domain set", "domain", d.Host)
}

// RemoveServiceDomain takes a domain off a service.
func (cp *ControlPlane) RemoveServiceDomain(ctx context.Context, project, env, name, host string) (ServiceView, error) {
	svc, change, err := cp.store.RemoveServiceDomain(ctx, project, env, name, host, cp.now())
	return cp.serviceChanged(svc, change, err, "domain removed", "domain", host)
}

// SetImage makes a service run another image.
func (cp *ControlPlane) SetImage(ctx context.Context, project, env, name, image string) (ServiceView, error) {
	svc, change, err := cp.store.SetImage(ctx, project, env, name, image, cp.now())
	return cp.serviceChanged(svc, change, err, "image set", "image", image)
}

// serviceChanged tells the nodes about a saved change and returns the service.
func (cp *ControlPlane) serviceChanged(svc state.Service, change state.Change, err error, what string, args ...any) (ServiceView, error) {
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.changed(svc, change)
	cp.log.Info(what, append([]any{"service", svc.Label()}, args...)...)
	view := cp.view(svc, cp.reports.workloads(svc.NodeID))
	view.Notes = notRebuiltNotes(change)
	return view, nil
}

// FreeDomain is an address that works with no DNS to set up: a name under
// sslip.io, whose DNS answers with the IP address in the name. Host is empty
// when there is none to offer, and Message says why.
type FreeDomain struct {
	Host   string `json:"host"`
	Server string `json:"server,omitempty"`
	// Address is the server's, for the DNS records of any other domain.
	Address string `json:"address,omitempty"`
	Message string `json:"message,omitempty"`
}

// FreeDomain offers an address for a service, which need not exist yet. It
// carries the address of the service's server, so a new service gets one
// only when there is a single server it can go to.
func (cp *ControlPlane) FreeDomain(ctx context.Context, project, env, name string) (FreeDomain, error) {
	if !state.ValidServiceName(name) {
		return FreeDomain{}, fmt.Errorf("%w: service name %q must be lowercase letters, digits and dashes, at most 32 characters", ErrInvalidArgument, name)
	}
	nodes, err := cp.ListNodes(ctx)
	if err != nil {
		return FreeDomain{}, err
	}
	node := ""
	if svc, err := cp.store.GetService(ctx, project, env, name); err == nil {
		node = svc.NodeID
	}
	if node == "" {
		switch len(nodes) {
		case 0:
			return FreeDomain{Message: "Add a server first: the address points at it."}, nil
		case 1:
			node = nodes[0].ID
		default:
			return FreeDomain{Message: "Deploy it first: the address depends on which server it goes to."}, nil
		}
	}
	addrs, err := cp.nodeAddresses(ctx)
	if err != nil {
		return FreeDomain{}, err
	}
	out := FreeDomain{}
	for _, n := range nodes {
		if n.ID == node {
			out.Server = n.Hostname
		}
	}
	ip := addrs[node].IPv4
	if ip == "" {
		out.Message = "Slipway does not know a public IP address of its server, so it has no address to offer. Use a domain of your own."
		return out, nil
	}
	out.Address = ip
	out.Host = freeHost(project, env, name, ip)
	return out, nil
}

// freeHost is name's address under sslip.io on the server at ip.
func freeHost(project, env, name, ip string) string {
	label := name + "-" + project
	if env != "" && env != state.DefaultEnvironment {
		label = name + "-" + env + "-" + project
	}
	if len(label) > 63 {
		label = strings.TrimRight(label[:63], "-")
	}
	return label + "." + strings.ReplaceAll(ip, ".", "-") + ".sslip.io"
}

var sslipRe = regexp.MustCompile(`(?:^|\.)(\d{1,3})-(\d{1,3})-(\d{1,3})-(\d{1,3})\.sslip\.io$`)

// nodeAddresses is where each node can be reached from the internet. The
// agent on slipd's own server connects over loopback, and is known by the
// name slipd advertises: its address is the one in that name, for an install
// without a domain, or else the one this server reaches the internet from.
func (cp *ControlPlane) nodeAddresses(ctx context.Context) (map[string]state.NodeAddress, error) {
	addrs, err := cp.store.NodeAddresses(ctx)
	if err != nil {
		return nil, err
	}
	own, _, err := net.SplitHostPort(cp.agentEndpoint)
	if err != nil || own == "" {
		return addrs, nil
	}
	for id, a := range addrs {
		if a.IPv4 != "" || a.IPv6 != "" || !strings.EqualFold(a.Host, own) {
			continue
		}
		if m := sslipRe.FindStringSubmatch(strings.ToLower(own)); m != nil {
			a.IPv4 = publicIPv4(strings.Join(m[1:], "."))
		} else {
			a.IPv4 = publicIPv4(cp.outboundIP())
		}
		addrs[id] = a
	}
	return addrs, nil
}

// publicIPv4 is s if it is an IPv4 address the internet can reach, or "".
func publicIPv4(s string) string {
	ip, err := netip.ParseAddr(s)
	if err != nil || !ip.Is4() || !ip.IsGlobalUnicast() || ip.IsPrivate() || netip.MustParsePrefix("100.64.0.0/10").Contains(ip) {
		return ""
	}
	return ip.String()
}

// outboundIP is the address this server reaches the internet from, as the
// installer finds it. Connecting a UDP socket sends nothing.
func outboundIP() string {
	c, err := net.Dial("udp4", "1.1.1.1:53")
	if err != nil {
		return ""
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).IP.String()
}

// ChangeSettings changes how a service's container runs.
func (cp *ControlPlane) ChangeSettings(ctx context.Context, project, env, name string, ch state.SettingsChange) (ServiceView, error) {
	if ch.WaitFor != nil {
		if err := cp.checkWaitFor(ctx, project, env, *ch.WaitFor); err != nil {
			return ServiceView{}, err
		}
	}
	svc, change, err := cp.store.ChangeSettings(ctx, project, env, name, ch, cp.now())
	return cp.serviceChanged(svc, change, err, "service settings changed")
}

// SetFile adds a config file to a service, or replaces its content.
func (cp *ControlPlane) SetFile(ctx context.Context, project, env, name string, f state.FileChange) (ServiceView, error) {
	svc, change, err := cp.store.SetFile(ctx, project, env, name, f, cp.now())
	return cp.serviceChanged(svc, change, err, "config file set", "path", f.Path)
}

// RemoveFile takes a config file off a service.
func (cp *ControlPlane) RemoveFile(ctx context.Context, project, env, name, path string) (ServiceView, error) {
	svc, change, err := cp.store.RemoveFile(ctx, project, env, name, path, cp.now())
	return cp.serviceChanged(svc, change, err, "config file removed", "path", path)
}
