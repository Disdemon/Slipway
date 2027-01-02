package controlplane

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/jointoken"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/uptime"
	"github.com/Disdemon/DokForge/internal/workload"
)

func TestCheckCheck(t *testing.T) {
	for _, c := range []struct {
		check state.UptimeCheck
		ok    bool
	}{
		{state.UptimeCheck{Kind: "http", Target: "https://example.com/health"}, true},
		{state.UptimeCheck{Kind: "keyword", Target: "https://example.com/", Keyword: "ok"}, true},
		{state.UptimeCheck{Kind: "tcp", Target: "example.com:5432"}, true},
		{state.UptimeCheck{Kind: "http", Target: "https://203.0.113.9/"}, true},
		{state.UptimeCheck{Kind: "keyword", Target: "https://example.com/"}, false},
		{state.UptimeCheck{Kind: "http", Target: "ftp://example.com/"}, false},
		{state.UptimeCheck{Kind: "http", Target: "https://user:pw@example.com/"}, false},
		{state.UptimeCheck{Kind: "http", Target: "http://localhost:8080/"}, false},
		{state.UptimeCheck{Kind: "http", Target: "http://10.0.0.5/"}, false},
		{state.UptimeCheck{Kind: "http", Target: "http://169.254.169.254/latest/"}, false},
		{state.UptimeCheck{Kind: "http", Target: "http://[::1]/"}, false},
		{state.UptimeCheck{Kind: "http", Target: "http://api.internal/"}, false},
		{state.UptimeCheck{Kind: "tcp", Target: "example.com"}, false},
		{state.UptimeCheck{Kind: "tcp", Target: "100.64.0.1:22"}, false},
		{state.UptimeCheck{Kind: "ping", Target: "example.com"}, false},
		{state.UptimeCheck{Kind: "http", Target: "https://example.com/", Interval: 10}, false},
		{state.UptimeCheck{Kind: "http", Target: "https://example.com/", Interval: 30, Timeout: 30}, false},
		{state.UptimeCheck{Kind: "http", Target: "https://example.com/", ExpectedStatus: 42}, false},
	} {
		check := c.check
		if err := checkCheck(&check); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c.check, err)
		}
		if c.ok && (check.Interval != 60 || check.Timeout != 10 || check.Name == "") {
			t.Errorf("%+v: defaults %+v", c.check, check)
		}
	}
}

func TestVerdict(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	c := state.UptimeCheck{Interval: 60}
	run := func(loc string, ago time.Duration, ok bool) state.UptimeResult {
		return state.UptimeResult{Location: loc, At: now.Add(-ago), OK: ok, Error: map[bool]string{false: "timed out"}[ok]}
	}
	for _, tc := range []struct {
		name    string
		results []state.UptimeResult
		want    string
	}{
		{"nothing", nil, state.UptimeUnknown},
		{"stale", []state.UptimeResult{run("a", 10*time.Minute, true)}, state.UptimeUnknown},
		{"one place up", []state.UptimeResult{run("a", time.Minute, false), run("a", 0, true)}, state.UptimeUp},
		// One failure is not enough.
		{"one failure", []state.UptimeResult{run("a", time.Minute, true), run("a", 0, false)}, state.UptimeUp},
		{"one place, two failures", []state.UptimeResult{run("a", time.Minute, false), run("a", 0, false)}, state.UptimeDown},
		// Of two places, both must fail.
		{"one of two", []state.UptimeResult{run("a", time.Minute, false), run("a", 0, false), run("b", 0, true)}, state.UptimeUp},
		{"two of two", []state.UptimeResult{run("a", time.Minute, false), run("a", 0, false), run("b", time.Minute, false), run("b", 0, false)}, state.UptimeDown},
		{"two of three", []state.UptimeResult{run("a", time.Minute, false), run("a", 0, false), run("b", time.Minute, false), run("b", 0, false),
			run("c", 0, true)}, state.UptimeDown},
		// A place that stopped reporting does not count.
		{"stale place", []state.UptimeResult{run("a", time.Minute, false), run("a", 0, false), run("b", 10*time.Minute, true)}, state.UptimeDown},
	} {
		v := verdict(c, tc.results, now)
		if v.Status != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, v.Status, tc.want)
		}
		if v.Status == state.UptimeDown && !strings.Contains(v.Error, "timed out") {
			t.Errorf("%s: error %q", tc.name, v.Error)
		}
	}
}

