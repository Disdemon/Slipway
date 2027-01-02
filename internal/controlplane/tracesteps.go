package controlplane

import (
	"cmp"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/tracing"
)

// step is a span with its place in the request.
type step struct {
	foundSpan
	id, parent string
	start, end int64
	children   []*step
	TraceStep
}

// assemble puts the pieces of one request together.
func assemble(spans []foundSpan, services []state.Service) Trace {
	steps := make([]*step, 0, len(spans))
	byID := map[string]*step{}
	for _, s := range spans {
		st := &step{foundSpan: s, id: s.GetSpanId(), parent: s.GetParentId(), start: s.GetStartNanos(), end: s.GetStartNanos() + max(s.GetDurationNanos(), 0)}
		if st.id != "" {
			if byID[st.id] != nil {
				continue // sent twice
			}
			byID[st.id] = st
		}
		steps = append(steps, st)
	}
	// Where one app asked another by its public address, the proxy saw that
	// without a number of its own: it goes between the two.
	n := 0
	for _, p := range steps {
		if p.id != "" {
			continue
		}
		n++
		p.id = fmt.Sprintf("proxy-%d", n)
		byID[p.id] = p
		for _, s := range steps {
			if s != p && s.parent == p.parent && s.service == p.service && s.GetKind() == tracing.KindServer && s.GetDurationNanos() <= p.GetDurationNanos() {
				s.parent = p.id
				break
			}
		}
	}
	slices.SortStableFunc(steps, func(a, b *step) int {
		return cmp.Or(cmp.Compare(a.start, b.start), cmp.Compare(b.end, a.end))
	})
	root := steps[0]
	for _, s := range steps {
		if better(s, root) {
			root = s
		}
	}
	for _, s := range steps {
		p := byID[s.parent]
		if s == root {
			s.parent = ""
			continue
		}
		if p == nil || p == s || loops(s, byID) {
			p = root // the step between is missing
		}
		s.parent = p.id
		p.children = append(p.children, s)
	}
	settle(root)
	out := Trace{TraceSummary: root.summary(), Cut: len(spans) >= tracing.MaxSpans}
	for _, s := range steps {
		s.describe(services)
	}
	for _, s := range steps {
		// A caller whose callee was recorded waited for an app of the project.
		if s.Type == StepOutside {
			for _, c := range s.children {
				if c.GetKind() == tracing.KindServer || c.GetKind() == tracing.KindProxy {
					s.Type, s.Target = StepCall, c.service
				}
			}
		}
		s.Start = millis(s.start - root.start)
	}
	slices.SortStableFunc(steps, func(a, b *step) int { return cmp.Compare(a.start, b.start) })
	for _, s := range steps {
		out.Steps = append(out.Steps, s.TraceStep)
	}
	out.Shares = shares(root, steps)
	out.Repeats = repeats(steps)
	out.Finding = finding(root, steps, out)
	return out
}

// better reports whether a is more likely what the request began with.
func better(a, b *step) bool {
	rank := func(s *step) int {
		switch {
		case s.GetKind() == tracing.KindProxy && s.parent == "":
			return 0
		case s.parent == "":
			return 1
		case s.GetKind() == tracing.KindProxy:
			return 2
		}
		return 3
	}
	if x, y := rank(a), rank(b); x != y {
		return x < y
	}
	return a.end-a.start > b.end-b.start
}

// loops reports whether a step is, by what the apps sent, above itself.
func loops(s *step, byID map[string]*step) bool {
	slow, fast := s, byID[s.parent]
	for fast != nil {
		if fast == s || fast == slow {
			return true
		}
		if fast = byID[fast.parent]; fast == nil {
			return false
		}
		if fast == s || fast == slow {
			return true
		}
		fast, slow = byID[fast.parent], byID[slow.parent]
	}
	return false
}

