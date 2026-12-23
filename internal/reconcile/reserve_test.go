package reconcile

import (
	"context"
	"testing"

	"github.com/Disdemon/Slipway/internal/workload"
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
	// and no app is safer than Slipway.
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
