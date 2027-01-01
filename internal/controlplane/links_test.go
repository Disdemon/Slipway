package controlplane

import (
	"context"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

func TestEnvironmentLinks(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 30, 0, time.UTC)
	cp, _ := observeSetup(t, &now)
	ctx := context.Background()
	for _, name := range []string{"api", "cache"} {
		if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: name, Image: "x:1"}, state.ServiceOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	running := func(node string, addresses map[string]string) {
		var list []*agentv1.WorkloadStatus
		for name, a := range addresses {
			list = append(list, &agentv1.WorkloadStatus{Name: name, State: agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, Address: a})
		}
		cp.reports.set(node, &agentv1.ReportStatusRequest{Workloads: list}, now)
	}
	running("n1", map[string]string{"shop-web": "10.240.16.66", "shop-api": "10.240.16.67"})
	running("n2", map[string]string{"shop-cache": "10.240.32.66"})

	send := func(at time.Time, s *agentv1.MetricsSample) {
		t.Helper()
		s.Time = at.Unix()
		node := context.WithValue(ctx, nodeIDKey{}, "n1")
		if _, err := (&agentService{cp: cp}).ReportMetrics(node, &agentv1.ReportMetricsRequest{Samples: []*agentv1.MetricsSample{s}}); err != nil {
			t.Fatal(err)
		}
	}
	// An agent that cannot count yet.
	if got, err := cp.EnvironmentLinks(ctx, "shop", "", ""); err != nil || len(got.Links) != 0 || len(got.Uncounted) != 1 {
		t.Fatalf("before any: %+v %v", got, err)
	}
	minute := now.Truncate(time.Minute).Add(-5 * time.Minute)
	sample := func() *agentv1.MetricsSample {
		return &agentv1.MetricsSample{LinkCounting: agentv1.LinkCounting_LINK_COUNTING_ON, Links: []*agentv1.WorkloadLink{
			{From: "shop-web", To: "shop-api", Bytes: 100, Opened: 2},
			{From: "shop-api", To: "shop-web", Bytes: 900},
			{From: "shop-api", ToAddress: "10.240.32.66", Bytes: 50},      // on n2, over a connection it keeps
			{From: "shop-api", ToAddress: "10.240.32.99", Bytes: 1},       // nobody there
			{From: "shop-cache", To: "shop-api", Bytes: 1 << 40},          // not this node's
			{From: "shop-api", To: "shop-cache", Bytes: 1 << 40},          // it is not here
			{From: "shop-web", To: "shop-web", Bytes: 1 << 40, Opened: 9}, // itself
		}}
	}
	send(minute, sample())
	send(minute, sample()) // sent again
	send(minute.Add(time.Minute), &agentv1.MetricsSample{Links: []*agentv1.WorkloadLink{{From: "shop-web", To: "shop-api", Bytes: 11, Opened: 1}}})

	got, err := cp.EnvironmentLinks(ctx, "shop", "", "1h")
	if err != nil || len(got.Links) != 2 || len(got.Uncounted) != 0 {
		t.Fatalf("links %+v %v", got, err)
	}
	a, b := got.Links[0], got.Links[1]
	if a.From != "web" || a.To != "api" || a.Sent != 111 || a.Received != 900 || a.Opened != 3 || a.Guessed || len(a.Counts) != 60 {
		t.Errorf("web and api: %+v", a)
	}
	if i := int(minute.Sub(got.From) / time.Minute); a.Counts[i] != 1000 || a.Counts[i+1] != 11 {
		t.Errorf("counts %v", a.Counts)
	}
	if b.From != "api" || b.To != "cache" || b.Sent != 50 || !b.Guessed {
		t.Errorf("api and cache: %+v", b)
	}

	send(minute.Add(2*time.Minute), &agentv1.MetricsSample{LinkCounting: agentv1.LinkCounting_LINK_COUNTING_FAILED, LinkError: "no version 2 cgroups"})
	if got, err = cp.EnvironmentLinks(ctx, "shop", "", ""); err != nil || len(got.Uncounted) != 1 || got.Uncounted[0].Error != "no version 2 cgroups" {
		t.Errorf("a node that cannot: %+v %v", got.Uncounted, err)
	}
	if _, err := cp.EnvironmentLinks(ctx, "shop", "", "2h"); err == nil {
		t.Error("a range that is not offered")
	}
}