// settle moves what another server's clock puts outside of what asked for it
// back inside. It walks without calling itself: an app may send any depth.
func settle(root *step) {
	todo := []*step{root}
	for len(todo) > 0 {
		p := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		for _, c := range p.children {
			if d := c.end - c.start; c.server != p.server && d <= p.end-p.start && (c.start < p.start || c.end > p.end) {
				move(c, p.start+(p.end-p.start-d)/2-c.start)
			}
			todo = append(todo, c)
		}
	}
}

func move(s *step, by int64) {
	todo := []*step{s}
	for len(todo) > 0 {
		s := todo[len(todo)-1]
		todo = append(todo[:len(todo)-1], s.children...)
		s.start, s.end = s.start+by, s.end+by
	}
}

// frameworks have attributes that say a step is only the framework's.
var frameworks = []string{"express.type", "router.type", "koa.type", "fastify.type", "hapi.type", "connect.type", "nestjs.type", "restify.type"}

func (s *step) describe(services []state.Service) {
	t := &s.TraceStep
	t.ID, t.Parent, t.Service, t.Server = s.id, s.parent, s.service, s.server
	t.Duration, t.Failed, t.Message = millis(s.end-s.start), s.GetFailed(), cleanMessage(s.GetMessage())
	t.Type, t.Label = StepApp, s.name()
	for k, v := range s.GetAttributes() {
		if t.Attributes == nil {
			t.Attributes = map[string]string{}
		}
		t.Attributes[clean(k)] = cleanMessage(v)
	}
	host := s.attr("server.address", "net.peer.name", "http.host", "net.peer.ip")
	kind, system := s.GetKind(), s.attr("db.system.name", "db.system")
	switch {
	case kind == tracing.KindProxy:
		t.Type = StepVisit
	case system != "":
		t.Type = StepDatabase
		t.Target = cmp.Or(serviceAt(host, services), databaseName(system))
		if q := s.attr("db.query.text", "db.statement"); q != "" {
			t.Label = q
		} else {
			// Getting a connection says nothing unless it was slow.
			t.Minor = t.Duration < 5 && strings.Contains(strings.ToLower(s.GetName()), "connect")
		}
	case kind == tracing.KindProducer || kind == tracing.KindConsumer:
		t.Type, t.Target = StepQueue, s.attr("messaging.destination.name", "messaging.system")
	case kind == tracing.KindClient:
		t.Type = StepOutside
		t.Target = cmp.Or(serviceAt(host, services), host)
		if full := s.attr("url.full", "http.url"); full != "" {
			if _, rest, ok := strings.Cut(full, "://"); ok {
				full = rest
			}
			t.Label = strings.TrimSpace(s.method() + " " + full)
			if t.Target == "" {
				t.Target, _, _ = strings.Cut(full, "/")
			}
		}
		if serviceAt(host, services) != "" {
			t.Type = StepCall
		}
	case kind == tracing.KindInternal:
		t.Minor = !t.Failed && (strings.HasPrefix(t.Label, "middleware - ") || slices.ContainsFunc(frameworks, func(a string) bool { return s.GetAttributes()[a] != "" }))
	}
}

// serviceAt names the service of the environment that a host name is of.
func serviceAt(host string, services []state.Service) string {
	host = strings.ToLower(host)
	if host == "" {
		return ""
	}
	for _, s := range services {
		if host == s.Name || host == s.WorkloadName() || strings.HasPrefix(host, s.Name+".") && strings.HasSuffix(host, ".internal") {
			return s.Name
		}
	}
	return ""
}

func databaseName(system string) string {
	switch system {
	case "postgresql":
		return "PostgreSQL"
	case "mysql":
		return "MySQL"
	case "mariadb":
		return "MariaDB"
	case "mongodb":
		return "MongoDB"
	case "redis":
		return "Redis"
	case "memcached":
		return "Memcached"
	}
	return system
}

