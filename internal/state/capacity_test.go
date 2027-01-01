package state

import (
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/workload"
)

const gib = 1 << 30

// sized gives nodes their size, as their metrics do.
func sized(t *testing.T, s *PostgresStore, memory map[string]int64) {
	t.Helper()
	for id, total := range memory {
		if err := s.SaveMetrics(ctx, id, []NodeSample{
			{At: t0, CPUs: 2, MemoryUsed: 1, MemoryTotal: 1},
			{At: t0.Add(time.Minute), CPU: 25, CPUs: 2, MemoryUsed: total / 2, MemoryTotal: total, DiskUsed: 10 * gib, DiskTotal: 40 * gib},
		}, nil); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReservedMemoryPicksServer(t *testing.T) {
	s := replicaSetup(t, 3) // web is on n1
	sized(t, s, map[string]int64{"n1": 8 * gib, "n2": 2 * gib, "n3": 4 * gib})

	// n2 and n3 run nothing: without a reservation the first of them is
	// taken, with one the first that has room.
	if svc, _ := put(t, s, "shop", workload.Spec{Name: "big", Image: "x", MemoryReserved: 3 * gib}, ""); svc.NodeID != "n3" {
		t.Errorf("3 GiB reserved went to %s", svc.NodeID)
	}
	if svc, _ := put(t, s, "shop", workload.Spec{Name: "small", Image: "x"}, ""); svc.NodeID != "n2" {
		t.Errorf("no reservation went to %s", svc.NodeID)
	}
	// n3 has too little left now, so the busier n1 gets it.
	if svc, _ := put(t, s, "shop", workload.Spec{Name: "big2", Image: "x", MemoryReserved: 2 * gib}, ""); svc.NodeID != "n1" {
		t.Errorf("2 GiB more went to %s", svc.NodeID)
	}
	// CPU counts as well: 2 cores each.
	if svc, _ := put(t, s, "shop", workload.Spec{Name: "cpu", Image: "x", CPUReserved: 2000}, ""); svc.NodeID != "n2" {
		t.Errorf("2 cores went to %s", svc.NodeID)
	}
	if svc, _ := put(t, s, "shop", workload.Spec{Name: "cpu2", Image: "x", CPUReserved: 1000}, ""); svc.NodeID != "n3" {
		t.Errorf("1 core more went to %s", svc.NodeID)
	}
	// Nowhere has room for this: it still runs, and the server is said to be
	// too full.
	svc, _ := put(t, s, "shop", workload.Spec{Name: "huge", Image: "x", MemoryBytes: 64 * gib, MemoryReserved: 32 * gib}, "")
	if svc.NodeID == "" {
		t.Error("a service nobody has room for does not run")
	}
	// A change to a running service does not move it.
	if moved, _ := put(t, s, "shop", workload.Spec{Name: "small", Image: "x", MemoryReserved: 3 * gib}, ""); moved.NodeID != "n2" {
		t.Errorf("small moved to %s", moved.NodeID)
	}

	got, err := s.NodeCapacities(ctx)
	if err != nil {
		t.Fatal(err)
	}
	n1 := got["n1"]
	if n1.MemoryTotal != 8*gib || n1.MemoryUsed != 4*gib || n1.CPUs != 2 || n1.CPUPercent != 25 || n1.DiskUsed != 10*gib || n1.DiskTotal != 40*gib {
		t.Errorf("n1 is sized %+v", n1)
	}
	var reserved, limits, cpu int64
	services, unlimited := 0, 0
	for _, c := range got {
		reserved, limits, cpu = reserved+c.MemoryReserved, limits+c.MemoryLimits, cpu+c.CPUReserved
		services, unlimited = services+c.Services, unlimited+c.Unlimited
	}
	if reserved != 40*gib || limits != 64*gib || cpu != 3000 || services != 7 || unlimited != 6 {
		t.Errorf("reserved %d, limits %d, cpu %d, %d services, %d unlimited", reserved/gib, limits/gib, cpu, services, unlimited)
	}
}

func TestReplicasCountWhatEachReserves(t *testing.T) {
	s := replicaSetup(t, 2)
	put(t, s, "shop", workload.Spec{Name: "web", Image: "nginx", MemoryBytes: gib, MemoryReserved: gib / 2}, "")
	scale(t, s, "web", 2)
	got, err := s.NodeCapacities(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"n1", "n2"} {
		if c := got[id]; c.MemoryReserved != gib/2 || c.MemoryLimits != gib || c.Services != 1 || c.MemoryTotal != 0 {
			t.Errorf("%s: %+v", id, c)
		}
	}
}

func TestWorkloadUsage(t *testing.T) {
	s := replicaSetup(t, 1)
	var works []WorkloadSample
	for i := range 10 {
		at := t0.Add(time.Duration(i) * time.Minute)
		works = append(works, WorkloadSample{Workload: "shop-web", At: at, CPU: float64(i), MemoryUsed: int64(100 - i)})
		if i < 5 {
			works = append(works, WorkloadSample{Workload: "shop-web-r2", At: at, CPU: 50, MemoryUsed: 20})
		}
	}
	if err := s.SaveMetrics(ctx, "n1", nil, works); err != nil {
		t.Fatal(err)
	}
	u, err := s.WorkloadUsage(ctx, []string{"shop-web", "shop-web-r2"}, t0.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	want := WorkloadUsage{Minutes: 9, Newest: t0.Add(9 * time.Minute), MemoryNow: 91, MemoryAverage: 95, MemoryPeak: 99,
		CPUNow: 50, CPUAverage: 50, CPUPeak: 50}
	if u != want {
		t.Errorf("got %+v\nwant %+v", u, want)
	}
	if u, err = s.WorkloadUsage(ctx, []string{"shop-other"}, t0); err != nil || u != (WorkloadUsage{}) {
		t.Errorf("a service never measured: %+v %v", u, err)
	}
}
