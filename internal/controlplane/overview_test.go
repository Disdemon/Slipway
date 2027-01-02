package controlplane

import (
	"context"
	"slices"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/traffic"
	"github.com/Disdemon/DokForge/internal/workload"
)

func TestOverview(t *testing.T) {
	now := time.Now().UTC()
	cp, _ := observeSetup(t, &now)
	ctx := context.Background()
	if _, err := cp.CreateProject(ctx, "blog"); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.PutService(ctx, "blog", "", workload.Spec{Name: "app", Image: "app:1"}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	reportWeb(cp, agentv1.WorkloadState_WORKLOAD_STATE_RUNNING, now)
	minute := now.Truncate(time.Minute).Add(-2 * time.Minute)
	sendTraffic(t, cp, minute, "shop-web", requestCounts(9, 1, 40))
	if err := cp.store.SaveTraffic(ctx, "n1", []state.TrafficSample{{Workload: "blog-app", At: minute, Counts: traffic.FromProto(requestCounts(30, 0, 40))}}); err != nil {
		t.Fatal(err)
	}

	got, err := cp.Overview(ctx, state.User{Role: state.RoleAdmin})
	if err != nil || len(got.Traffic) != 2 || got.Traffic[0].Project != "blog" || got.Traffic[0].Requests != 30 ||
		got.Traffic[1].Requests != 10 || got.Traffic[1].Failed != 1 || len(got.Traffic[1].Counts) != 24 ||
		slices.Max(got.Traffic[1].Counts) != 10 || slices.Max(got.Traffic[1].Failures) != 1 {
		t.Fatalf("an admin's traffic: %+v %v", got.Traffic, err)
	}
	seen := map[string]bool{}
	for _, e := range got.Events {
		seen[e.Project] = true
	}
	if !seen["shop"] || !seen["blog"] {
		t.Errorf("an admin's events: %+v", got.Events)
	}

	// Others see their own projects only.
	got, err = cp.Overview(ctx, state.User{Role: state.RoleDeveloper, Projects: []string{"shop"}})
	if err != nil || len(got.Traffic) != 1 || got.Traffic[0].Project != "shop" || len(got.Events) == 0 {
		t.Fatalf("a developer's: %+v %v", got, err)
	}
	for _, e := range got.Events {
		if e.Project != "shop" {
			t.Errorf("a developer sees %+v", e)
		}
	}
	got, err = cp.Overview(ctx, state.User{Role: state.RoleViewer})
	if err != nil || len(got.Traffic) != 0 || len(got.Events) != 0 || got.Events == nil || got.Traffic == nil {
		t.Errorf("someone with no projects: %+v %v", got, err)
	}
}