// shares works out where a request's time went: at each moment, to the
// steps that waited for nothing else.
func shares(root *step, steps []*step) []TraceShare {
	type edge struct {
		at    int64
		s     *step
		begin bool
	}
	var edges []edge
	for _, s := range steps {
		// What went on after the visitor had the answer kept nobody waiting.
		if a, b := max(s.start, root.start), min(s.end, root.end); b > a {
			edges = append(edges, edge{a, s, true}, edge{b, s, false})
		}
	}
	slices.SortStableFunc(edges, func(a, b edge) int { return cmp.Compare(a.at, b.at) })
	byID := make(map[string]*step, len(steps))
	for _, s := range steps {
		byID[s.id] = s
	}
	took, active, below := map[*step]float64{}, map[*step]bool{}, map[*step]int{}
	last := root.start
	for _, e := range edges {
		if span := e.at - last; span > 0 {
			var leaves []*step
			for s := range active {
				if below[s] == 0 {
					leaves = append(leaves, s)
				}
			}
			for _, s := range leaves {
				took[s] += float64(span) / float64(len(leaves))
			}
			last = e.at
		}
		p := byID[e.s.parent]
		if e.begin {
			active[e.s] = true
			below[p]++
		} else {
			delete(active, e.s)
			below[p]--
		}
	}
	type key struct{ kind, name string }
	sums := map[key]*TraceShare{}
	total := float64(root.end - root.start)
	for _, s := range steps {
		k := key{s.Type, s.Target}
		switch {
		case s.Type == StepVisit && len(steps) > 1:
			k = key{StepVisit, "On the way"}
		case s.Type != StepDatabase && s.Type != StepOutside || k.name == "":
			// Waiting for another app, while that one does nothing, is
			// between the two.
			k = key{StepApp, s.service}
		}
		if sums[k] == nil {
			sums[k] = &TraceShare{Name: k.name, Type: k.kind}
		}
		sums[k].Duration += took[s]
		if !s.Minor {
			sums[k].Steps++
		}
	}
	out := []TraceShare{}
	for _, s := range sums {
		if total > 0 {
			s.Percent = math.Round(s.Duration/total*1000) / 10
		}
		s.Duration = math.Round(s.Duration/1e3) / 1e3
		if s.Duration > 0 {
			out = append(out, *s)
		}
	}
	slices.SortFunc(out, func(a, b TraceShare) int {
		return cmp.Or(cmp.Compare(b.Duration, a.Duration), strings.Compare(a.Name, b.Name))
	})
	return out
}

var numbers = regexp.MustCompile(`\d+|[0-9a-f]{8}-[0-9a-f-]{27}`)

// repeats finds what an app did over and over for one request, as asking for
// each line of a list by itself.
func repeats(steps []*step) []TraceRepeat {
	type key struct{ service, kind, target, label string }
	found := map[key]*TraceRepeat{}
	var order []key
	for _, s := range steps {
		if s.Minor || s.Type != StepDatabase && s.Type != StepCall && s.Type != StepOutside {
			continue
		}
		label := s.Label
		if s.Type != StepDatabase {
			label = numbers.ReplaceAllString(label, "…")
		}
		k := key{s.service, s.Type, s.Target, label}
		if found[k] == nil {
			found[k] = &TraceRepeat{Service: k.service, Type: k.kind, Label: k.label, Target: k.target, First: s.id}
			order = append(order, k)
		}
		found[k].Times++
		found[k].Duration += s.Duration
	}
	var out []TraceRepeat
	for _, k := range order {
		if r := found[k]; r.Times >= repeated {
			r.Duration = math.Round(r.Duration*1e3) / 1e3
			out = append(out, *r)
		}
	}
	slices.SortStableFunc(out, func(a, b TraceRepeat) int { return cmp.Compare(b.Duration, a.Duration) })
	return out
}

