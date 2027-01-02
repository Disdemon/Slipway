package controlplane

import (
	"context"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/traffic"
	"github.com/Disdemon/DokForge/internal/workload"
)

func TestRecordsOfReachableProjects(t *testing.T) {
	now := time.Now().UTC()
	cp, _ := observeSetup(t, &now)
	ctx := context.Background()
	if _, err := cp.CreateProject(ctx, "blog"); err != nil {
		t.Fatal(err)
	}
	app, err := cp.PutService(ctx, "blog", "", workload.Spec{Name: "app", Image: "app:1"}, state.ServiceOptions{})
	if err != nil {
		t.Fatal(err)
	}
	last := now.Add(-time.Minute - trafficDelay).Truncate(time.Minute).Add(-time.Minute)
	var samples []state.TrafficSample
	for _, at := range []time.Time{last.Add(-20 * time.Minute), last, now.Truncate(time.Minute)} { // too old, counted, on its way
		samples = append(samples, state.TrafficSample{Workload: "blog-app", At: at, Counts: traffic.FromProto(requestCounts(15, 5, 40))})
	}
	if err := cp.store.SaveTraffic(ctx, "n1", samples); err != nil {
		t.Fatal(err)
	}
	admin := state.User{Role: state.RoleAdmin}
	shop := state.User{Role: state.RoleDeveloper, Projects: []string{"shop"}}
	nobody := state.User{Role: state.RoleViewer}

	for _, c := range []struct {
		u       state.User
		project string
		want    int
	}{{admin, "", 2}, {admin, "blog", 1}, {shop, "", 1}, {shop, "blog", 0}, {nobody, "", 0}} {
		list, err := cp.DeployRecords(ctx, c.u, c.project, state.RecordFilter{})
		if err != nil || list == nil || len(list) != c.want {
			t.Errorf("%s asks for %q: %+v %v", c.u.Role, c.project, list, err)
		}
	}
	got, err := cp.RequestsNow(ctx, admin)
	if err != nil || len(got) != 1 || got[0].ServiceID != app.ID || got[0].PerMinute != 4 || got[0].Failing != 0.25 {
		t.Errorf("requests: %+v %v", got, err)
	}
	if got, err := cp.RequestsNow(ctx, shop); err != nil || got == nil || len(got) != 0 {
		t.Errorf("another project's requests: %+v %v", got, err)
	}
	if got, err := cp.NewestBackups(ctx, nobody); err != nil || got == nil || len(got) != 0 {
		t.Errorf("no backups: %+v %v", got, err)
	}
	if got, err := cp.BackupRecords(ctx, admin, "", state.RecordFilter{}); err != nil || len(got) != 0 {
		t.Errorf("no backups yet: %+v %v", got, err)
	}
}
