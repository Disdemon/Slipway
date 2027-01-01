package controlplane

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/traffic"
	"github.com/Disdemon/DokForge/internal/version"
)

// Traffic: the requests visitors make to services. See
// docs/adr/0073-traffic.md.

// trafficRanges are those of MetricsRanges, in steps wide enough to draw as
// bars.
var trafficRanges = map[string]time.Duration{
	"1h": time.Minute, "6h": 5 * time.Minute, "24h": 20 * time.Minute, "7d": 3 * time.Hour, "30d": 12 * time.Hour,
}

// trafficDelay is how long a minute's requests take to arrive after it has
// ended: until then a chart would show it as empty.
const trafficDelay = 75 * time.Second

// trafficSpan returns a range, the start of its first step and how many
// steps it has. The last step may still be filling up.
func (cp *ControlPlane) trafficSpan(name string) (r MetricsRange, from time.Time, steps int, err error) {
	if r, err = metricsRange(name); err != nil {
		return r, from, 0, err
	}
	r.Step = trafficRanges[r.Name]
	steps = int(r.Span / r.Step)
	last := cp.now().UTC().Add(-time.Minute - trafficDelay).Truncate(r.Step)
	return r, last.Add(-time.Duration(steps-1) * r.Step), steps, nil
}

// Requests counts requests by how they were answered. P50 and P95 are the
// response times, in milliseconds, that half and 95% of them stayed within.
type Requests struct {
	Requests     uint64  `json:"requests"`
	OK           uint64  `json:"ok"`
	Redirects    uint64  `json:"redirects"`
	ClientErrors uint64  `json:"client_errors"`
	ServerErrors uint64  `json:"server_errors"`
	Bytes        uint64  `json:"bytes"`
	P50          float64 `json:"p50_ms"`
	P95          float64 `json:"p95_ms"`
}

func requestsOf(c traffic.Counts) Requests {
	ms := func(q float64) float64 {
		v := c.Quantile(q)
		if v >= 10 {
			return math.Round(v)
		}
		return math.Round(v*10) / 10
	}
	return Requests{Requests: c.Requests(), OK: c.OK, Redirects: c.Redirects, ClientErrors: c.ClientErrors,
		ServerErrors: c.ServerErrors, Bytes: c.Bytes, P50: ms(0.5), P95: ms(0.95)}
}

// TrafficPoint is one step of a chart.
type TrafficPoint struct {
	At time.Time `json:"at"`
	Requests
}

// Traffic is a service's requests over a range. Points has every step, those
// without requests too.
type Traffic struct {
	Range  string         `json:"range"`
	Step   int            `json:"step_seconds"`
	Total  Requests       `json:"total"`
	Points []TrafficPoint `json:"points"`
	// Off says that request logs are switched off, so nothing is counted.
	Off bool `json:"off,omitempty"`
	// Outdated names the service's servers whose agent is of another version
	// than dokd, and may not count requests yet.
	Outdated []string `json:"outdated,omitempty"`
}

// ServiceTraffic returns a service's requests over a range.
func (cp *ControlPlane) ServiceTraffic(ctx context.Context, project, env, name, rng string) (Traffic, error) {
	r, from, steps, err := cp.trafficSpan(rng)
	if err != nil {
		return Traffic{}, err
	}
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return Traffic{}, err
	}
	samples, err := cp.store.Traffic(ctx, workloadsOf(svc), from, r.Step)
	if err != nil {
		return Traffic{}, err
	}
	logs, err := cp.store.LogSettings(ctx)
	if err != nil {
		return Traffic{}, err
	}
	out := Traffic{Range: r.Name, Step: int(r.Step.Seconds()), Off: !logs.HTTPLogs}
	counts, total := make([]traffic.Counts, steps), traffic.Counts{}
	for _, s := range samples {
		if i := int(s.At.Sub(from) / r.Step); i >= 0 && i < steps {
			counts[i].Merge(s.Counts)
			total.Merge(s.Counts)
		}
	}
	out.Total = requestsOf(total)
	for i, c := range counts {
		out.Points = append(out.Points, TrafficPoint{At: from.Add(time.Duration(i) * r.Step), Requests: requestsOf(c)})
	}
	if out.Total.Requests == 0 {
		out.Outdated, err = cp.outdatedServers(ctx, svc)
	}
	return out, err
}