// finding is the one thing about a request most worth knowing.
func finding(root *step, steps []*step, t Trace) *TraceFinding {
	// The innermost failure is the cause of those around it.
	if t.Failed {
		var cause *step
		for _, s := range steps {
			if s.Failed && !slices.ContainsFunc(s.children, func(c *step) bool { return c.Failed }) && (cause == nil || s.end < cause.end) {
				cause = s
			}
		}
		if cause != nil && cause.Type != StepVisit {
			what := cmp.Or(cause.Message, cause.attr("exception.message"))
			if kind := cause.attr("exception.type"); kind != "" && !strings.Contains(what, kind) {
				what = strings.TrimSuffix(kind+": "+what, ": ")
			}
			if n := cause.status(); what == "" && n > 0 {
				what = fmt.Sprintf("it answered %d", n)
			}
			text := "It failed in " + cause.service
			switch cause.Type {
			case StepDatabase:
				text = cause.service + " failed at a query of " + cause.Target
			case StepOutside, StepCall:
				text = cause.service + " failed when it asked " + cmp.Or(cause.Target, "another address")
			}
			if what != "" {
				text += ": " + what
			}
			return &TraceFinding{Text: strings.TrimSuffix(text, ".") + ".", Step: cause.id}
		}
		return &TraceFinding{Text: root.service + " answered with an error. Nothing it recorded says why; its logs may.", Step: root.id}
	}
	total := root.end - root.start
	if total <= 0 {
		return nil
	}
	part := func(ms float64) float64 { return ms * 1e6 / float64(total) }
	if len(t.Repeats) > 0 {
		if r := t.Repeats[0]; r.Times >= 2*repeated && part(r.Duration) >= 0.2 {
			what, better := "sent "+cmp.Or(r.Target, "its database")+" the same query", "One query for all of them is usually much faster."
			if r.Type != StepDatabase {
				what, better = "asked "+cmp.Or(r.Target, "the same address")+" the same thing", "Asking once for all of them, or several at a time, is usually much faster."
			}
			return &TraceFinding{Text: fmt.Sprintf("%s %s %d times, %s in all. %s", r.Service, what, r.Times, spell(r.Duration), better), Step: r.First}
		}
	}
	var slowest *step
	for _, s := range steps {
		if (s.Type == StepDatabase || s.Type == StepOutside) && (slowest == nil || s.Duration > slowest.Duration) {
			slowest = s
		}
	}
	if slowest != nil && part(slowest.Duration) >= 0.4 {
		what := "one query of " + slowest.Target
		if slowest.Type == StepOutside {
			what = "waiting for " + cmp.Or(slowest.Target, "another address")
		}
		return &TraceFinding{Text: fmt.Sprintf("Most of the time went to %s: %s of %s.", what, spell(slowest.Duration), spell(t.Duration)), Step: slowest.id}
	}
	if len(t.Shares) > 0 && t.Shares[0].Percent >= 50 && len(steps) > 1 {
		switch s := t.Shares[0]; s.Type {
		case StepApp:
			return &TraceFinding{Text: fmt.Sprintf("Most of the time went to %s's own code: %s of %s.", s.Name, spell(s.Duration), spell(t.Duration))}
		case StepDatabase:
			return &TraceFinding{Text: fmt.Sprintf("Most of the time went to %d queries of %s: %s of %s.", s.Steps, s.Name, spell(s.Duration), spell(t.Duration))}
		case StepVisit:
			return &TraceFinding{Text: "Most of the time went by before the app began or after it was done: the request or the answer was slow on its way, or the app was still starting."}
		}
	}
	return nil
}

func spell(ms float64) string {
	switch {
	case ms >= 10_000:
		return fmt.Sprintf("%.0f s", ms/1000)
	case ms >= 1000:
		return fmt.Sprintf("%.1f s", ms/1000)
	case ms >= 10:
		return fmt.Sprintf("%.0f ms", ms)
	}
	return fmt.Sprintf("%.1f ms", ms)
}
