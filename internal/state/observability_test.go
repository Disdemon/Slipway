package state

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/traffic"
)

func TestMetrics(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	var nodes []NodeSample
	var works []WorkloadSample
	for i := range 10 {
		at := t0.Add(time.Duration(i) * time.Minute)
		nodes = append(nodes, NodeSample{At: at, CPU: float64(i * 10), CPUs: 2, MemoryUsed: 100, MemoryTotal: 1000, DiskUsed: 50, DiskTotal: 500, NetRx: 10, NetTx: int64(i)})
		works = append(works, WorkloadSample{Workload: "shop-web", At: at, CPU: 50, MemoryUsed: int64(i), MemoryLimit: 200, Restarts: i / 5})
	}
	if err := s.SaveMetrics(ctx, "n1", nodes, works); err != nil {
		t.Fatal(err)
	}
	// Sent again after a dropped reply: kept once.
	if err := s.SaveMetrics(ctx, "n1", nodes[:2], works[:2]); err != nil {
		t.Fatal(err)
	}

	pts, err := s.NodeMetrics(ctx, "n1", t0, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(pts) != 2 || !pts[0].At.Equal(t0) || pts[0].CPU != 20 || pts[1].CPU != 70 || pts[0].DiskTotal != 500 || pts[1].NetTx != 7 {
		t.Fatalf("node points = %+v", pts)
	}
	pts, err = s.WorkloadMetrics(ctx, []string{"shop-web"}, t0.Add(5*time.Minute), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(pts) != 5 || pts[0].MemoryUsed != 5 || pts[0].MemoryTotal != 200 || pts[0].Restarts != 1 {
		t.Fatalf("workload points = %+v", pts)
	}

	latest, err := s.RecentNodeSamples(ctx, t0.Add(8*time.Minute))
	if err != nil || len(latest) != 1 || latest["n1"].CPU != 90 {
		t.Fatalf("recent nodes = %v %v", latest, err)
	}
	recent, err := s.RecentWorkloadSamples(ctx, t0.Add(8*time.Minute))
	if err != nil || len(recent) != 2 || recent[0].MemoryUsed != 8 {
		t.Fatalf("recent workloads = %v %v", recent, err)
	}

	if err := s.PruneMetrics(ctx, t0.Add(9*time.Minute), t0); err != nil {
		t.Fatal(err)
	}
	if pts, _ := s.NodeMetrics(ctx, "n1", t0, time.Minute); len(pts) != 1 {
		t.Fatalf("after prune: %d points", len(pts))
	}
	if pts, _ := s.WorkloadMetrics(ctx, []string{"shop-web"}, t0, time.Minute); len(pts) != 1 {
		t.Fatalf("after prune: %d workload points", len(pts))
	}
}

func TestAlerts(t *testing.T) {
	s := openStore(t)

	// Channels.
	hook, err := s.CreateAlertChannel(ctx, AlertChannel{Kind: ChannelWebhook, Name: "ops", URL: "https://example.com/hook"}, t0)
	if err != nil || hook.Secret == "" || hook.ID == "" {
		t.Fatalf("webhook = %+v %v", hook, err)
	}
	disc, err := s.CreateAlertChannel(ctx, AlertChannel{Kind: ChannelDiscord, Name: "dev", URL: "https://discord.com/api/webhooks/1/x"}, t0.Add(time.Second))
	if err != nil || disc.Secret != "" {
		t.Fatalf("discord = %+v %v", disc, err)
	}
	if err := s.RecordAlertDelivery(ctx, disc.ID, t0, "429 Too Many Requests"); err != nil {
		t.Fatal(err)
	}
	chans, err := s.ListAlertChannels(ctx)
	if err != nil || len(chans) != 2 || chans[0].Secret != hook.Secret || chans[1].LastError != "429 Too Many Requests" || chans[1].LastSentAt == nil {
		t.Fatalf("channels = %+v %v", chans, err)
	}
	for i := range MaxAlertChannels - 2 {
		if _, err := s.CreateAlertChannel(ctx, AlertChannel{Kind: ChannelDiscord, Name: "x", URL: "u"}, t0.Add(time.Duration(i+2)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.CreateAlertChannel(ctx, AlertChannel{Kind: ChannelDiscord, Name: "x", URL: "u"}, t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("over the limit: %v", err)
	}
	if err := s.DeleteAlertChannel(ctx, disc.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAlertChannel(ctx, disc.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete twice: %v", err)
	}

	// Rules: what was changed, for everyone and for a project.
	off, on, eighty, minute := false, true, 80, 60
	for _, r := range []AlertRuleSetting{
		{Rule: "disk_full", Enabled: &off},
		{Rule: "disk_full", Enabled: &on, Threshold: &eighty, ForSeconds: &minute},
		{Rule: "node_offline", Enabled: &off},
		{Rule: "memory_high", Threshold: &eighty},
		{Rule: "memory_high"}, // forgotten again
	} {
		if err := s.SetAlertRule(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	rules, err := s.AlertRules(ctx)
	if err != nil || len(rules) != 2 || !*rules["disk_full"].Enabled || *rules["disk_full"].Threshold != 80 ||
		*rules["disk_full"].ForSeconds != 60 || *rules["node_offline"].Enabled || rules["node_offline"].Threshold != nil {
		t.Fatalf("rules = %+v %v", rules, err)
	}
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	if err := s.SetProjectAlertRule(ctx, "shop", AlertRuleSetting{Rule: "memory_high", Threshold: &eighty}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetProjectAlertRule(ctx, "shop", AlertRuleSetting{Rule: "restart_loop", Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetProjectAlertRule(ctx, "nope", AlertRuleSetting{Rule: "restart_loop", Enabled: &off}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown project: %v", err)
	}
	mine, err := s.ProjectAlertRules(ctx, "shop")
	if err != nil || len(mine["shop"]) != 2 || mine["shop"]["memory_high"].Enabled != nil || *mine["shop"]["restart_loop"].Enabled {
		t.Fatalf("project rules = %+v %v", mine, err)
	}
	if err := s.SetProjectAlertRule(ctx, "shop", AlertRuleSetting{Rule: "memory_high"}); err != nil {
		t.Fatal(err)
	}
	if all, err := s.ProjectAlertRules(ctx, ""); err != nil || len(all["shop"]) != 1 {
		t.Fatalf("after forgetting = %+v %v", all, err)
	}
	// Removing the project removes what it changed.
	if err := deleteProject(s, "shop", 0); err != nil {
		t.Fatal(err)
	}
	if all, err := s.ProjectAlertRules(ctx, ""); err != nil || len(all) != 0 {
		t.Fatalf("after deleting the project = %+v %v", all, err)
	}

	// A Telegram channel keeps its chat and its token.
	if err := s.DeleteAlertChannel(ctx, mustChannels(t, s)[0].ID); err != nil {
		t.Fatal(err)
	}
	tg, err := s.CreateAlertChannel(ctx, AlertChannel{Kind: ChannelTelegram, Name: "ops", ChatID: "-100123", Secret: "123456:abc"}, t0)
	if err != nil || tg.Secret != "123456:abc" {
		t.Fatalf("telegram channel = %+v %v", tg, err)
	}
	found := false
	for _, c := range mustChannels(t, s) {
		if c.ID == tg.ID {
			found = c.ChatID == "-100123" && c.Secret == "123456:abc" && c.URL == ""
		}
	}
	if !found {
		t.Fatal("the Telegram channel did not come back")
	}

	// Alerts fire once per key until resolved.
	a, created, err := s.FireAlert(ctx, Alert{Rule: "service_down", Key: "svc_1", Subject: "shop/web", Project: "shop", Service: "web", Message: "it stopped"}, t0)
	if err != nil || !created || !a.Firing || a.ID == 0 {
		t.Fatalf("fire = %+v %v %v", a, created, err)
	}
	again, created, err := s.FireAlert(ctx, Alert{Rule: "service_down", Key: "svc_1", Subject: "shop/web", Message: "still"}, t0.Add(time.Minute))
	if err != nil || created || again.ID != a.ID || again.Message != "it stopped" {
		t.Fatalf("fire again = %+v %v %v", again, created, err)
	}
	if _, _, err := s.FireAlert(ctx, Alert{Rule: "disk_full", Key: "n1", Subject: "node n1", Message: "92%"}, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	res, ok, err := s.ResolveAlert(ctx, a.ID, t0.Add(2*time.Minute))
	if err != nil || !ok || res.Firing || res.ResolvedAt == nil {
		t.Fatalf("resolve = %+v %v %v", res, ok, err)
	}
	if _, ok, err := s.ResolveAlert(ctx, a.ID, t0.Add(3*time.Minute)); err != nil || ok {
		t.Fatalf("resolve twice: %v %v", ok, err)
	}
	// After resolving, the same condition can fire anew.
	b, created, err := s.FireAlert(ctx, Alert{Rule: "service_down", Key: "svc_1", Subject: "shop/web", Message: "down again"}, t0.Add(4*time.Minute))
	if err != nil || !created || b.ID == a.ID {
		t.Fatalf("fire after resolve = %+v %v %v", b, created, err)
	}

	all, err := s.ListAlerts(ctx, false, nil, 0)
	if err != nil || len(all) != 3 || !all[0].Firing || !all[1].Firing || all[2].Firing || all[0].ID != b.ID {
		t.Fatalf("alerts = %+v %v", all, err)
	}
	firing, err := s.ListAlerts(ctx, true, nil, 0)
	if err != nil || len(firing) != 2 {
		t.Fatalf("firing = %+v %v", firing, err)
	}
	if err := s.PruneAlerts(ctx, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if all, _ := s.ListAlerts(ctx, false, nil, 0); len(all) != 2 {
		t.Fatalf("after prune: %d alerts", len(all))
	}
}

// The newest alerts of some projects are theirs, however many others have.
func TestAlertsOfSomeProjects(t *testing.T) {
	s := openStore(t)
	for i, project := range []string{"blog", "", "shop", "shop"} {
		a := Alert{Rule: "service_down", Key: fmt.Sprint(i), Subject: fmt.Sprint(i), Project: project}
		if _, _, err := s.FireAlert(ctx, a, t0.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		projects []string
		want     string
	}{{nil, "3 2"}, {[]string{"blog"}, "1 0"}, {[]string{"shop", "blog"}, "3 2"}, {[]string{}, "1"}} {
		list, err := s.ListAlerts(ctx, false, c.projects, 2)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, a := range list {
			got = append(got, a.Subject)
		}
		if strings.Join(got, " ") != c.want {
			t.Errorf("the newest two of %q: %v, want %s", c.projects, got, c.want)
		}
	}
}

func mustChannels(t *testing.T, s *PostgresStore) []AlertChannel {
	t.Helper()
	list, err := s.ListAlertChannels(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// Minutes older than a week become hours, which charts read the same way.
func TestThinMetrics(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	at := t0.UTC().Truncate(time.Hour)
	for i := range 180 {
		m := at.Add(time.Duration(i) * time.Minute)
		if err := s.SaveMetrics(ctx, "n1", []NodeSample{{At: m, CPU: float64(i % 60), CPUs: 2, MemoryUsed: 100, MemoryTotal: 200}},
			[]WorkloadSample{{Workload: "w", At: m, CPU: float64(i % 60), MemoryUsed: int64(i / 60), Restarts: i / 60}}); err != nil {
			t.Fatal(err)
		}
		n := traffic.Counts{OK: 2, ServerErrors: 1}
		n.Latency[1] = 3
		if err := s.SaveTraffic(ctx, "n1", []TrafficSample{{Workload: "w", At: m, Counts: n}}); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveLinks(ctx, "n1", []LinkSample{{Workload: "w", Peer: "db", At: m, Bytes: 10, Opened: 1}}); err != nil {
			t.Fatal(err)
		}
	}
	rows := func() (n [4]int) {
		for i, table := range []string{"node_metrics", "workload_metrics", "workload_traffic", "workload_links"} {
			if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM "+table).Scan(&n[i]); err != nil {
				t.Fatal(err)
			}
		}
		return n
	}
	// Half past the second hour: only the first two are whole hours. Doing it
	// again changes nothing.
	for range 2 {
		if err := s.PruneMetrics(ctx, at, at.Add(2*time.Hour+30*time.Minute)); err != nil {
			t.Fatal(err)
		}
		if n := rows(); n != [4]int{62, 62, 62, 62} {
			t.Fatalf("rows %v", n)
		}
	}
	pts, err := s.WorkloadMetrics(ctx, []string{"w"}, at, time.Hour)
	if err != nil || len(pts) != 3 {
		t.Fatalf("points %+v %v", pts, err)
	}
	for i, p := range pts {
		if !p.At.Equal(at.Add(time.Duration(i)*time.Hour)) || p.CPU != 29.5 || p.MemoryUsed != int64(i) || p.Restarts != i {
			t.Errorf("point %d: %+v", i, p)
		}
	}
	counts, err := s.Traffic(ctx, []string{"w"}, at, time.Hour)
	if err != nil || len(counts) != 3 {
		t.Fatalf("traffic %+v %v", counts, err)
	}
	for i, c := range counts {
		if c.OK != 120 || c.ServerErrors != 60 || c.Latency[1] != 180 {
			t.Errorf("traffic %d: %+v", i, c)
		}
	}
	links, err := s.Links(ctx, []string{"w", "db"}, at, time.Hour)
	if err != nil || len(links) != 3 {
		t.Fatalf("links %+v %v", links, err)
	}
	for i, l := range links {
		if l.Peer != "db" || l.Bytes != 600 || l.Opened != 60 {
			t.Errorf("link %d: %+v", i, l)
		}
	}
	// Only between workloads that were both asked for.
	if links, err = s.Links(ctx, []string{"w"}, at, time.Hour); err != nil || len(links) != 0 {
		t.Errorf("links of one %+v %v", links, err)
	}
}
