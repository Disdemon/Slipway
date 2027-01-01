package controlplane

import (
	"context"
	"fmt"
	"slices"
	"strings"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
)

// Domain rules and maintenance mode: what a node's proxy does for a domain
// beyond routing it. See docs/adr/0053-domain-rules-and-maintenance.md.

// route is the route of one of a service's domains, served by workload.
func route(svc state.Service, workload string, d state.Domain) *agentv1.Route {
	r := &agentv1.Route{Domain: d.Host, Workload: workload, Port: uint32(d.Port), Proxied: d.Proxied, NoCache: d.NoCache}
	if rules := d.Rules; rules != nil {
		for _, x := range rules.Redirects {
			r.Redirects = append(r.Redirects, &agentv1.Redirect{From: x.From, To: x.To, Status: uint32(x.Status)})
		}
		r.Protected = len(rules.BasicAuth) > 0
		for _, u := range rules.BasicAuth {
			if u.Hash != "" {
				r.BasicAuth = append(r.BasicAuth, &agentv1.BasicAuthAccount{Username: u.Username, PasswordHash: u.Hash})
			}
		}
		for _, h := range rules.Headers {
			r.Headers = append(r.Headers, &agentv1.HeaderRule{Action: h.Action, Name: h.Name, Value: h.Value})
		}
	}
	r.Maintenance = maintenance(svc)
	r.TraceEvery = uint32(svc.Spec.Trace.OneIn())
	return r
}

// maintenance is the page a service in maintenance mode answers with.
func maintenance(svc state.Service) *agentv1.Maintenance {
	m := svc.Downtime()
	if !m.Enabled {
		return nil
	}
	return &agentv1.Maintenance{Title: m.Title, Message: m.Message, RetryAfterSeconds: uint32(m.RetryAfter), Allow: m.Allow}
}

// answersAlone reports whether a domain of the service answers some requests
// with nothing running behind it.
func answersAlone(svc state.Service) bool {
	return svc.Maintaining() || slices.ContainsFunc(svc.Domains, func(d state.Domain) bool {
		return d.Rules != nil && len(d.Rules.Redirects)+len(d.Rules.Paths) > 0
	})
}

// closeForOldAgent leaves out the routes that must not be served without
// their password or maintenance page, for an agent that applies neither:
// their domains answer 404 until the server is upgraded.
func (cp *ControlPlane) closeForOldAgent(node state.Node, doc *agentv1.DesiredState) {
	doc.Routes = slices.DeleteFunc(doc.Routes, func(r *agentv1.Route) bool {
		closed := r.GetProtected() || r.GetMaintenance() != nil
		if closed {
			cp.log.Warn("domain left out: the server's agent is too old for its password or maintenance mode; upgrade it",
				"node_id", node.ID, "domain", r.GetDomain())
		}
		return closed
	})
}

// refuseOldServers refuses to protect a service that has a replica on a
// server whose agent would not.
func (cp *ControlPlane) refuseOldServers(ctx context.Context, svc state.Service) error {
	for _, p := range svc.Placements() {
		if p.NodeID != "" && cp.hub.lacksEdgeRules(p.NodeID) {
			return &invalidArgError{fmt.Errorf("server %s runs an agent too old for passwords and maintenance mode; upgrade it first",
				cp.serverName(ctx, p.NodeID))}
		}
	}
	return nil
}

// serviceWithDomain finds the service of a project that has a domain.
func (cp *ControlPlane) serviceWithDomain(ctx context.Context, project, host string) (state.Service, error) {
	services, err := cp.store.ListServices(ctx, project, "")
	if err != nil {
		return state.Service{}, storeErr(err)
	}
	for _, svc := range services {
		if slices.ContainsFunc(svc.Domains, func(d state.Domain) bool { return strings.EqualFold(d.Host, host) }) {
			return svc, nil
		}
	}
	return state.Service{}, storeErr(fmt.Errorf("no domain %s in project %s: %w", host, project, state.ErrNotFound))
}

// DomainRules returns the rules of a domain of a service in project.
func (cp *ControlPlane) DomainRules(ctx context.Context, project, host string) (state.EdgeRules, error) {
	svc, err := cp.serviceWithDomain(ctx, project, host)
	if err != nil {
		return state.EdgeRules{}, err
	}
	for _, d := range svc.Domains {
		if strings.EqualFold(d.Host, host) && d.Rules != nil {
			return *d.Rules, nil
		}
	}
	return state.EdgeRules{}, nil
}

// SetDomainRules replaces the redirects, basic auth, response headers and
// paths of a domain. The service is not deployed again.
func (cp *ControlPlane) SetDomainRules(ctx context.Context, project, host string, rules state.EdgeRules) (state.EdgeRules, error) {
	if len(rules.BasicAuth)+len(rules.Paths) > 0 {
		svc, err := cp.serviceWithDomain(ctx, project, host)
		if err != nil {
			return state.EdgeRules{}, err
		}
		if len(rules.BasicAuth) > 0 {
			if err := cp.refuseOldServers(ctx, svc); err != nil {
				return state.EdgeRules{}, err
			}
		}
		if len(rules.Paths) > 0 {
			for _, p := range svc.Placements() {
				if p.NodeID != "" && cp.hub.lacksPaths(p.NodeID) {
					return state.EdgeRules{}, &invalidArgError{fmt.Errorf("server %s runs an agent too old to send a path to another service; upgrade it first",
						cp.serverName(ctx, p.NodeID))}
				}
			}
		}
	}
	svc, change, err := cp.store.SetDomainRules(ctx, project, host, rules, cp.now())
	if err != nil {
		return state.EdgeRules{}, storeErr(err)
	}
	cp.changed(svc, change)
	// Its uptime checks expect a password prompt, or no longer do.
	cp.uptimeChanged(svc.Project)
	cp.log.Info("domain rules set", "service", svc.Label(), "domain", host)
	return cp.DomainRules(ctx, project, host)
}

// SetMaintenance turns a service's maintenance mode on or off.
func (cp *ControlPlane) SetMaintenance(ctx context.Context, project, env, name string, c state.MaintenanceChange) (ServiceView, error) {
	if c.Enabled {
		cur, err := cp.store.GetService(ctx, project, env, name)
		if err != nil {
			return ServiceView{}, storeErr(err)
		}
		if err := cp.refuseOldServers(ctx, cur); err != nil {
			return ServiceView{}, err
		}
	}
	svc, change, err := cp.store.SetMaintenance(ctx, project, env, name, c, cp.now())
	if err != nil {
		return ServiceView{}, storeErr(err)
	}
	cp.changed(svc, change)
	// Its uptime checks and alerts follow at once.
	cp.uptimeChanged(svc.Project)
	select {
	case cp.alertNow <- struct{}{}:
	default:
	}
	cp.log.Info("maintenance mode", "service", svc.Label(), "on", svc.Maintaining())
	return cp.view(svc, cp.reports.workloads(svc.NodeID)), nil
}
