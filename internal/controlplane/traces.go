package controlplane

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/tracing"
)

// Requests followed through the apps. The servers keep what their apps
// recorded; here the pieces of one request are put together, and what took
// the time is worked out. See docs/adr/0122-following-a-request.md.

// TraceQuery chooses the requests Traces returns.
type TraceQuery struct {
	Services     []string // empty: all of the environment
	Since, Until time.Time
	MinMillis    int
	Failed       bool
	Search       string // in the request's method and path
	Slowest      bool   // rather than the newest first
	Limit        int
}

// TraceSummary is a request in a list.
type TraceSummary struct {
	ID       string    `json:"id"`
	Service  string    `json:"service"` // the one that was asked first
	Name     string    `json:"name"`    // its method and path
	Start    time.Time `json:"start"`
	Duration float64   `json:"duration_ms"`
	Status   int       `json:"status,omitempty"`
	Failed   bool      `json:"failed,omitempty"`
	// Own is true for what an app did of its own accord, without a visitor.
	Own bool `json:"own,omitempty"`
}

// TraceRecorder is how the following of a service's requests goes.
type TraceRecorder struct {
	Service string `json:"service"`
	// Language names what records it: node, python, java, dotnet, several of
	// them with commas, or own for an app that does so itself.
	Language string     `json:"language,omitempty"`
	LastAt   *time.Time `json:"last_at,omitempty"` // when it last sent something
	Dropped  uint64     `json:"dropped,omitempty"` // steps over what an app may send
	Problem  string     `json:"problem,omitempty"`
}

// TraceList is what a search of an environment's requests found.
type TraceList struct {
	Requests []TraceSummary `json:"requests"`
	// MoreBefore is set when there may be older ones: searching with until
	// set to it goes on from there.
	MoreBefore *time.Time `json:"more_before,omitempty"`
	// Recorders has the services whose requests are followed.
	Recorders []TraceRecorder `json:"recorders"`
	// Unavailable names the servers that could not be searched, and why.
	Unavailable []DrainTest `json:"unavailable,omitempty"`
}

// Types of a step.
const (
	StepVisit    = "visit"    // the edge proxy's: how long the visitor waited
	StepApp      = "app"      // an app's own work
	StepCall     = "call"     // an app waiting for another app of the project
	StepDatabase = "database" // an app waiting for a database
	StepOutside  = "outside"  // an app waiting for something elsewhere
	StepQueue    = "queue"    // an app handing on or taking a message
)

// TraceStep is one thing that was done for a request.
type TraceStep struct {
	ID      string `json:"id"`
	Parent  string `json:"parent,omitempty"`
	Service string `json:"service"`
	Server  string `json:"server"`
	Type    string `json:"type"`
	// Label says what it is: the query, or the method and address asked.
	Label string `json:"label"`
	// Target is the database, service or host it waited for.
	Target   string  `json:"target,omitempty"`
	Start    float64 `json:"start_ms"` // since the request began
	Duration float64 `json:"duration_ms"`
	Failed   bool    `json:"failed,omitempty"`
	Message  string  `json:"message,omitempty"`
	// Minor marks the steps of the app's framework, which say little.
	Minor      bool              `json:"minor,omitempty"`
	Attributes map[string]string `json:"attributes,omitempty"`
}

// TraceShare is how much of a request's time went to one thing. A
// request's shares add up to its duration: while several things went on at
// once, each has a part.
type TraceShare struct {
	Name     string  `json:"name"`
	Type     string  `json:"type"`
	Duration float64 `json:"duration_ms"`
	Percent  float64 `json:"percent"`
	Steps    int     `json:"steps"`
}

// TraceRepeat is a step done again and again for one request.
type TraceRepeat struct {
	Service  string  `json:"service"`
	Type     string  `json:"type"`
	Label    string  `json:"label"`
	Target   string  `json:"target,omitempty"`
	Times    int     `json:"times"`
	Duration float64 `json:"duration_ms"` // of all of them together
	First    string  `json:"first"`       // the step's ID
}

// TraceFinding says in a sentence what stands out, and which step shows it.
type TraceFinding struct {
	Text string `json:"text"`
	Step string `json:"step,omitempty"`
}

// Trace is everything recorded of one request.
type Trace struct {
	TraceSummary
	Steps   []TraceStep   `json:"steps"` // by when they began
	Shares  []TraceShare  `json:"shares"`
	Repeats []TraceRepeat `json:"repeats,omitempty"`
	Finding *TraceFinding `json:"finding,omitempty"`
	// Cut is true when it had more steps than are kept or shown.
	Cut         bool        `json:"cut,omitempty"`
	Unavailable []DrainTest `json:"unavailable,omitempty"`
}

const (
	defaultTraces = 50
	maxTraces     = 200
	// repeated is from how many times on the same step counts as repeated.
	repeated = 5
)

