package controlplane

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

const ms = int64(time.Millisecond)

// did is a span on a server, from and for in milliseconds.
func did(server, service, id, parent, kind, name string, from, long int64, attrs ...string) foundSpan {
	a := map[string]string{}
	for i := 0; i < len(attrs); i += 2 {
		a[attrs[i]] = attrs[i+1]
	}
	return foundSpan{&agentv1.TraceSpan{TraceId: strings.Repeat("a", 32), SpanId: id, ParentId: parent, Kind: kind, Name: name,
		StartNanos: 1_000_000*ms + from*ms, DurationNanos: long * ms, Attributes: a}, service, server}
}

var shopServices = []state.Service{{Project: "shop", Name: "web"}, {Project: "shop", Name: "api"}, {Project: "shop", Name: "db"}}

func sum(t *testing.T, tr Trace) {
	t.Helper()
	total := 0.0
	for _, s := range tr.Shares {
		total += s.Duration
	}
	if math.Abs(total-tr.Duration) > 0.1 {
		t.Errorf("the shares add up to %v of %v: %+v", total, tr.Duration, tr.Shares)
	}
}

func TestAssemble(t *testing.T) {
	// The api's server has a clock 5 seconds ahead.
	spans := []foundSpan{
		did("n1", "web", "p", "", "proxy", "GET /orders/7", 0, 1000, "http.response.status_code", "200"),
		did("n1", "web", "w", "p", "server", "GET", 10, 980, "http.request.method", "GET", "http.route", "/orders/:id"),
		did("n1", "web", "m", "w", "internal", "middleware - cors", 11, 970, "express.type", "middleware"),
		did("n1", "web", "c", "m", "client", "GET", 20, 900, "http.request.method", "GET", "url.full", "http://api.shop.internal:3000/list", "server.address", "api.shop.internal"),
		did("n2", "api", "a", "c", "server", "GET /list", 5030, 880),
		did("n2", "api", "q", "a", "client", "pg.query", 5040, 800, "db.system.name", "postgresql", "db.query.text", "select * from orders", "server.address", "db.shop.internal"),
	}
	tr := assemble(spans, shopServices)
	if tr.Name != "GET /orders/7" || tr.Service != "web" || tr.Status != 200 || tr.Duration != 1000 || len(tr.Steps) != 6 {
		t.Fatalf("%+v", tr)
	}
	by := map[string]TraceStep{}
	for _, s := range tr.Steps {
		by[s.ID] = s
	}
	if s := by["a"]; s.Start < 20 || s.Start+s.Duration > 920 {
		t.Errorf("the other server's clock: %+v", s)
	}
	if s := by["c"]; s.Type != StepCall || s.Target != "api" || s.Label != "GET api.shop.internal:3000/list" {
		t.Errorf("the call: %+v", s)
	}
	if s := by["q"]; s.Type != StepDatabase || s.Target != "db" || s.Label != "select * from orders" {
		t.Errorf("the query: %+v", s)
	}
	if by["w"].Label != "GET /orders/:id" || !by["m"].Minor || by["w"].Minor {
		t.Errorf("labels: %+v %+v", by["w"], by["m"])
	}
	sum(t, tr)
	if s := tr.Shares[0]; s.Name != "db" || s.Duration != 800 || s.Percent != 80 {
		t.Errorf("shares: %+v", tr.Shares)
	}
	if tr.Finding == nil || tr.Finding.Text != "Most of the time went to one query of db: 800 ms of 1.0 s." || tr.Finding.Step != "q" {
		t.Errorf("finding: %+v", tr.Finding)
	}
}

