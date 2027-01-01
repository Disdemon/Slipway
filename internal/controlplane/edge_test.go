package controlplane

import (
	"context"
	"errors"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/uptime"
	"github.com/Disdemon/DokForge/internal/workload"
)

// routeOf is what a node is sent for a domain, nil if it is sent nothing.
func routeOf(t *testing.T, cp *ControlPlane, nodeID, domain string) *agentv1.Route {
	t.Helper()
	ctx := context.Background()
	node, services, err := cp.store.NodeServices(ctx, nodeID)
	if err != nil {
		t.Fatal(err)
	}
	doc, _ := cp.placedState(ctx, node, services, nil, nil)
	for _, r := range doc.GetRoutes() {
		if r.GetDomain() == domain {
			return r
		}
	}
	return nil
}

func TestMaintenanceIsNotAnOutage(t *testing.T) {
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	cp, _ := predeployCluster(t, &now, []string{"n1", "n2"})
	ctx := context.Background()
	const host = "shop.example.com"
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx"},
		state.ServiceOptions{Domains: []state.Domain{{Host: host}}, PinnedNode: "n1"}); err != nil {
		t.Fatal(err)
	}
	if err := cp.EvaluateUptime(ctx); err != nil {
		t.Fatal(err)
	}
	checks, err := cp.ListUptimeChecks(ctx)
	if err != nil || len(checks) != 1 {
		t.Fatalf("checks: %+v %v", checks, err)
	}
	id := checks[0].ID

	// n2 sees the domain fail twice: it is down, with an incident and an alert.
	fail := func() {
		t.Helper()
		var results []state.UptimeResult
		for _, at := range []time.Time{now.Add(-time.Minute), now} {
			results = append(results, state.UptimeResult{CheckID: id, Location: "node:n2", At: at, Error: "503 Service Unavailable"})
		}
		if err := cp.store.RecordUptimeResults(ctx, results); err != nil {
			t.Fatal(err)
		}
	}
	evaluate := func() string {
		t.Helper()
		if err := cp.EvaluateUptime(ctx); err != nil {
			t.Fatal(err)
		}
		c, err := cp.GetUptimeCheck(ctx, "shop", id)
		if err != nil {
			t.Fatal(err)
		}
		return c.Status
	}
	alerting := func() bool {
		t.Helper()
		alerts, err := cp.conditions(ctx, now, ruleBook{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range alerts {
			if a.Rule == RuleUptimeDown || a.Rule == RuleServiceDown {
				return true
			}
		}
		return false
	}
	fail()
	if got := evaluate(); got != state.UptimeDown || !alerting() {
		t.Fatalf("before maintenance: %s, alerting %v", got, alerting())
	}
	if _, err := cp.store.OpenAutoIncident(ctx, id); err != nil {
		t.Fatalf("no incident: %v", err)
	}

	view, err := cp.SetMaintenance(ctx, "shop", "", "web", state.MaintenanceChange{Enabled: true})
	if err != nil || !view.Maintaining() {
		t.Fatalf("on: %v %+v", err, view.Maintenance)
	}
	if r := routeOf(t, cp, "n1", host); r.GetMaintenance() == nil {
		t.Fatalf("route: %v", r)
	}
	now = now.Add(time.Minute)
	fail()
	if got := evaluate(); got != state.UptimeMaintenance || alerting() {
		t.Fatalf("in maintenance: %s, alerting %v", got, alerting())
	}
	if _, err := cp.store.OpenAutoIncident(ctx, id); !errors.Is(err, state.ErrNotFound) {
		t.Fatalf("the incident is still open: %v", err)
	}
	for _, c := range cp.checksFor(ctx, "n2") {
		if c.ID == id {
			t.Fatal("n2 still checks the maintenance page")
		}
	}

	// Off again, what was seen of the maintenance page does not count.
	now = now.Add(time.Minute)
	if _, err := cp.SetMaintenance(ctx, "shop", "", "web", state.MaintenanceChange{}); err != nil {
		t.Fatal(err)
	}
	if r := routeOf(t, cp, "n1", host); r == nil || r.GetMaintenance() != nil {
		t.Fatalf("route: %v", r)
	}
	if got := evaluate(); got == state.UptimeDown || alerting() {
		t.Fatalf("just after: %s", got)
	}
}

// The automatic check of a domain behind a password gets a 401, which is the
// domain answering, not an outage.
func TestAPasswordIsNotAnOutage(t *testing.T) {
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	cp, _ := predeployCluster(t, &now, []string{"n1", "n2"})
	ctx := context.Background()
	const host, www = "shop.example.com", "www.shop.example.com"
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx"},
		state.ServiceOptions{PinnedNode: "n1", Domains: []state.Domain{{Host: host},
			{Host: www, Rules: &state.EdgeRules{Redirects: []state.Redirect{{From: "/*", To: "https://" + host + "/*"}}}}}}); err != nil {
		t.Fatal(err)
	}
	if err := cp.EvaluateUptime(ctx); err != nil {
		t.Fatal(err)
	}
	// run reports a 401 for every check twice over, as n2 would, and returns
	// the statuses by domain.
	run := func() map[string]string {
		t.Helper()
		for range 2 {
			now = now.Add(time.Minute)
			var results []uptime.Result
			for _, c := range cp.checksFor(ctx, "n2") {
				results = append(results, uptime.Result{CheckID: c.ID, At: now, StatusCode: 401, Error: "answered 401 Unauthorized"})
			}
			if _, err := cp.exchangeUptime(ctx, "node:n2", "n2", results); err != nil {
				t.Fatal(err)
			}
		}
		if err := cp.EvaluateUptime(ctx); err != nil {
			t.Fatal(err)
		}
		checks, err := cp.ListUptimeChecks(ctx)
		if err != nil || len(checks) != 2 {
			t.Fatalf("checks: %+v %v", checks, err)
		}
		out := map[string]string{}
		for _, c := range checks {
			out[c.Domain] = c.Status
			if c.PasswordProtected != (c.Status == state.UptimeUp) {
				t.Errorf("%s: protected %v, %s", c.Domain, c.PasswordProtected, c.Status)
			}
		}
		return out
	}
	if got := run(); got[host] != state.UptimeDown || got[www] != state.UptimeDown {
		t.Fatalf("a 401 with no password set: %v", got)
	}
	if _, err := cp.SetDomainRules(ctx, "shop", host,
		state.EdgeRules{BasicAuth: []state.BasicAuthUser{{Username: "ada", Password: "correct-horse"}}}); err != nil {
		t.Fatal(err)
	}
	// The domain, and the one that redirects to it, are up.
	now = now.Add(10 * time.Minute)
	if got := run(); got[host] != state.UptimeUp || got[www] != state.UptimeUp {
		t.Fatalf("behind a password: %v", got)
	}
}