// Traces lists the requests recorded of an environment's services.
func (cp *ControlPlane) Traces(ctx context.Context, project, env string, q TraceQuery) (TraceList, error) {
	switch {
	case len(q.Search) > 200:
		return TraceList{}, &invalidArgError{errors.New("search for at most 200 characters")}
	case q.MinMillis < 0 || q.MinMillis > math.MaxInt32:
		return TraceList{}, &invalidArgError{errors.New("min_ms is a number of milliseconds")}
	case !q.Since.IsZero() && !q.Until.IsZero() && !q.Since.Before(q.Until):
		return TraceList{}, &invalidArgError{errors.New("since is not before until")}
	}
	limit := q.Limit
	if limit <= 0 {
		limit = defaultTraces
	}
	limit = min(limit, maxTraces)
	services, err := cp.envServices(ctx, project, env, q.Services)
	if err != nil {
		return TraceList{}, err
	}
	if len(q.Services) > 0 && len(services) == 0 {
		return TraceList{}, storeErr(fmt.Errorf("%s in %s: %w", strings.Join(q.Services, ", "), project, state.ErrNotFound))
	}
	req := &agentv1.TraceSearchRequest{MinMillis: uint32(q.MinMillis), Failed: q.Failed, Query: q.Search, Slowest: q.Slowest,
		Limit: uint32(limit), BudgetMillis: uint32(logSearchBudget.Milliseconds())}
	if !q.Since.IsZero() {
		req.SinceNanos = q.Since.UnixNano()
	}
	if !q.Until.IsZero() {
		req.UntilNanos = q.Until.UnixNano()
	}
	found, err := cp.askTraces(ctx, services, req)
	if err != nil {
		return TraceList{}, err
	}
	out := TraceList{Requests: []TraceSummary{}, Recorders: found.recorders, Unavailable: found.unavailable}
	// The same request is recorded once for each domain it passed; the
	// outermost waited the longest.
	at := map[string]int{}
	for _, s := range found.spans {
		sum := s.summary()
		if i, ok := at[sum.ID]; !ok {
			at[sum.ID] = len(out.Requests)
			out.Requests = append(out.Requests, sum)
		} else if sum.Duration > out.Requests[i].Duration {
			out.Requests[i] = sum
		}
	}
	more := found.moreBefore
	if q.Slowest {
		slices.SortStableFunc(out.Requests, func(a, b TraceSummary) int { return cmp.Compare(b.Duration, a.Duration) })
		out.Requests = out.Requests[:min(limit, len(out.Requests))]
	} else {
		slices.SortStableFunc(out.Requests, func(a, b TraceSummary) int { return b.Start.Compare(a.Start) })
		// A server that gave as many as it may have older ones that the
		// others' oldest must not hide.
		for _, oldest := range found.full {
			if oldest.After(more) {
				more = oldest
			}
		}
		if !more.IsZero() {
			out.Requests = slices.DeleteFunc(out.Requests, func(s TraceSummary) bool { return s.Start.Before(more) })
		}
		if len(out.Requests) > limit {
			out.Requests = out.Requests[:limit]
			more = out.Requests[limit-1].Start
		}
	}
	if !more.IsZero() {
		out.MoreBefore = &more
	}
	return out, nil
}

// Trace puts together one request's pieces. at is when it was, if known: it
// saves looking through everything kept.
func (cp *ControlPlane) Trace(ctx context.Context, project, env, id string, at time.Time) (Trace, error) {
	id = strings.ToLower(id)
	if !traceID.MatchString(id) {
		return Trace{}, &invalidArgError{errors.New("a request's number is 32 digits and letters a to f")}
	}
	services, err := cp.envServices(ctx, project, env, nil)
	if err != nil {
		return Trace{}, err
	}
	req := &agentv1.TraceSearchRequest{TraceId: id, BudgetMillis: uint32(logSearchBudget.Milliseconds())}
	if !at.IsZero() {
		req.SinceNanos, req.UntilNanos = at.Add(-time.Hour).UnixNano(), at.Add(time.Hour).UnixNano()
	}
	found, err := cp.askTraces(ctx, services, req)
	if err != nil {
		return Trace{}, err
	}
	if len(found.spans) == 0 {
		if len(found.unavailable) > 0 {
			return Trace{}, unavailableError{"nothing of this request was found, and not every server could be asked: " +
				found.unavailable[0].Server + " " + found.unavailable[0].Error}
		}
		return Trace{}, storeErr(fmt.Errorf("request %s: %w; they are kept for %d days", id, state.ErrNotFound, int(tracing.Retention.Hours()/24)))
	}
	out := assemble(found.spans, services)
	out.Cut = out.Cut || !found.moreBefore.IsZero()
	out.Unavailable = found.unavailable
	return out, nil
}

var traceID = regexp.MustCompile(`^[0-9a-f]{32}$`)

type foundSpan struct {
	*agentv1.TraceSpan
	service, server string
}

