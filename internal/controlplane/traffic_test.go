package controlplane

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/traffic"
)

func requestCounts(ok, failed int, ms float64) *agentv1.RequestCounts {
	var c traffic.Counts
	for range ok {
		c.Add(200, ms, 100)
	}
	for range failed {
		c.Add(502, ms, 100)
	}
	return c.Proto()
}

// sendTraffic reports a minute of a workload's requests as node n1.
func sendTraffic(t *testing.T, cp *ControlPlane, at time.Time, name string, c *agentv1.RequestCounts) {
	t.Helper()
	node := context.WithValue(context.Background(), nodeIDKey{}, "n1")
	if _, err := (&agentService{cp: cp}).ReportMetrics(node, &agentv1.ReportMetricsRequest{Samples: []*agentv1.MetricsSample{
		{Time: at.Unix(), Traffic: []*agentv1.WorkloadTraffic{{Name: name, Counts: c}}}}}); err != nil {
		t.Fatal(err)
	}
}

func TestServiceTraffic(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 30, 0, time.UTC)
	cp, _ := observeSetup(t, &now)
	ctx := context.Background()
	reportWeb(cp, agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, now)

	empty, err := cp.ServiceTraffic(ctx, "shop", "", "web", "")
	if err != nil || len(empty.Points) != 60 || empty.Total.Requests != 0 || empty.Off || len(empty.Outdated) != 1 {
		t.Fatalf("before any requests: %+v %v", empty, err)
	}
	minute := now.Truncate(time.Minute).Add(-5 * time.Minute)
	sendTraffic(t, cp, minute, "shop-web", requestCounts(9, 1, 40))
	sendTraffic(t, cp, minute, "shop-web", requestCounts(9, 1, 40)) // sent again
	sendTraffic(t, cp, minute.Add(time.Minute), "shop-web", requestCounts(10, 0, 400))
	sendTraffic(t, cp, minute, "other-node-app", requestCounts(5, 0, 1)) // not this node's

	got, err := cp.ServiceTraffic(ctx, "shop", "", "web", "1h")
	if err != nil || got.Step != 60 || len(got.Points) != 60 {
		t.Fatalf("traffic = %+v %v", got, err)
	}
	if n := got.Total; n.Requests != 20 || n.ServerErrors != 1 || n.OK != 19 || n.Bytes != 2000 || n.P50 < 35 || n.P50 > 50 || n.P95 < 300 || n.P95 > 500 {
		t.Errorf("total = %+v", n)
	}
	i := slices.IndexFunc(got.Points, func(p TrafficPoint) bool { return p.At.Equal(minute) })
	if i < 0 || got.Points[i].Requests.Requests != 10 || got.Points[i+1].Requests.Requests != 10 || got.Points[i+2].Requests.Requests != 0 {
		t.Errorf("points around %d = %+v", i, got.Points)
	}
	// Every range draws bars, and has the same requests in it.
	for _, r := range MetricsRanges {
		got, err := cp.ServiceTraffic(ctx, "shop", "", "web", r.Name)
		if err != nil || got.Total.Requests != 20 || len(got.Points) > 72 || len(got.Points) < 50 {
			t.Errorf("%s: %d requests in %d points, %v", r.Name, got.Total.Requests, len(got.Points), err)
		}
	}
	if _, err := cp.ServiceTraffic(ctx, "shop", "", "web", "2y"); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("a bad range: %v", err)
	}

	env, err := cp.EnvironmentTraffic(ctx, "shop", "", "1h")
	if err != nil || env.Total.Requests != 20 || len(env.Services) != 1 || env.Services[0].Service != "web" ||
		env.Services[0].Counts[i] != 10 || env.Services[0].Failed[i] != 1 || env.Points[i].ServerErrors != 1 {
		t.Errorf("environment = %+v %v", env, err)
	}
	if err := cp.store.PruneMetrics(ctx, now, now); err != nil {
		t.Fatal(err)
	}
	if got, _ := cp.ServiceTraffic(ctx, "shop", "", "web", "1h"); got.Total.Requests != 0 {
		t.Errorf("after pruning: %+v", got.Total)
	}
}

func TestErrorRateAlert(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 30, 0, time.UTC)
	cp, _ := observeSetup(t, &now)
	ctx := context.Background()
	reportWeb(cp, agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, now)
	firing := func() string {
		t.Helper()
		if err := checkAndSend(cp); err != nil {
			t.Fatal(err)
		}
		list, err := cp.ListAlerts(ctx, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range list {
			if a.Rule == RuleErrorRate {
				return a.Message
			}
		}
		return ""
	}
	send := func(ok, failed int) {
		sendTraffic(t, cp, now.Truncate(time.Minute).Add(-time.Minute), "shop-web", requestCounts(ok, failed, 10))
	}
	send(2, 3)
	if m := firing(); m != "" {
		t.Fatalf("five requests are too few: %q", m)
	}
	now = now.Add(time.Minute)
	send(30, 5)
	if m := firing(); !strings.Contains(m, "failed 8 of its 40 requests in the last 5 minutes (20%)") {
		t.Fatalf("message = %q", m)
	}
	// Visitors gave up: it is still broken for the ones who come.
	now = now.Add(8 * time.Minute)
	send(1, 2)
	if firing() == "" {
		t.Fatal("resolved while requests still fail")
	}
	now = now.Add(8 * time.Minute)
	send(50, 1)
	if m := firing(); m != "" {
		t.Fatalf("still firing: %q", m)
	}
}

func TestMergePages(t *testing.T) {
	page := func(path string, ok, failed int, ms float64) *agentv1.TrafficPage {
		return &agentv1.TrafficPage{Method: "GET", Path: path, Counts: requestCounts(ok, failed, ms)}
	}
	a := &agentv1.TrafficPagesReply{Pages: []*agentv1.TrafficPage{page("/", 200, 0, 5), page("/report", 6, 0, 4000), page("/pay", 1, 2, 5)},
		MoreBeforeNanos: 1e18}
	for range maxBusyPages {
		a.Pages = append(a.Pages, page("/p"+strings.Repeat("x", len(a.Pages)), 10, 0, 5))
	}
	a.Pages = append(a.Pages, page("/once", 1, 0, 9000))
	got := mergePages([]*agentv1.TrafficPagesReply{a, nil, {Pages: []*agentv1.TrafficPage{page("/", 100, 0, 5)}}})
	if got.Pages[0].Path != "/" || got.Pages[0].Requests.Requests != 300 || got.Since == nil {
		t.Fatalf("first = %+v, since %v", got.Pages[0], got.Since)
	}
	has := func(path string) bool {
		return slices.ContainsFunc(got.Pages, func(p TrafficPage) bool { return p.Path == path })
	}
	// Neither is among the busiest.
	if !has("/report") || !has("/pay") || has("/once") || got.Others != 2 {
		t.Errorf("report %v, pay %v, once %v, others %d", has("/report"), has("/pay"), has("/once"), got.Others)
	}
}
