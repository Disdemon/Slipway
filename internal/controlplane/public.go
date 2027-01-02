package controlplane

import (
	"context"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
)

// Public access to databases. See docs/adr/0036-public-databases.md.

// SetPublicAccess turns a database's public port on, with the IPv4 networks
// allowed to connect (none: any), or off. The database restarts with its
// TLS on, or off.
func (cp *ControlPlane) SetPublicAccess(ctx context.Context, project, env, name string, on bool, allow []string) (ServiceView, error) {
	svc, change, err := cp.store.SetPublicAccess(ctx, project, env, name, on, allow, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.changed(svc, change)
	if svc.Public != nil {
		cp.log.Info("database public", "service", svc.Label(), "port", svc.Public.Port, "allow", svc.Public.Allow)
	} else {
		cp.log.Info("database private", "service", svc.Label())
	}
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}

// publicPorts are the public ports of a node's databases that only some
// networks may reach, for its firewall.
func publicPorts(services []state.Service) []*agentv1.PublicPort {
	var out []*agentv1.PublicPort
	for _, svc := range services {
		if p := svc.Public; p != nil && svc.Database != nil && len(p.Allow) > 0 {
			out = append(out, &agentv1.PublicPort{Port: uint32(p.Port), Allow: p.Allow})
		}
	}
	return out
}
