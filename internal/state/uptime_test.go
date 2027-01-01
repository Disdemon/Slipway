package state

import (
	"errors"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/workload"
)

func TestUptimeChecks(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	opts := ServiceOptions{Domains: []Domain{{Host: "shop.example.com"}, {Host: "www.shop.example.com"}}}
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx"}, opts, t0); err != nil {
		t.Fatal(err)
	}

	// Every domain gets a check, once.
	added, removed, err := s.SyncDomainChecks(ctx, t0)
	if err != nil || added != 2 || removed != 0 {
		t.Fatalf("sync: +%d -%d %v", added, removed, err)
	}
	if added, _, _ := s.SyncDomainChecks(ctx, t0); added != 0 {
		t.Fatalf("second sync added %d", added)
	}
	checks, err := s.ListUptimeChecks(ctx)
	if err != nil || len(checks) != 2 {
		t.Fatalf("checks: %+v %v", checks, err)
	}
	auto := checks[0]
	if !auto.Auto || auto.Service != "web" || auto.Environment != "production" || auto.Target != "https://"+auto.Domain+"/" ||
		auto.Status != UptimeUnknown || auto.Interval != 60 || !auto.Enabled {
		t.Fatalf("auto check: %+v", auto)
	}
	// People change a domain's check; syncing keeps their change.
	path := "https://" + auto.Domain + "/healthz"
	if _, err := s.UpdateUptimeCheck(ctx, auto.ID, UptimeCheckUpdate{Target: &path}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SyncDomainChecks(ctx, t0); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetUptimeCheck(ctx, auto.ID); got.Target != path {
		t.Fatalf("sync overwrote the target: %s", got.Target)
	}
	if err := s.DeleteUptimeCheck(ctx, auto.ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("delete auto check: %v", err)
	}

	// A check people add.
	custom, err := s.CreateUptimeCheck(ctx, UptimeCheck{Project: "shop", Name: "docs", Kind: "keyword", Target: "https://docs.example.org/",
		Keyword: "Welcome", Interval: 120, Timeout: 5, Enabled: true}, t0)
	if err != nil || custom.Auto || custom.Keyword != "Welcome" || custom.Project != "shop" {
		t.Fatalf("custom: %+v %v", custom, err)
	}
	if _, err := s.CreateUptimeCheck(ctx, UptimeCheck{Project: "nope", Kind: "tcp", Target: "a:1", Interval: 60, Timeout: 5}, t0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("check in a missing project: %v", err)
	}

	// Results from two places; the day's latency counts passing runs only.
	t1 := t0.Add(time.Minute)
	err = s.RecordUptimeResults(ctx, []UptimeResult{
		{CheckID: custom.ID, Location: "node:n1", At: t1, OK: true, StatusCode: 200, LatencyMS: 100, CertExpires: t0.Add(30 * 24 * time.Hour)},
		{CheckID: custom.ID, Location: "probe:p1", At: t1, OK: true, StatusCode: 200, LatencyMS: 300},
		{CheckID: custom.ID, Location: "probe:p1", At: t1.Add(time.Minute), OK: false, Error: "timed out"},
		{CheckID: 99999, Location: "node:n1", At: t1, OK: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	results, err := s.UptimeResultsSince(ctx, custom.ID, t0)
	if err != nil || len(results) != 3 || results[2].Error != "timed out" {
		t.Fatalf("results: %+v %v", results, err)
	}
	if all, _ := s.UptimeResultsSince(ctx, 0, t0); len(all) != 3 {
		t.Fatalf("results of a missing check were kept: %d", len(all))
	}
	if got, _ := s.GetUptimeCheck(ctx, custom.ID); got.CertExpiresAt == nil || !got.CertExpiresAt.Equal(t0.Add(30*24*time.Hour)) {
		t.Fatalf("cert expiry: %v", got.CertExpiresAt)
	}

	// Verdicts set the status and add time up or down.
	err = s.SetUptimeVerdicts(ctx, map[int64]UptimeVerdict{custom.ID: {Status: UptimeUp, At: t1, LatencyMS: 200}}, 30*time.Second, t1)
	if err != nil {
		t.Fatal(err)
	}
	t2 := t1.Add(30 * time.Second)
	if err := s.SetUptimeVerdicts(ctx, map[int64]UptimeVerdict{custom.ID: {Status: UptimeUp}}, 30*time.Second, t2); err != nil {
		t.Fatal(err)
	}
	t3 := t2.Add(30 * time.Second)
	if err := s.SetUptimeVerdicts(ctx, map[int64]UptimeVerdict{custom.ID: {Status: UptimeDown, At: t3, Error: "down"}}, 30*time.Second, t3); err != nil {
		t.Fatal(err)
	}
	got, _ := s.GetUptimeCheck(ctx, custom.ID)
	if got.Status != UptimeDown || got.StatusSince == nil || !got.StatusSince.Equal(t3) || got.LastError != "down" || got.LastCheckedAt == nil {
		t.Fatalf("status: %+v", got)
	}
	days, err := s.UptimeDays(ctx, []int64{custom.ID}, t0)
	if err != nil || len(days) != 1 || days[0].UpSeconds != 60 || days[0].DownSeconds != 30 || days[0].LatencyMS != 200 {
		t.Fatalf("days: %+v %v", days, err)
	}
	// Changing what it checks starts the status afresh.
	off := false
	if got, _ := s.UpdateUptimeCheck(ctx, custom.ID, UptimeCheckUpdate{Enabled: &off}); got.Status != UptimeUnknown || got.StatusSince != nil || got.Enabled {
		t.Fatalf("turned off: %+v", got)
	}

	// The domain goes, and so does its check.
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx"},
		ServiceOptions{Domains: []Domain{{Host: "shop.example.com"}}}, t0); err != nil {
		t.Fatal(err)
	}
	if _, removed, _ := s.SyncDomainChecks(ctx, t0); removed != 1 {
		t.Fatalf("removed %d", removed)
	}

	// Old results and days are pruned.
	if err := s.PruneUptime(ctx, t0.Add(8*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if all, _ := s.UptimeResultsSince(ctx, 0, t0); len(all) != 0 {
		t.Fatalf("results after a week: %d", len(all))
	}
	if days, _ := s.UptimeDays(ctx, []int64{custom.ID}, t0); len(days) != 1 {
		t.Fatalf("days pruned too soon: %d", len(days))
	}
	if err := s.PruneUptime(ctx, t0.Add(92*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if days, _ := s.UptimeDays(ctx, []int64{custom.ID}, t0); len(days) != 0 {
		t.Fatalf("days after 90: %d", len(days))
	}
	if err := s.DeleteUptimeCheck(ctx, custom.ID); err != nil {
		t.Fatal(err)
	}
}

func TestProbesAndStatusPages(t *testing.T) {
	s := openStore(t)
	p, err := s.CreateProbe(ctx, Probe{ID: "probe_1", Name: "fra-1", Prefix: "dokp_abcde", Hash: []byte("h1"), CreatedAt: t0})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateProbe(ctx, Probe{ID: "probe_2", Name: "fra-1", Hash: []byte("h2"), CreatedAt: t0}); !errors.Is(err, ErrConflict) {
		t.Fatalf("same name: %v", err)
	}
	if got, err := s.ProbeByHash(ctx, []byte("h1")); err != nil || got.ID != p.ID {
		t.Fatalf("by hash: %+v %v", got, err)
	}
	if _, err := s.ProbeByHash(ctx, []byte("nope")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown hash: %v", err)
	}
	if err := s.TouchProbe(ctx, p.ID, "203.0.113.7", t0); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.ListProbes(ctx); len(list) != 1 || list[0].LastAddress != "203.0.113.7" || list[0].LastSeenAt == nil {
		t.Fatalf("probes: %+v", list)
	}
	if err := s.DeleteProbe(ctx, "fra-1"); err != nil {
		t.Fatal(err)
	}

	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	c, err := s.CreateUptimeCheck(ctx, UptimeCheck{Project: "shop", Name: "api", Kind: "http", Target: "https://api.example.com/", Interval: 60, Timeout: 10, Enabled: true}, t0)
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.SaveStatusPage(ctx, StatusPage{Slug: "acme", Title: "Acme", Domain: "status.acme.test",
		Groups: []StatusGroup{{Name: "Core", Components: []StatusComponent{{CheckID: c.ID, Name: "API"}}}}}, t0)
	if err != nil || page.ID == 0 || len(page.CheckIDs()) != 1 {
		t.Fatalf("page: %+v %v", page, err)
	}
	if _, err := s.SaveStatusPage(ctx, StatusPage{Slug: "other", Title: "Other", Domain: "status.acme.test", Groups: []StatusGroup{}}, t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("same domain: %v", err)
	}
	for _, q := range []struct {
		id           int64
		slug, domain string
	}{{page.ID, "", ""}, {0, "acme", ""}, {0, "", "status.acme.test"}} {
		if got, err := s.GetStatusPage(ctx, q.id, q.slug, q.domain); err != nil || got.ID != page.ID {
			t.Fatalf("get %+v: %v", q, err)
		}
	}
	if domains, _ := s.StatusDomains(ctx); len(domains) != 1 || domains[0] != "status.acme.test" {
		t.Fatalf("domains: %q", domains)
	}

	// An auto incident opens once per outage.
	in, ok, err := s.OpenIncident(ctx, Incident{CheckID: c.ID, Title: "api is down", Status: IncidentInvestigating, Impact: ImpactMajor, Auto: true, StartedAt: t0},
		IncidentUpdate{Message: "found down", By: "DokForge"})
	if err != nil || !ok || len(in.Updates) != 1 {
		t.Fatalf("open: %+v %v %v", in, ok, err)
	}
	if _, ok, err := s.OpenIncident(ctx, Incident{CheckID: c.ID, Title: "again", Status: IncidentInvestigating, Impact: ImpactMajor, Auto: true, StartedAt: t0},
		IncidentUpdate{Message: "x"}); ok || err != nil {
		t.Fatalf("second open: %v %v", ok, err)
	}
	if open, err := s.OpenAutoIncident(ctx, c.ID); err != nil || open.ID != in.ID {
		t.Fatalf("open auto: %+v %v", open, err)
	}
	t1 := t0.Add(10 * time.Minute)
	in, err = s.UpdateIncident(ctx, in.ID, IncidentUpdate{Status: IncidentResolved, Message: "back", By: "DokForge", CreatedAt: t1})
	if err != nil || in.ResolvedAt == nil || !in.ResolvedAt.Equal(t1) || len(in.Updates) != 2 || in.Updates[0].Message != "back" {
		t.Fatalf("resolve: %+v %v", in, err)
	}
	if _, err := s.UpdateIncident(ctx, in.ID, IncidentUpdate{Status: IncidentMonitoring, Message: "x", CreatedAt: t1}); !errors.Is(err, ErrConflict) {
		t.Fatalf("update resolved: %v", err)
	}
	if _, err := s.OpenAutoIncident(ctx, c.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("open auto after resolve: %v", err)
	}
	// After recovery, the next outage opens a new one.
	if _, ok, _ := s.OpenIncident(ctx, Incident{CheckID: c.ID, Title: "api is down", Status: IncidentInvestigating, Impact: ImpactMajor, Auto: true, StartedAt: t1},
		IncidentUpdate{Message: "again"}); !ok {
		t.Fatal("no second outage")
	}
	manual, _, err := s.OpenIncident(ctx, Incident{PageID: page.ID, Title: "Maintenance", Status: IncidentIdentified, Impact: ImpactMaintenance, StartedAt: t1},
		IncidentUpdate{Message: "Upgrading", By: "Ada"})
	if err != nil || manual.PageID != page.ID || manual.Updates[0].By != "Ada" {
		t.Fatalf("manual: %+v %v", manual, err)
	}
	list, err := s.ListIncidents(ctx, IncidentFilter{CheckIDs: page.CheckIDs(), PageID: page.ID, Since: t0})
	if err != nil || len(list) != 3 {
		t.Fatalf("page incidents: %d %v", len(list), err)
	}
	if all, _ := s.ListIncidents(ctx, IncidentFilter{All: true, Since: t1.Add(time.Hour)}); len(all) != 2 {
		t.Fatalf("open incidents: %d", len(all))
	}
	if err := s.DeleteStatusPage(ctx, page.ID); err != nil {
		t.Fatal(err)
	}
	if all, _ := s.ListIncidents(ctx, IncidentFilter{All: true, Since: t0}); len(all) != 2 {
		t.Fatalf("incidents after the page went: %d", len(all))
	}
}
