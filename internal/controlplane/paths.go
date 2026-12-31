package controlplane

import (
	"context"
	"net"
	"slices"
	"strconv"
	"strings"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/state"
)

// pathState tells a node who answers the paths of its domains that lead to
// other services: their containers on the node, and their addresses on the
// mesh elsewhere. A path that leads nowhere, as when its service was deleted,
// answers 503. See docs/adr/0079-domains-with-paths.md.
func (cp *ControlPlane) pathState(ctx context.Context, doc *agentv1.DesiredState, services, passing []state.Service) error {
	type place struct{ project, environment string }
	found := map[place][]state.Service{}
	for _, svc := range slices.Concat(services, passing) {
		for _, d := range svc.Domains {
			if d.Rules == nil || len(d.Rules.Paths) == 0 {
				continue
			}
			i := slices.IndexFunc(doc.Routes, func(r *agentv1.Route) bool { return strings.EqualFold(r.GetDomain(), d.Host) })
			if i < 0 || len(doc.Routes[i].Paths) > 0 {
				continue // not served here, or done for another replica
			}
			at := place{svc.Project, svc.Environment}
			if _, ok := found[at]; !ok {
				all, err := cp.store.ListServices(ctx, svc.Project, svc.Environment)
				if err != nil {
					return err
				}
				found[at] = all
			}
			for _, p := range d.Rules.Paths {
				route := &agentv1.Route{Domain: d.Host, Port: uint32(p.Port)}
				if n := slices.IndexFunc(found[at], func(s state.Service) bool { return s.Name == p.To(svc) }); n >= 0 {
					cp.leadTo(route, doc.GetNodeId(), found[at][n])
				}
				doc.Routes[i].Paths = append(doc.Routes[i].Paths, &agentv1.PathRoute{Path: p.Path, Strip: p.Strip, Route: route})
			}
		}
	}
	return nil
}

// leadTo fills in who answers a path on a node.
func (cp *ControlPlane) leadTo(r *agentv1.Route, nodeID string, svc state.Service) {
	if svc.Database != nil || svc.Spec.Once != nil {
		return // neither can be visited
	}
	r.Workload = svc.WorkloadName()
	port := strconv.FormatUint(uint64(r.GetPort()), 10)
	for _, p := range svc.Placements() {
		name := svc.AsReplica(p.Ordinal, p.NodeID).WorkloadName()
		switch {
		case p.NodeID == "" || svc.Leaving(p.Ordinal) && p.NodeID != nodeID:
		case p.NodeID == nodeID:
			if name != r.Workload {
				r.LocalWorkloads = append(r.LocalWorkloads, name)
			}
		default:
			if a := cp.reports.workloads(p.NodeID)[name].GetAddress(); a != "" {
				r.RemoteUpstreams = append(r.RemoteUpstreams, net.JoinHostPort(a, port))
			}
		}
	}
	r.Maintenance = maintenance(svc)
	r.TraceEvery = uint32(svc.Spec.Trace.OneIn())
}
