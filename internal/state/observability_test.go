package state

import (
	"errors"
	"testing"
	"time"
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

	if err := s.PruneMetrics(ctx, t0.Add(9*time.Minute)); err != nil {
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

	// Rules.
	if err := s.SetAlertRule(ctx, "disk_full", false); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAlertRule(ctx, "disk_full", true); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAlertRule(ctx, "node_offline", false); err != nil {
		t.Fatal(err)
	}
	rules, err := s.AlertRules(ctx)
	if err != nil || len(rules) != 2 || !rules["disk_full"] || rules["node_offline"] {
		t.Fatalf("rules = %v %v", rules, err)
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

	all, err := s.ListAlerts(ctx, false, 0)
	if err != nil || len(all) != 3 || !all[0].Firing || !all[1].Firing || all[2].Firing || all[0].ID != b.ID {
		t.Fatalf("alerts = %+v %v", all, err)
	}
	firing, err := s.ListAlerts(ctx, true, 0)
	if err != nil || len(firing) != 2 {
		t.Fatalf("firing = %+v %v", firing, err)
	}
	if err := s.PruneAlerts(ctx, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if all, _ := s.ListAlerts(ctx, false, 0); len(all) != 2 {
		t.Fatalf("after prune: %d alerts", len(all))
	}
}