func TestAssembleFindings(t *testing.T) {
	many := []foundSpan{did("n1", "web", "p", "", "proxy", "GET /", 0, 500), did("n1", "web", "w", "p", "server", "GET /", 0, 500)}
	for i := range 40 {
		many = append(many, did("n1", "web", fmt.Sprint("q", i), "w", "client", "pg.query", int64(20+i*10), 8, "db.system", "postgresql", "db.statement", "select * from items where id = ?"))
	}
	tr := assemble(many, shopServices)
	sum(t, tr)
	if len(tr.Repeats) != 1 || tr.Repeats[0].Times != 40 || tr.Repeats[0].Duration != 320 ||
		tr.Finding.Text != "web sent PostgreSQL the same query 40 times, 320 ms in all. One query for all of them is usually much faster." {
		t.Errorf("repeated: %+v %+v", tr.Repeats, tr.Finding)
	}

	failed := []foundSpan{did("n1", "web", "p", "", "proxy", "GET /", 0, 50, "http.response.status_code", "502"),
		did("n1", "web", "w", "p", "server", "GET /", 1, 48), did("n1", "web", "c", "w", "client", "GET", 2, 40, "server.address", "api"),
		did("n1", "api", "a", "c", "server", "GET /price", 3, 30, "exception.type", "ValueError")}
	for _, s := range failed {
		s.Failed = true
	}
	failed[3].Message = "no price for this order"
	if tr = assemble(failed, shopServices); tr.Finding == nil || tr.Finding.Text != "It failed in api: ValueError: no price for this order." || tr.Finding.Step != "a" {
		t.Errorf("failed: %+v", tr.Finding)
	}

	// Several at once: each has a part of the time.
	tr = assemble([]foundSpan{did("n1", "web", "p", "", "proxy", "GET /", 0, 100),
		did("n1", "web", "x", "p", "client", "GET", 0, 100, "url.full", "https://one.test/a", "server.address", "one.test"),
		did("n1", "web", "y", "p", "client", "GET", 0, 100, "url.full", "https://two.test/b", "server.address", "two.test")}, shopServices)
	sum(t, tr)
	if len(tr.Shares) != 2 || tr.Shares[0].Duration != 50 {
		t.Errorf("at once: %+v", tr.Shares)
	}
}

func TestAssembleOddRequests(t *testing.T) {
	// A piece is missing, one was sent twice, two are each other's parents,
	// and one went on after the visitor had the answer.
	tr := assemble([]foundSpan{did("n1", "web", "p", "", "proxy", "GET /", 0, 100), did("n1", "web", "w", "gone", "server", "GET /", 10, 50),
		did("n1", "web", "w", "gone", "server", "GET /", 10, 50), did("n1", "web", "x", "y", "internal", "x", 10, 5), did("n1", "web", "y", "x", "internal", "y", 11, 3),
		did("n1", "web", "z", "w", "internal", "after", 50, 900)}, shopServices)
	sum(t, tr)
	if len(tr.Steps) != 5 || tr.Duration != 100 {
		t.Errorf("%+v", tr)
	}
	for _, s := range tr.Steps {
		if s.ID != "p" && s.ID != "z" && s.Parent != "p" && s.ID != "x" && s.ID != "y" {
			t.Errorf("%+v", s)
		}
	}
	// Another app asked by its public address: the proxy's piece goes between.
	tr = assemble([]foundSpan{did("n1", "web", "p", "", "proxy", "GET /", 0, 100), did("n1", "web", "c", "p", "client", "GET", 5, 90, "url.full", "https://api.test/"),
		did("n1", "api", "", "c", "proxy", "GET /", 10, 80), did("n1", "api", "a", "c", "server", "GET /", 12, 70)}, shopServices)
	by := map[string]TraceStep{}
	for _, s := range tr.Steps {
		by[s.ID] = s
	}
	if by["a"].Parent != "proxy-1" || by["proxy-1"].Parent != "c" || by["c"].Type != StepCall || by["c"].Target != "api" {
		t.Errorf("by its public address: %+v", tr.Steps)
	}
	// Only what one app did by itself.
	if tr = assemble([]foundSpan{did("n1", "web", "j", "", "internal", "nightly job", 0, 10)}, shopServices); !tr.Own || tr.Finding != nil {
		t.Errorf("own: %+v", tr)
	}
	// As deep as an app may send.
	var deep []foundSpan
	for i := range 5000 {
		deep = append(deep, did("n1", "web", fmt.Sprint(i+1), strings.TrimPrefix(fmt.Sprint(i), "0"), "internal", "x", 0, 10))
	}
	begun := time.Now()
	if tr = assemble(deep, shopServices); len(tr.Steps) != 5000 || !tr.Cut || time.Since(begun) > 10*time.Second {
		t.Errorf("deep: %d steps in %v", len(tr.Steps), time.Since(begun))
	}
	t.Log("5,000 steps deep:", time.Since(begun))
}