func TestAnOldAgentServesNoProtectedDomain(t *testing.T) {
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	cp, _ := predeployCluster(t, &now, []string{"n1"})
	ctx := context.Background()
	const locked, open = "locked.example.com", "open.example.com"
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx"},
		state.ServiceOptions{Domains: []state.Domain{{Host: locked}, {Host: open}}}); err != nil {
		t.Fatal(err)
	}
	rules, err := cp.SetDomainRules(ctx, "shop", locked,
		state.EdgeRules{BasicAuth: []state.BasicAuthUser{{Username: "ada", Password: "correct-horse"}}})
	if err != nil || len(rules.BasicAuth) != 1 || rules.BasicAuth[0].Password != "" {
		t.Fatalf("set: %+v %v", rules, err)
	}
	if r := routeOf(t, cp, "n1", locked); !r.GetProtected() || len(r.GetBasicAuth()) != 1 {
		t.Fatalf("route: %v", r)
	}

	// The server's agent is replaced by one that knows no passwords.
	cp.hub.subscribe("n1", now, true, true, false, true, true, true, true, true, true, true)
	if r := routeOf(t, cp, "n1", locked); r != nil {
		t.Fatalf("served without its password: %v", r)
	}
	if r := routeOf(t, cp, "n1", open); r == nil {
		t.Fatal("the open domain is left out too")
	}
	if _, err := cp.SetMaintenance(ctx, "shop", "", "web", state.MaintenanceChange{Enabled: true}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("maintenance on an old server: %v", err)
	}
	if _, err := cp.SetDomainRules(ctx, "shop", open,
		state.EdgeRules{BasicAuth: []state.BasicAuthUser{{Username: "ada", Password: "correct-horse"}}}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("a password on an old server: %v", err)
	}
}
