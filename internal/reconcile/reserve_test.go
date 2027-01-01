package reconcile

import (
	"context"
	"testing"

	"github.com/Disdemon/DokForge/internal/guard"
	"github.com/Disdemon/DokForge/internal/workload"
)

func TestReservations(t *testing.T) {
	w := &Workloads{NodeID: "n1", MemTotal: func(context.Context) int64 { return 4 << 30 }}
	host := func(s workload.Spec) (reservation, shares int64, score int) {
		h := w.containerConfig(s, "app:1", "h").HostConfig
		return h.MemoryReservation, h.CPUShares, h.OomScoreAdj
	}
	if r, c, o := host(workload.Spec{Name: "web"}); r != 0 || c != 0 || o != AppOomScore {
		t.Errorf("nothing reserved: %d %d %d", r, c, o)
	}
	// A quarter of the memory takes 250 of 1000 points off.
	if r, c, o := host(workload.Spec{Name: "web", MemoryReserved: 1 << 30, CPUReserved: 1000}); r != 1<<30 || c != 10240 || o != 250 {
		t.Errorf("1 GiB and a core: %d %d %d", r, c, o)
	}
	// Reserving a little never makes an app worse off than reserving none,
	// and no app is safer than DokForge.
	if _, c, _ := host(workload.Spec{Name: "web", CPUReserved: 10}); c != 1024 {
		t.Errorf("a hundredth of a core: %d", c)
	}
	if _, _, o := host(workload.Spec{Name: "web", MemoryReserved: 64 << 30}); o != 100 {
		t.Errorf("more than there is: %d", o)
	}
	w.MemTotal = func(context.Context) int64 { return 0 }
	if _, _, o := host(workload.Spec{Name: "web", MemoryReserved: 1 << 30}); o != AppOomScore {
		t.Errorf("the server's memory is not known: %d", o)
	}
}

// TestMemoryCeiling: an app that has no limit, or one above the ceiling, gets
// the ceiling, so it reaches a limit of its own before all apps' together.
func TestMemoryCeiling(t *testing.T) {
	const gib = 1 << 30
	w := &Workloads{NodeID: "n1", MemoryCeiling: func(context.Context) int64 { return 3 * gib }}
	for _, c := range []struct {
		name         string
		spec         workload.Spec
		memory, swap int64
		marked       bool
	}{
		{"no limit", workload.Spec{}, 3 * gib, -1, true},
		{"its own limit", workload.Spec{MemoryBytes: gib}, gib, 0, false},
		{"a limit above the ceiling", workload.Spec{MemoryBytes: 8 * gib}, 3 * gib, -1, false},
		{"some reserved", workload.Spec{MemoryReserved: gib}, 3 * gib, -1, true},
		// Docker refuses a limit below what is reserved.
		{"more reserved than the ceiling", workload.Spec{MemoryReserved: 4 * gib}, 0, 0, false},
	} {
		cfg := w.containerConfig(c.spec, "app:1", "h")
		if h := cfg.HostConfig; h.Memory != c.memory || h.MemorySwap != c.swap || (cfg.Labels[guard.LabelCeiling] != "") != c.marked {
			t.Errorf("%s: memory %d, swap %d, labels %v", c.name, h.Memory, h.MemorySwap, cfg.Labels)
		}
	}
	w.MemoryCeiling = func(context.Context) int64 { return 0 }
	if h := w.containerConfig(workload.Spec{}, "app:1", "h").HostConfig; h.Memory != 0 || h.MemorySwap != 0 {
		t.Errorf("no slice: %d %d", h.Memory, h.MemorySwap)
	}
}
