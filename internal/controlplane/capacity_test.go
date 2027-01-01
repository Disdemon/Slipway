package controlplane

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

func TestAdviseMemory(t *testing.T) {
	const mib = 1 << 20
	for _, tc := range []struct {
		name        string
		minutes     int
		peak, limit int64
		want        int64
		says        string
	}{
		{"never measured", 0, 0, 0, 0, "Not measured yet"},
		{"an hour", 60, 300 * mib, 0, 0, "about a day"},
		{"no limit", 1500, 300 * mib, 0, 512 * mib, "limit: 512 MiB"},
		{"tiny", 1500, 3 * mib, 0, 64 * mib, "limit: 64 MiB"},
		{"close to its limit", 1500, 490 * mib, 512 * mib, 768 * mib, "came close"},
		{"far too much", 1500, 100 * mib, 2048 * mib, 192 * mib, "far less"},
		{"fits", 1500, 300 * mib, 512 * mib, 0, "fits what it uses"},
	} {
		got, says := adviseMemory(state.WorkloadUsage{Minutes: tc.minutes, MemoryPeak: tc.peak * 1}, tc.limit)
		if got != tc.want || !strings.Contains(says, tc.says) {
			t.Errorf("%s: %d MiB, %q", tc.name, got/mib, says)
		}
	}
}

func TestNodeCapacity(t *testing.T) {
	const gib = 1 << 30
	if nodeCapacity(state.NodeCapacity{Services: 2}) != nil {
		t.Error("a node that sent no metrics has a size")
	}
	for _, tc := range []struct {
		name          string
		c             state.NodeCapacity
		warning, note string
	}{
		{"fine", state.NodeCapacity{MemoryReserved: gib, MemoryLimits: 3 * gib}, "", ""},
		{"too much memory reserved", state.NodeCapacity{MemoryReserved: 4 * gib, MemoryLimits: 9 * gib}, "reserve 4 GiB of memory, but only 3.6 GiB", ""},
		{"too much CPU reserved", state.NodeCapacity{CPUReserved: 2500}, "2.5 CPU cores, but it has 2", ""},
		{"limits above what there is", state.NodeCapacity{MemoryLimits: 6 * gib}, "", "add up to 6 GiB"},
	} {
		tc.c.MemoryTotal, tc.c.CPUs = 4*gib, 2
		got := nodeCapacity(tc.c)
		if (got.Warning == "") != (tc.warning == "") || !strings.Contains(got.Warning, tc.warning) ||
			(got.Note == "") != (tc.note == "") || !strings.Contains(got.Note, tc.note) {
			t.Errorf("%s: warning %q, note %q", tc.name, got.Warning, got.Note)
		}
	}
}

func TestUsageBesideLimits(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	cp := newControlPlane(t, func() time.Time { return now })
	ctx := context.Background()
	enroll(t, cp, now, "n1")
	if _, err := cp.PutService(ctx, "default", "", workload.Spec{Name: "web", Image: "app:1"}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	var works []state.WorkloadSample
	for i := range 1300 {
		works = append(works, state.WorkloadSample{Workload: "default-web", At: now.Add(-time.Duration(i) * time.Minute), CPU: 5, MemoryUsed: int64(200+i%100) << 20})
	}
	if err := cp.store.SaveMetrics(ctx, "n1", []state.NodeSample{{At: now, CPUs: 2, MemoryTotal: 4 << 30, MemoryUsed: 1 << 30}}, works); err != nil {
		t.Fatal(err)
	}

	u, err := cp.ServiceUsage(ctx, "default", "", "web")
	if err != nil {
		t.Fatal(err)
	}
	if u.MemoryNow != 200<<20 || u.MemoryPeak != 299<<20 || u.SuggestedMemory != 512<<20 || u.Days != 7 || u.Minutes != 1300 {
		t.Errorf("usage %+v", u)
	}
	services, err := cp.ListServices(ctx, "", "")
	if err != nil || len(services) != 1 || services[0].InUse == nil || services[0].InUse.Memory != 200<<20 {
		t.Errorf("listed %+v %v", services, err)
	}
	nodes, err := cp.ListNodes(ctx)
	if err != nil || nodes[0].Capacity == nil || nodes[0].Capacity.Unlimited != 1 || nodes[0].Capacity.MemoryUsed != 1<<30 {
		t.Errorf("nodes %+v %v", nodes, err)
	}

	// Stopped an hour ago: it uses nothing now, but its peak still counts.
	now = now.Add(time.Hour)
	if u, err = cp.ServiceUsage(ctx, "default", "", "web"); err != nil || u.MemoryNow != 0 || u.MemoryPeak != 299<<20 {
		t.Errorf("an hour later: %+v %v", u, err)
	}
}

func TestReservationOldAgent(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	cp, subs := predeployCluster(t, &now, []string{"n1"})
	ctx := context.Background()
	cp.hub.unsubscribe(subs["n1"], now)
	cp.hub.subscribe("n1", now, true, true, true, true, false, true, true, true, true, true)
	putWeb(t, cp, "plain", "app:1", nil)
	if _, err := cp.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "app:1", MemoryReserved: 64 << 20}, state.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := given(t, cp, "n1"); len(got) != 1 {
		t.Errorf("an old agent is given %v", got)
	}
	svc, err := cp.store.GetService(ctx, "shop", "", "web")
	if err != nil {
		t.Fatal(err)
	}
	if svc.Deploy.Status != state.DeployFailed || !strings.Contains(svc.Deploy.Message, "too old for reserved memory") {
		t.Errorf("the deploy is %s: %s", svc.Deploy.Status, svc.Deploy.Message)
	}
}
