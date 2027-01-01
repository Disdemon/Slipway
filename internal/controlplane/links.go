package controlplane

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/version"
)

// Links: what an environment's services send each other over their private
// network. See docs/adr/0102-traffic-between-apps.md.

// linkCounting remembers whether each node counts links, as it last said, and
// why not. A node says so every minute.
type linkCounting struct {
	mu   sync.Mutex
	byID map[string]string // empty when it does
}

func (l *linkCounting) set(nodeID string, s *agentv1.MetricsSample) {
	if s.GetLinkCounting() == agentv1.LinkCounting_LINK_COUNTING_UNSPECIFIED {
		return
	}
	why := ""
	if s.GetLinkCounting() == agentv1.LinkCounting_LINK_COUNTING_FAILED {
		why = cmp.Or(clean(s.GetLinkError()), "it could not start")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.byID == nil {
		l.byID = map[string]string{}
	}
	l.byID[nodeID] = why
}

// why returns why a node does not count links, and whether it said anything.
func (l *linkCounting) why(nodeID string) (string, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	w, ok := l.byID[nodeID]
	return w, ok
}

// linkSamples are what a node's workloads sent in a minute. A workload on
// another node is known by the address that one last reported.
func (cp *ControlPlane) linkSamples(sm *agentv1.MetricsSample, at time.Time, mine map[string]*agentv1.WorkloadStatus, byAddress func(string) string) []state.LinkSample {
	sums := map[[2]string]*state.LinkSample{}
	var out []state.LinkSample
	for _, l := range sm.GetLinks() {
		from, to := clean(l.GetFrom()), clean(l.GetTo())
		if _, ok := mine[from]; !ok {
			continue
		}
		if to == "" {
			to = byAddress(l.GetToAddress())
		} else if _, ok := mine[to]; !ok {
			continue
		}
		if to == "" || to == from {
			continue
		}
		s := sums[[2]string{from, to}]
		if s == nil {
			s = &state.LinkSample{Workload: from, Peer: to, At: at}
			sums[[2]string{from, to}] = s
		}
		s.Bytes += size(l.GetBytes())
		s.Opened += size(l.GetOpened())
	}
	for _, s := range sums {
		out = append(out, *s)
	}
	return out
}

// workloadAt finds the workload that has an address in the mesh.
func (r *reports) workloadAt() func(address string) string {
	var known map[string]string
	return func(address string) string {
		if address == "" {
			return ""
		}
		if known == nil {
			known = map[string]string{}
			r.mu.Lock()
			for _, rep := range r.byID {
				for _, w := range rep.req.GetWorkloads() {
					if a := w.GetAddress(); a != "" {
						known[a] = w.GetName()
					}
				}
			}
			r.mu.Unlock()
		}
		return known[address]
	}
}

// Link is the traffic between two services. From is the one that starts the
// connections.
type Link struct {
	From string `json:"from"`
	To   string `json:"to"`
	// Sent went from From to To, and Received came back, in bytes. Both
	// count the headers of the packets.
	Sent     uint64 `json:"sent"`
	Received uint64 `json:"received"`
	// Opened is how many connections From started.
	Opened uint64 `json:"opened"`
	// Counts is the bytes of both directions in each step.
	Counts []uint64 `json:"counts"`
	// Guessed is set when no connection was started in this time, because
	// they are kept open: From is then the one more likely to have.
	Guessed bool `json:"guessed,omitempty"`
}

// EnvLinks is the traffic between an environment's services, busiest first.
type EnvLinks struct {
	Range string    `json:"range"`
	Step  int       `json:"step_seconds"`
	From  time.Time `json:"from"`
	Links []Link    `json:"links"`
	// Uncounted names the servers that do not count it, and why.
	Uncounted []DrainTest `json:"uncounted,omitempty"`
}

// EnvironmentLinks returns the traffic between an environment's services over
// a range.
func (cp *ControlPlane) EnvironmentLinks(ctx context.Context, project, env, rng string) (EnvLinks, error) {
	r, from, steps, err := cp.trafficSpan(rng)
	if err != nil {
		return EnvLinks{}, err
	}
	list, err := cp.envServices(ctx, project, env, nil)
	if err != nil {
		return EnvLinks{}, err
	}
	var workloads []string
	of := map[string]state.Service{}
	nodes := map[string]bool{}
	for _, svc := range list {
		for _, w := range append(workloadsOf(svc), failoverNames(svc)...) {
			workloads = append(workloads, w)
			of[w] = svc
		}
		for _, p := range svc.Placements() {
			nodes[p.NodeID] = true
		}
	}
	samples, err := cp.store.Links(ctx, workloads, from, r.Step)
	if err != nil {
		return EnvLinks{}, err
	}
	// Each pair once, by name, with what went each way.
	type pair struct{ a, b string }
	type sums struct {
		bytes, opened [2]uint64 // by a, by b
		counts        []uint64
	}
	pairs := map[pair]*sums{}
	databases := map[string]bool{}
	for _, s := range samples {
		i := int(s.At.Sub(from) / r.Step)
		x, y := of[s.Workload], of[s.Peer]
		if i < 0 || i >= steps || x.Name == y.Name {
			continue // Replicas of one service may talk to each other.
		}
		databases[x.Name], databases[y.Name] = x.Database != nil, y.Database != nil
		p, way := pair{x.Name, y.Name}, 0
		if y.Name < x.Name {
			p, way = pair{y.Name, x.Name}, 1
		}
		if pairs[p] == nil {
			pairs[p] = &sums{counts: make([]uint64, steps)}
		}
		pairs[p].bytes[way] += uint64(s.Bytes)
		pairs[p].opened[way] += uint64(s.Opened)
		pairs[p].counts[i] += uint64(s.Bytes)
	}
	out := EnvLinks{Range: r.Name, Step: int(r.Step.Seconds()), From: from, Links: []Link{}}
	for p, n := range pairs {
		// Both ways when each calls the other: it goes by who does more.
		way, guessed := 0, n.opened == [2]uint64{}
		if n.opened[1] > n.opened[0] || guessed && databases[p.a] && !databases[p.b] {
			way = 1
		}
		names := [2]string{p.a, p.b}
		out.Links = append(out.Links, Link{From: names[way], To: names[1-way], Sent: n.bytes[way], Received: n.bytes[1-way],
			Opened: n.opened[way], Counts: n.counts, Guessed: guessed})
	}
	slices.SortFunc(out.Links, func(a, b Link) int {
		return cmp.Or(cmp.Compare(b.Sent+b.Received, a.Sent+a.Received), cmp.Compare(a.From, b.From), cmp.Compare(a.To, b.To))
	})
	out.Uncounted, err = cp.uncounted(ctx, nodes)
	return out, err
}

// uncounted names those of some nodes that do not count links.
func (cp *ControlPlane) uncounted(ctx context.Context, ids map[string]bool) ([]DrainTest, error) {
	nodes, err := cp.store.ListNodes(ctx)
	if err != nil {
		return nil, err
	}
	var out []DrainTest
	for _, n := range nodes {
		if !ids[n.ID] {
			continue
		}
		why, said := cp.links.why(n.ID)
		switch {
		case why != "":
			out = append(out, DrainTest{Server: serverName(n), Error: why})
		case !said && n.AgentVersion != version.Version:
			out = append(out, DrainTest{Server: serverName(n), Error: "its agent is of another version"})
		}
	}
	return out, nil
}