func TestTracesFromTheSettingToTheSearch(t *testing.T) {
	now := time.Now()
	cp, _ := predeployCluster(t, &now, []string{"n1", "n2"})
	ctx := context.Background()
	const host = "shop.example.com"
	for _, name := range []string{"web", "api"} {
		opts := state.ServiceOptions{PinnedNode: "n1"}
		if name == "web" {
			opts.Domains = []state.Domain{{Host: host}}
		}
		if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: name, Image: "x"}, opts); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := cp.SetDomainRules(ctx, "shop", host, state.EdgeRules{Paths: []state.PathRoute{{Path: "/api", Service: "api"}}}); err != nil {
		t.Fatal(err)
	}
	route := func() *agentv1.Route {
		t.Helper()
		node, services, err := cp.store.NodeServices(ctx, "n1")
		if err != nil {
			t.Fatal(err)
		}
		doc, services := cp.placedState(ctx, node, services, nil, nil)
		if err := cp.pathState(ctx, doc, services, nil); err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(doc.Routes, func(r *agentv1.Route) bool { return r.GetDomain() == host })
		if i < 0 || len(doc.Routes[i].GetPaths()) != 1 {
			t.Fatalf("routes: %v", doc.Routes)
		}
		return doc.Routes[i]
	}
	if r := route(); r.GetTraceEvery() != 0 || r.GetPaths()[0].GetRoute().GetTraceEvery() != 0 {
		t.Errorf("before: %v", r)
	}
	if _, err := cp.ChangeSettings(ctx, "shop", "", "web", state.SettingsChange{Trace: &workload.Trace{Every: 3}}); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("one in three: %v", err)
	}
	if _, err := cp.ChangeSettings(ctx, "shop", "", "web", state.SettingsChange{Trace: &workload.Trace{Every: 16}}); err != nil {
		t.Fatal(err)
	}
	// Each path goes by the service that answers it.
	if r := route(); r.GetTraceEvery() != 16 || r.GetPaths()[0].GetRoute().GetTraceEvery() != 0 {
		t.Errorf("after: %v", r)
	}
	web, err := cp.store.GetService(ctx, "shop", "", "web")
	if err != nil {
		t.Fatal(err)
	}
	if w := web.Workload().Proto(); w.GetTrace().GetEvery() != 16 {
		t.Errorf("sent to the server: %v", w.GetTrace())
	}

	svc := &agentService{cp: cp}
	nodeCtx, disconnect := context.WithCancel(context.WithValue(ctx, nodeIDKey{}, "n1"))
	defer disconnect()
	stream := &fakeRequestStream{ctx: nodeCtx, sent: make(chan *agentv1.WatchRequestsResponse, 1)}
	go func() { _ = svc.WatchRequests(&agentv1.WatchRequestsRequest{}, stream) }()
	id := strings.Repeat("a", 32)
	go func() {
		for req := range stream.sent {
			q := req.GetTraces()
			reply := &agentv1.TraceSearchReply{Recorders: []*agentv1.TraceRecorder{{ServiceId: web.ID, Language: "node", LastNanos: 5}}}
			if q.GetTraceId() == "" || q.GetTraceId() == id {
				reply.Spans = []*agentv1.TraceSpan{{ServiceId: web.ID, TraceId: id, SpanId: "p", Kind: "proxy", Name: "GET /", StartNanos: now.UnixNano(), DurationNanos: 20 * ms},
					{ServiceId: "another project's", TraceId: id, SpanId: "x", Kind: "server", Name: "secret"}}
			}
			_, _ = svc.Reply(nodeCtx, &agentv1.ReplyRequest{Id: req.GetId(), Reply: &agentv1.ReplyRequest_Traces{Traces: reply}})
		}
	}()
	waitFor(t, func() bool { return cp.requests.connected("n1") })
	cp.hub.recordsTraces("n1", true)

	list, err := cp.Traces(ctx, "shop", "", TraceQuery{})
	if err != nil || len(list.Requests) != 1 || list.Requests[0].Service != "web" || list.Requests[0].Duration != 20 ||
		len(list.Recorders) != 1 || list.Recorders[0].Language != "node" || list.Recorders[0].LastAt == nil || len(list.Unavailable) != 0 {
		t.Errorf("list: %+v %v", list, err)
	}
	one, err := cp.Trace(ctx, "shop", "", strings.ToUpper(id), now)
	if err != nil || len(one.Steps) != 1 {
		t.Errorf("one: %+v %v", one, err)
	}
	if _, err := cp.Trace(ctx, "shop", "", strings.Repeat("b", 32), time.Time{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("another: %v", err)
	}
	if _, err := cp.Trace(ctx, "shop", "", "7", time.Time{}); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("no number: %v", err)
	}
	if _, err := cp.Traces(ctx, "shop", "", TraceQuery{Services: []string{"nope"}}); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown service: %v", err)
	}
}
