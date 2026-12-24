package state

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/Slipway/internal/workload"
)

// measured saves a sample of nodes n1..n<nodes>, each 4 cores and 8 GiB with
// used in use, and of workloads that use 512 MiB each.
func measured(t *testing.T, s *PostgresStore, at time.Time, used map[string]int64, cpu map[string]float64, workloads map[string]float64) {
	t.Helper()
	for id, u := range used {
		if err := s.SaveMetrics(ctx, id, []NodeSample{{At: at, CPU: cpu[id], CPUs: 4, MemoryUsed: u, MemoryTotal: 8 * gib}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range workloads {
		if err := s.SaveMetrics(ctx, "n1", nil, []WorkloadSample{{Workload: name, At: at, CPU: c, MemoryUsed: gib / 2}}); err != nil {
			t.Fatal(err)
		}
	}
}

func autoscale(t *testing.T, s *PostgresStore, a Autoscale) Service {
	t.Helper()
	svc, _, err := s.SetAutoscale(ctx, "shop", "", "web", &a, nil, t0)
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func scaleTo(t *testing.T, s *PostgresStore, svc Service, n int, offline ...string) (Service, Change) {
	t.Helper()
	svc, change, err := s.ScaleTo(ctx, svc.ID, n, "busy: 91% CPU each", offline, t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return svc, change
}

func succeeded(t *testing.T, s *PostgresStore, svc Service) {
	t.Helper()
	if _, err := s.FinishDeploy(ctx, svc.ID, svc.Deploy.Number, DeploySucceeded, "", t0); err != nil {
		t.Fatal(err)
	}
}

func TestAutoscaleSetting(t *testing.T) {
	s := replicaSetup(t, 3)
	for _, bad := range []Autoscale{{Min: 2, Max: 2}, {Min: 0, Max: 0}, {Min: 1, Max: 21}, {Min: -1, Max: 3}, {Min: 1, Max: 3, CPUPercent: 95},
		{Min: 1, Max: 3, CPUPercent: 5}, {Min: 1, Max: 3, RequestsPerMinute: -1}} {
		if _, _, err := s.SetAutoscale(ctx, "shop", "", "web", &bad, nil, t0); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	// The fewest start right away, like any replicas, on servers apart.
	svc := autoscale(t, s, Autoscale{Min: 2, Max: 5})
	if svc.Autoscale == nil || svc.Autoscale.CPUPercent != DefaultAutoscaleCPU || svc.Replicas != 2 {
		t.Fatalf("%+v, %d replicas", svc.Autoscale, svc.Replicas)
	}
	if n := placementNodes(svc); n[0] == n[1] || n[1] == "" {
		t.Errorf("replicas on %v", n)
	}
	// What needs one replica, or a number that stays, is refused.
	if _, _, err := s.ScaleService(ctx, "shop", "", "web", 3, t0); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "scales automatically") {
		t.Errorf("scale by hand: %v", err)
	}
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx", Volumes: []workload.Volume{{Name: "data", Path: "/data"}}}, ServiceOptions{}, t0); !errors.Is(err, ErrInvalid) {
		t.Errorf("a volume: %v", err)
	}
	if why := svc.CannotSleep(); why == "" {
		t.Error("it may sleep")
	}
	put(t, s, "shop", workload.Spec{Name: "files", Image: "nginx", Volumes: []workload.Volume{{Name: "data", Path: "/data"}}}, "")
	if _, _, err := s.SetAutoscale(ctx, "shop", "", "files", &Autoscale{Min: 1, Max: 2}, nil, t0); !errors.Is(err, ErrInvalid) {
		t.Errorf("one with volumes: %v", err)
	}
	// Turned off, it keeps the replicas it has.
	svc, _, err := s.SetAutoscale(ctx, "shop", "", "web", nil, nil, t0)
	if err != nil || svc.Autoscale != nil || svc.Replicas != 2 {
		t.Errorf("off: %+v %d %v", svc.Autoscale, svc.Replicas, err)
	}
	// Turned on with fewer allowed than it has, the others leave.
	if svc, _ = scale(t, s, "web", 4); svc.Replicas != 4 {
		t.Fatal(svc.Replicas)
	}
	if svc = autoscale(t, s, Autoscale{Min: 1, Max: 3}); svc.Replicas != 4 || svc.Serving() != 3 || !svc.Leaving(4) || svc.Leaving(3) {
		t.Errorf("serving %d of %d", svc.Serving(), svc.Replicas)
	}
}

func TestScaleToWhereThereIsRoom(t *testing.T) {
	s := replicaSetup(t, 3)
	svc := autoscale(t, s, Autoscale{Min: 1, Max: 10})
	if got, _ := scaleTo(t, s, svc, 3); got.Replicas != 1 {
		t.Fatalf("scaled to %d while its deploy goes on", got.Replicas)
	}
	succeeded(t, s, svc)
	// Nobody knows how much the servers have.
	if got, change := scaleTo(t, s, svc, 3); got.Replicas != 1 || len(change.Nodes) > 0 && got.Serving() != 1 {
		t.Fatalf("%d replicas on unmeasured servers", got.Replicas)
	}
	// 8 GiB, of which apps may use 7.2: n1 has room for one more, n2 for
	// three, and n3 is flat out.
	measured(t, s, t0, map[string]int64{"n1": 6*gib + gib/2, "n2": 5*gib + gib/2, "n3": gib}, map[string]float64{"n3": 97}, map[string]float64{"shop-web": 90})
	got, change := scaleTo(t, s, svc, 8)
	count := map[string]int{}
	for _, id := range placementNodes(got) {
		count[id]++
	}
	if got.Replicas != 5 || count["n1"] != 2 || count["n2"] != 3 || !slices.Contains(change.Nodes, "n2") {
		t.Fatalf("%d replicas on %v, told %v", got.Replicas, count, change.Nodes)
	}
	// They are counted although no sample shows them yet.
	if again, _ := scaleTo(t, s, svc, 8); again.Replicas != 5 {
		t.Errorf("%d replicas on second thought", again.Replicas)
	}
	// It is told in the timeline.
	events, err := s.Timeline(ctx, TimelineFilter{Project: "shop", Limit: 20})
	if err != nil || !slices.ContainsFunc(events, func(e TimelineEvent) bool {
		return slices.Contains(e.Changes, "replicas 1 → 5, busy: 91% CPU each")
	}) {
		t.Errorf("timeline: %+v %v", events, err)
	}
	// Spreading does not move those that come and go onto the busy server.
	if _, moves, err := s.SpreadReplicas(ctx, nil); err != nil || len(moves) > 0 {
		t.Errorf("spread: %+v %v", moves, err)
	}
}

func TestScaleToAvoidsOfflineServers(t *testing.T) {
	s := replicaSetup(t, 2)
	svc := autoscale(t, s, Autoscale{Min: 1, Max: 4})
	succeeded(t, s, svc)
	measured(t, s, t0, map[string]int64{"n1": gib, "n2": gib}, nil, nil)
	other := "n2"
	if svc.NodeID == "n2" {
		other = "n1"
	}
	got, _ := scaleTo(t, s, svc, 2, other)
	if n := placementNodes(got); len(n) != 2 || n[1] == other {
		t.Errorf("replicas on %v, and %s is offline", n, other)
	}
}

func TestDrainedReplicasGo(t *testing.T) {
	s := replicaSetup(t, 3)
	svc := autoscale(t, s, Autoscale{Min: 1, Max: 4})
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx"}, ServiceOptions{Domains: []Domain{{Host: "web.example.com"}}}, t0); err != nil {
		t.Fatal(err)
	}
	svc = getWeb(t, s)
	succeeded(t, s, svc)
	measured(t, s, t0, map[string]int64{"n1": gib, "n2": gib, "n3": gib}, nil, nil)
	svc, _ = scaleTo(t, s, svc, 4)
	if svc.Replicas != 4 {
		t.Fatal(svc.Replicas)
	}
	// A domain points at those that stay, whatever comes and goes.
	hosts, err := s.PublicHosts(ctx)
	if err != nil || len(hosts) != 1 || !slices.Equal(hosts[0].NodeIDs, []string{svc.NodeID}) {
		t.Errorf("hosts %+v %v", hosts, err)
	}
	before := generation(t, s, "n3")
	svc, change := scaleTo(t, s, svc, 2)
	if svc.Replicas != 4 || svc.Serving() != 2 || len(change.Nodes) != 3 || generation(t, s, "n3") == before {
		t.Fatalf("%d of %d, told %v", svc.Serving(), svc.Replicas, change.Nodes)
	}
	drained := t0.Add(time.Hour)
	if gone, _, err := s.FinishDrains(ctx, drained.Add(-time.Second)); err != nil || len(gone) != 0 {
		t.Fatalf("gone too soon: %d %v", len(gone), err)
	}
	// Busy again: one of them stays after all, and then all, with none made
	// anew.
	was := placementNodes(svc)
	if svc, _ = scaleTo(t, s, svc, 3); svc.Serving() != 3 || svc.Replicas != 4 {
		t.Errorf("%d of %d", svc.Serving(), svc.Replicas)
	}
	if svc, _ = scaleTo(t, s, svc, 4); svc.Serving() != 4 || svc.DrainAt != nil || !slices.Equal(placementNodes(svc), was) {
		t.Errorf("%d of %d on %v, were on %v", svc.Serving(), svc.Replicas, placementNodes(svc), was)
	}
	scaleTo(t, s, svc, 1)
	gone, change, err := s.FinishDrains(ctx, drained)
	if err != nil || len(gone) != 1 || gone[0].Replicas != 1 || len(change.Nodes) != 3 {
		t.Fatalf("finish: %+v %v %v", gone, change.Nodes, err)
	}
	if svc = getWeb(t, s); svc.Replicas != 1 || len(svc.ReplicaNodes) != 0 || svc.DrainTo != 0 {
		t.Errorf("left %d, %+v", svc.Replicas, svc.ReplicaNodes)
	}
}

func getWeb(t *testing.T, s *PostgresStore) Service {
	t.Helper()
	svc, err := s.GetService(ctx, "shop", "", "web")
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func TestServiceLoad(t *testing.T) {
	s := replicaSetup(t, 2)
	svc := autoscale(t, s, Autoscale{Min: 2, Max: 4})
	succeeded(t, s, svc)
	for i := range 3 {
		at := t0.Add(time.Duration(i-1) * time.Minute)
		measured(t, s, at, nil, nil, map[string]float64{"shop-web": 40, "shop-web-r2": 60, "shop-other": 100})
	}
	sample := TrafficSample{Workload: "shop-web", At: t0.Add(time.Minute)}
	sample.OK, sample.ServerErrors = 90, 10
	if err := s.SaveTraffic(ctx, "n1", []TrafficSample{sample}); err != nil {
		t.Fatal(err)
	}
	load, err := s.ServiceLoad(ctx, svc, t0.Add(-10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	want := []LoadMinute{{At: t0, Replicas: 2, CPU: 100}, {At: t0.Add(time.Minute), Replicas: 2, CPU: 100, Requests: 100}}
	if !load.Since.Equal(t0) || !slices.Equal(load.Minutes, want) {
		t.Errorf("load since %v: %+v", load.Since, load.Minutes)
	}
}