type foundTraces struct {
	spans       []foundSpan
	recorders   []TraceRecorder
	unavailable []DrainTest
	moreBefore  time.Time
	full        []time.Time // the oldest of each server that gave as many as asked for
}

// askTraces asks the servers that may have recorded these services.
func (cp *ControlPlane) askTraces(ctx context.Context, services []state.Service, req *agentv1.TraceSearchRequest) (foundTraces, error) {
	var out foundTraces
	names := map[string]string{}
	runsOn := map[string]bool{}
	for _, s := range services {
		if s.Database != nil {
			continue
		}
		names[s.ID] = s.Name
		req.ServiceIds = append(req.ServiceIds, s.ID)
		if s.Spec.Trace != nil {
			for _, p := range s.Placements() {
				runsOn[p.NodeID] = true
			}
		}
	}
	if len(names) == 0 {
		return out, nil
	}
	nodes, err := cp.store.ListNodes(ctx)
	if err != nil {
		return out, err
	}
	nodes = slices.DeleteFunc(nodes, func(n state.Node) bool {
		if !cp.hub.lacksTraces(n.ID) {
			return false
		}
		if runsOn[n.ID] {
			out.unavailable = append(out.unavailable, DrainTest{Server: serverName(n), Error: "runs an agent too old to follow requests; upgrade it"})
		}
		return true
	})
	answers, problems := cp.askAll(ctx, nodes, &agentv1.WatchRequestsResponse{Request: &agentv1.WatchRequestsResponse_Traces{Traces: req}})
	recorders := map[string]*TraceRecorder{}
	for i, a := range answers {
		server := serverName(nodes[i])
		if problems[i] != "" {
			// One that never ran any of them is not missed.
			if runsOn[nodes[i].ID] {
				out.unavailable = append(out.unavailable, DrainTest{Server: server, Error: problems[i]})
			}
			continue
		}
		r := a.GetTraces()
		if n := r.GetMoreBeforeNanos(); n > 0 {
			if t := time.Unix(0, n).UTC(); t.After(out.moreBefore) {
				out.moreBefore = t
			}
		}
		var oldest int64
		for _, s := range r.GetSpans() {
			name := names[s.GetServiceId()]
			if name == "" {
				continue
			}
			out.spans = append(out.spans, foundSpan{s, name, server})
			if oldest == 0 || s.GetStartNanos() < oldest {
				oldest = s.GetStartNanos()
			}
		}
		if n := int(req.GetLimit()); n > 0 && len(r.GetSpans()) >= n {
			out.full = append(out.full, time.Unix(0, oldest).UTC())
		}
		for _, rec := range r.GetRecorders() {
			name := names[rec.GetServiceId()]
			if name == "" {
				continue
			}
			t := recorders[name]
			if t == nil {
				t = &TraceRecorder{Service: name}
				recorders[name] = t
			}
			t.Language = cmp.Or(t.Language, clean(rec.GetLanguage()))
			t.Problem = cmp.Or(t.Problem, cleanMessage(rec.GetProblem()))
			t.Dropped += rec.GetDropped()
			if n := rec.GetLastNanos(); n > 0 {
				if at := time.Unix(0, n).UTC(); t.LastAt == nil || at.After(*t.LastAt) {
					t.LastAt = &at
				}
			}
		}
	}
	out.recorders = []TraceRecorder{}
	for _, s := range services {
		if r := recorders[s.Name]; r != nil {
			out.recorders = append(out.recorders, *r)
		} else if s.Spec.Trace != nil && s.Database == nil {
			out.recorders = append(out.recorders, TraceRecorder{Service: s.Name})
		}
	}
	return out, nil
}

func (s foundSpan) attr(names ...string) string {
	for _, n := range names {
		if v := s.GetAttributes()[n]; v != "" {
			return cleanMessage(v)
		}
	}
	return ""
}

func (s foundSpan) status() int {
	n, _ := strconv.Atoi(s.attr("http.response.status_code", "http.status_code"))
	return n
}

func (s foundSpan) method() string { return s.attr("http.request.method", "http.method") }

// name is a request's method and path. A framework may have named its span
// after the method alone.
func (s foundSpan) name() string {
	name := cleanMessage(s.GetName())
	if m := s.method(); m != "" && !strings.Contains(name, "/") {
		if p := s.attr("http.route", "url.path", "http.target"); p != "" {
			return m + " " + p
		}
	}
	return name
}

func (s foundSpan) summary() TraceSummary {
	return TraceSummary{ID: s.GetTraceId(), Service: s.service, Name: s.name(), Start: time.Unix(0, s.GetStartNanos()).UTC(),
		Duration: millis(s.GetDurationNanos()), Status: s.status(), Failed: s.GetFailed(), Own: s.GetKind() != tracing.KindProxy && s.GetKind() != tracing.KindServer}
}

// millis are nanoseconds as milliseconds, to the microsecond.
func millis(ns int64) float64 { return math.Round(float64(ns)/1e3) / 1e3 }