func TestUptimeFlow(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	ctx := context.Background()
	store := cp.store
	for _, id := range []string{"n1", "n2"} {
		if err := store.AddJoinToken(ctx, state.JoinToken{ID: "tok-" + id, SecretHash: jointoken.HashSecret("s"), CreatedAt: now,
			ExpiresAt: now.Add(time.Hour), UsesLeft: 1}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.EnrollNode(ctx, "tok-"+id, "s", now, state.Node{ID: id, Hostname: "host-" + id, EnrolledAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := cp.CreateProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx"},
		state.ServiceOptions{Domains: []state.Domain{{Host: "shop.example.com"}}, PinnedNode: "n1"}); err != nil {
		t.Fatal(err)
	}
	if err := cp.EvaluateUptime(ctx); err != nil {
		t.Fatal(err)
	}
	checks, err := cp.ListUptimeChecks(ctx)
	if err != nil || len(checks) != 1 || !checks[0].Auto || checks[0].Service != "web" {
		t.Fatalf("checks: %+v %v", checks, err)
	}
	auto := checks[0]
	custom, err := cp.CreateUptimeCheck(ctx, "shop", state.UptimeCheck{Kind: "tcp", Target: "db.example.org:5432", Name: "db"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cp.CreateUptimeCheck(ctx, "shop", state.UptimeCheck{Kind: "http", Target: "http://127.0.0.1/"}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("private target: %v", err)
	}

	// n1 serves the domain, so only n2 checks it; both run the custom check.
	ids := func(cs []state.UptimeCheck) map[int64]bool {
		m := map[int64]bool{}
		for _, c := range cs {
			m[c.ID] = true
		}
		return m
	}
	if got := ids(cp.checksFor(ctx, "n1")); got[auto.ID] || !got[custom.ID] {
		t.Fatalf("n1 runs %v", got)
	}
	if got := ids(cp.checksFor(ctx, "n2")); !got[auto.ID] || !got[custom.ID] {
		t.Fatalf("n2 runs %v", got)
	}

	// A domain's check stays on its domain.
	other := "https://evil.example.net/"
	if _, err := cp.UpdateUptimeCheck(ctx, "shop", auto.ID, state.UptimeCheckUpdate{Target: &other}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("moved a domain check: %v", err)
	}
	if _, err := cp.UpdateUptimeCheck(ctx, "other", auto.ID, state.UptimeCheckUpdate{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("check of another project: %v", err)
	}

	// A probe and n2 report the domain down twice.
	probe, err := cp.CreateProbe(ctx, "fra-1")
	if err != nil || !strings.HasPrefix(probe.Token, ProbeTokenPrefix) {
		t.Fatalf("probe: %+v %v", probe, err)
	}
	for _, token := range []string{"", "dokp_wrong", strings.TrimPrefix(probe.Token, ProbeTokenPrefix)} {
		if _, err := cp.ProbeByToken(ctx, token); !errors.Is(err, ErrUnauthenticated) {
			t.Fatalf("wrong token %q: %v", token, err)
		}
	}
	fra, err := cp.ProbeByToken(ctx, probe.Token)
	if err != nil || fra.ID != probe.ID {
		t.Fatalf("its token: %+v %v", fra, err)
	}
	fail := func(at time.Time) []uptime.Result {
		return []uptime.Result{{CheckID: auto.ID, At: at, OK: false, Error: "connection refused"}, {CheckID: custom.ID, At: at, OK: true, LatencyMS: 9}}
	}
	svc := &agentService{cp: cp}
	n2 := context.WithValue(ctx, nodeIDKey{}, "n2")
	report := func(results []uptime.Result) {
		t.Helper()
		var req agentv1.UptimeRequest
		for _, r := range results {
			req.Results = append(req.Results, &agentv1.UptimeResult{CheckId: r.CheckID, Time: r.At.Unix(), Ok: r.OK, Error: r.Error, LatencyMs: uint32(r.LatencyMS)})
		}
		resp, err := svc.Uptime(n2, &req)
		if err != nil || len(resp.GetChecks()) != 2 {
			t.Fatalf("n2 exchange: %+v %v", resp, err)
		}
		if _, err := cp.ProbeExchange(ctx, fra, "203.0.113.7", results); err != nil {
			t.Fatal(err)
		}
	}
	report(fail(now.Add(-time.Minute)))
	now = now.Add(30 * time.Second)
	if err := cp.EvaluateUptime(ctx); err != nil {
		t.Fatal(err)
	}
	if c, _ := cp.GetUptimeCheck(ctx, "shop", auto.ID); c.Status != state.UptimeUp && c.Status != state.UptimeUnknown {
		t.Fatalf("down after one failure: %s", c.Status)
	}
	report(fail(now))
	now = now.Add(30 * time.Second)
	if err := cp.EvaluateUptime(ctx); err != nil {
		t.Fatal(err)
	}
	view, err := cp.GetUptimeCheck(ctx, "shop", auto.ID)
	if err != nil || view.Status != state.UptimeDown || len(view.Locations) != 2 || !strings.Contains(view.LastError, "2 of 2") {
		t.Fatalf("down: %+v %v", view, err)
	}
	if c, _ := cp.GetUptimeCheck(ctx, "shop", custom.ID); c.Status != state.UptimeUp {
		t.Fatalf("custom: %s", c.Status)
	}
	alerts, err := cp.conditions(ctx, now, ruleBook{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var down *state.Alert
	for _, a := range alerts {
		if a.Rule == RuleUptimeDown {
			down = &a
		}
	}
	if down == nil || down.Service != "web" || down.Project != "shop" || !strings.Contains(down.Message, "connection refused") {
		t.Fatalf("alerts: %+v", alerts)
	}
	in, err := store.OpenAutoIncident(ctx, auto.ID)
	if err != nil || in.Title != "shop.example.com is down" {
		t.Fatalf("incident: %+v %v", in, err)
	}

	// A status page names the check its own way, and shows no errors.
	if _, err := cp.SaveStatusPage(ctx, state.StatusPage{Slug: "shop", Title: "Shop", Domain: "shop.example.com"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("page on a service's domain: %v", err)
	}
	page, err := cp.SaveStatusPage(ctx, state.StatusPage{Slug: "shop", Title: "Shop", Domain: "status.shop.example.com",
		Groups: []state.StatusGroup{{Name: "Store", Components: []state.StatusComponent{{CheckID: auto.ID, Name: "Storefront"}, {CheckID: custom.ID}}}}})
	if err != nil || page.Groups[0].Components[1].Name != "db" {
		t.Fatalf("page: %+v %v", page, err)
	}
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx"},
		state.ServiceOptions{Domains: []state.Domain{{Host: "status.shop.example.com"}}}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("service on a page's domain: %v", err)
	}
	sv, err := cp.StatusPageView(ctx, page)
	if err != nil || sv.Overall != "degraded" || len(sv.Active) != 1 || sv.Active[0].Title != "Storefront is down" {
		t.Fatalf("view: %+v %v", sv, err)
	}
	for _, u := range sv.Active[0].Updates {
		if strings.Contains(u.Message, "refused") || strings.Contains(u.Message, "example.com") {
			t.Fatalf("the page shows the error: %q", u.Message)
		}
	}
	if len(sv.Groups[0].Components[0].Days) != StatusPageDays {
		t.Fatalf("days: %d", len(sv.Groups[0].Components[0].Days))
	}
	if domains, _ := cp.StatusDomains(ctx); len(domains) != 1 {
		t.Fatalf("status domains: %q", domains)
	}

	// It recovers: the incident closes.
	ok := func(at time.Time) []uptime.Result {
		return []uptime.Result{{CheckID: auto.ID, At: at, OK: true, StatusCode: 200, LatencyMS: 40}}
	}
	report(ok(now))
	now = now.Add(5 * time.Minute)
	report(ok(now))
	if err := cp.EvaluateUptime(ctx); err != nil {
		t.Fatal(err)
	}
	if c, _ := cp.GetUptimeCheck(ctx, "shop", auto.ID); c.Status != state.UptimeUp {
		t.Fatalf("recovered: %s", c.Status)
	}
	if _, err := store.OpenAutoIncident(ctx, auto.ID); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("incident still open: %v", err)
	}
	list, err := cp.ListIncidents(ctx)
	if err != nil || len(list) != 1 || list[0].ResolvedAt == nil || !strings.Contains(list[0].Updates[0].Message, "Recovered after") {
		t.Fatalf("incidents: %+v %v", list, err)
	}
	sv, _ = cp.StatusPageView(ctx, page)
	if sv.Overall != "operational" || len(sv.Past) != 1 || !strings.HasPrefix(sv.Past[0].Updates[0].Message, "Recovered after") {
		t.Fatalf("after recovery: %+v", sv)
	}

	// Written incidents.
	manual, err := cp.OpenIncident(ctx, page.ID, IncidentRequest{Title: "Database upgrade", Impact: "maintenance", Message: "Upgrading Postgres.", By: "ada"})
	if err != nil || manual.Status != state.IncidentInvestigating {
		t.Fatalf("manual: %+v %v", manual, err)
	}
	if sv, _ := cp.StatusPageView(ctx, page); sv.Overall != "maintenance" {
		t.Fatalf("overall during maintenance: %s", sv.Overall)
	}
	if _, err := cp.OpenIncident(ctx, page.ID, IncidentRequest{Title: "x", Status: "resolved", Message: "x"}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("open resolved: %v", err)
	}
	if _, err := cp.UpdateIncident(ctx, manual.ID, IncidentRequest{Status: "resolved", Message: "Done."}); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.UpdateIncident(ctx, manual.ID, IncidentRequest{Status: "monitoring", Message: "Again?"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("update after resolve: %v", err)
	}
}