// outdatedServers names a service's servers whose agent is of another
// version.
func (cp *ControlPlane) outdatedServers(ctx context.Context, svc state.Service) ([]string, error) {
	nodes, err := cp.store.ListNodes(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, n := range nodes {
		if n.AgentVersion != version.Version && slices.ContainsFunc(svc.Placements(), func(p state.ReplicaNode) bool { return p.NodeID == n.ID }) {
			out = append(out, serverName(n))
		}
	}
	return out, nil
}

// ServiceRequests is the requests of one of an environment's services: in
// all, and for every step how many and how many failed on the server.
type ServiceRequests struct {
	Service string   `json:"service"`
	Total   Requests `json:"total"`
	Counts  []uint64 `json:"counts"`
	Failed  []uint64 `json:"failed"`
}

// EnvTraffic is the requests of an environment's services, busiest first.
type EnvTraffic struct {
	Range    string            `json:"range"`
	Step     int               `json:"step_seconds"`
	Points   []TrafficPoint    `json:"points"`
	Total    Requests          `json:"total"`
	Services []ServiceRequests `json:"services"`
	Off      bool              `json:"off,omitempty"`
}

// EnvironmentTraffic returns the requests of an environment's services over
// a range. Services that got none are left out.
func (cp *ControlPlane) EnvironmentTraffic(ctx context.Context, project, env, rng string) (EnvTraffic, error) {
	r, from, steps, err := cp.trafficSpan(rng)
	if err != nil {
		return EnvTraffic{}, err
	}
	list, err := cp.envServices(ctx, project, env, nil)
	if err != nil {
		return EnvTraffic{}, err
	}
	logs, err := cp.store.LogSettings(ctx)
	if err != nil {
		return EnvTraffic{}, err
	}
	var workloads []string
	of := map[string]string{}
	for _, svc := range list {
		for _, w := range workloadsOf(svc) {
			workloads = append(workloads, w)
			of[w] = svc.Name
		}
	}
	samples, err := cp.store.Traffic(ctx, workloads, from, r.Step)
	if err != nil {
		return EnvTraffic{}, err
	}
	type sums struct {
		total          traffic.Counts
		counts, failed []uint64
	}
	all, byStep, byService := traffic.Counts{}, make([]traffic.Counts, steps), map[string]*sums{}
	for _, s := range samples {
		i := int(s.At.Sub(from) / r.Step)
		if i < 0 || i >= steps {
			continue
		}
		name := of[s.Workload]
		one := byService[name]
		if one == nil {
			one = &sums{counts: make([]uint64, steps), failed: make([]uint64, steps)}
			byService[name] = one
		}
		one.total.Merge(s.Counts)
		one.counts[i] += s.Counts.Requests()
		one.failed[i] += s.ServerErrors
		byStep[i].Merge(s.Counts)
		all.Merge(s.Counts)
	}
	out := EnvTraffic{Range: r.Name, Step: int(r.Step.Seconds()), Total: requestsOf(all), Services: []ServiceRequests{}, Off: !logs.HTTPLogs}
	for i, c := range byStep {
		out.Points = append(out.Points, TrafficPoint{At: from.Add(time.Duration(i) * r.Step), Requests: requestsOf(c)})
	}
	for name, one := range byService {
		out.Services = append(out.Services, ServiceRequests{Service: name, Total: requestsOf(one.total), Counts: one.counts, Failed: one.failed})
	}
	slices.SortFunc(out.Services, func(a, b ServiceRequests) int {
		return cmp.Or(cmp.Compare(b.Total.Requests, a.Total.Requests), cmp.Compare(a.Service, b.Service))
	})
	return out, nil
}

// errorRates finds the services that fail too many of their requests.
func (cp *ControlPlane) errorRates(ctx context.Context, now time.Time, book ruleBook, firing map[string]state.Alert,
	byWorkload map[string]state.Service, add func(state.Alert)) error {
	// The newest minutes are still on their way.
	start := func(window time.Duration) time.Time { return now.Add(-window - trafficDelay) }
	recent, err := cp.store.RecentRequests(ctx, start(book.longest(RuleErrorRate)))
	if err != nil {
		return err
	}
	type sums struct{ requests, failed int64 }
	of := map[string]*sums{}
	services := map[string]state.Service{}
	for _, r := range recent {
		svc, ok := byWorkload[r.Workload]
		if !ok || svc.Maintaining() || r.At.Before(start(book.rule(RuleErrorRate, svc.Project).wait())) {
			continue
		}
		if of[svc.ID] == nil {
			of[svc.ID], services[svc.ID] = &sums{}, svc
		}
		of[svc.ID].requests += r.Requests
		of[svc.ID].failed += r.Failed
	}
	for id, n := range of {
		svc := services[id]
		rule := book.rule(RuleErrorRate, svc.Project)
		over, enough := float64(rule.number()), int64(errorRateRequests)
		if _, ok := firing[RuleErrorRate+"|"+id]; ok {
			// Resolved well under the threshold, so that it does not flap,
			// and not because visitors gave up on a broken site.
			over, enough = over/2, 1
		}
		share := 100 * float64(n.failed) / float64(max(n.requests, 1))
		if n.requests < enough || share <= over {
			continue
		}
		add(state.Alert{Rule: RuleErrorRate, Key: id, Subject: svc.Label(), Project: svc.Project, Environment: svc.Environment,
			Service: svc.Name, NodeID: svc.NodeID, Message: fmt.Sprintf("%s failed %d of its %s in the last %s (%.0f%%).",
				svc.Label(), n.failed, count(int(n.requests), "request"), periodText(rule.wait()), share)})
	}
	return nil
}

// TrafficPage is the requests for one page of a service.
type TrafficPage struct {
	Method string `json:"method"`
	// Path has :id for each part that is a number or an ID.
	Path string `json:"path"`
	Requests
}

// TrafficPages is what a service's visitors asked for.
type TrafficPages struct {
	Range string `json:"range"`
	// Pages are the ones most asked for, the slowest and those that failed
	// most, busiest first.
	Pages []TrafficPage `json:"pages"`
	// Others is how many more pages there were.
	Others int `json:"others,omitempty"`
	// Since is set when not everything in the range could be counted: from
	// this time on, it was.
	Since *time.Time `json:"since,omitempty"`
	// Unavailable names the servers that could not be asked, and why.
	Unavailable []DrainTest `json:"unavailable,omitempty"`
}

const (
	// The most pages an answer has of each kind.
	maxBusyPages, maxOddPages = 100, 25
	// minSlowRequests is how many requests a page needs to be called slow:
	// one slow answer says little.
	minSlowRequests = 5
)

// ServiceTrafficPages counts a service's stored requests by page, on every
// server: it may have run on any of them.
func (cp *ControlPlane) ServiceTrafficPages(ctx context.Context, project, env, name, rng string) (TrafficPages, error) {
	r, from, _, err := cp.trafficSpan(rng)
	if err != nil {
		return TrafficPages{}, err
	}
	svc, err := cp.store.GetService(ctx, project, env, name)
	if err != nil {
		return TrafficPages{}, err
	}
	nodes, err := cp.store.ListNodes(ctx)
	if err != nil {
		return TrafficPages{}, err
	}
	replies := make([]*agentv1.TrafficPagesReply, len(nodes))
	problems := make([]string, len(nodes))
	var wg sync.WaitGroup
	for i, n := range nodes {
		wg.Go(func() {
			rep, err := cp.requests.askWithin(ctx, n.ID, &agentv1.WatchRequestsResponse{Request: &agentv1.WatchRequestsResponse_TrafficPages{
				TrafficPages: &agentv1.TrafficPagesRequest{ServiceId: svc.ID, SinceNanos: from.UnixNano(),
					BudgetMillis: uint32(logSearchBudget.Milliseconds())}}}, logSearchTimeout)
			switch {
			case errors.Is(err, ErrNodeOffline):
				problems[i] = "not connected"
			case err != nil:
				problems[i] = err.Error()
			case rep.GetTrafficPages() == nil && n.AgentVersion != version.Version:
				problems[i] = "its agent is of another version than DokForge: update the server to see its pages"
			case rep.GetError() != "":
				problems[i] = cleanMessage(rep.GetError())
			default:
				replies[i] = rep.GetTrafficPages()
			}
		})
	}
	wg.Wait()
	out := mergePages(replies)
	out.Range = r.Name
	// Charts reach further back than the request logs pages are counted from.
	logs, err := cp.store.LogSettings(ctx)
	if err != nil {
		return TrafficPages{}, err
	}
	if kept := cp.now().UTC().AddDate(0, 0, -logs.RetentionDays); kept.After(from) && (out.Since == nil || kept.After(*out.Since)) {
		out.Since = &kept
	}
	// A server the service is not on matters only if it could be asked.
	for i, n := range nodes {
		here := slices.ContainsFunc(svc.Placements(), func(p state.ReplicaNode) bool { return p.NodeID == n.ID })
		if problems[i] != "" && here {
			out.Unavailable = append(out.Unavailable, DrainTest{Server: serverName(n), Error: problems[i]})
		}
	}
	return out, nil
}

// mergePages adds up the servers' counts.
func mergePages(replies []*agentv1.TrafficPagesReply) TrafficPages {
	type key struct{ method, path string }
	pages := map[key]*traffic.Counts{}
	var since int64
	for _, r := range replies {
		since = max(since, r.GetMoreBeforeNanos())
		for _, p := range r.GetPages() {
			k := key{clean(p.GetMethod()), clean(p.GetPath())}
			if pages[k] == nil {
				pages[k] = &traffic.Counts{}
			}
			pages[k].Merge(traffic.FromProto(p.GetCounts()))
		}
	}
	all := make([]TrafficPage, 0, len(pages))
	for k, c := range pages {
		all = append(all, TrafficPage{Method: k.method, Path: k.path, Requests: requestsOf(*c)})
	}
	keep := map[key]bool{}
	take := func(n int, of func(TrafficPage) float64) {
		slices.SortFunc(all, func(a, b TrafficPage) int {
			return cmp.Or(cmp.Compare(of(b), of(a)), cmp.Compare(a.Path, b.Path), cmp.Compare(a.Method, b.Method))
		})
		for _, p := range all[:min(n, len(all))] {
			if of(p) > 0 {
				keep[key{p.Method, p.Path}] = true
			}
		}
	}
	take(maxOddPages, func(p TrafficPage) float64 { return float64(p.ServerErrors) })
	take(maxOddPages, func(p TrafficPage) float64 {
		if p.Requests.Requests < minSlowRequests {
			return 0
		}
		return p.P95
	})
	take(maxBusyPages, func(p TrafficPage) float64 { return float64(p.Requests.Requests) })
	out := TrafficPages{Pages: []TrafficPage{}}
	for _, p := range all { // busiest first, from the last sort
		if keep[key{p.Method, p.Path}] {
			out.Pages = append(out.Pages, p)
		}
	}
	out.Others = len(all) - len(out.Pages)
	if since != 0 {
		at := time.Unix(0, since).UTC()
		out.Since = &at
	}
	return out
}
