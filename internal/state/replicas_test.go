package state

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/DokForge/internal/workload"
)

// replicaSetup makes nodes n1..n<nodes> and project shop with web on n1.
func replicaSetup(t *testing.T, nodes int) *PostgresStore {
	t.Helper()
	s := openStore(t)
	for i := 1; i <= nodes; i++ {
		enroll(t, s, "n"+string(rune('0'+i)), t0.Add(time.Duration(i)*time.Minute))
	}
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	put(t, s, "shop", workload.Spec{Name: "web", Image: "nginx"}, "")
	return s
}

func placementNodes(svc Service) []string {
	var out []string
	for _, r := range svc.Placements() {
		out = append(out, r.NodeID)
	}
	return out
}

func scale(t *testing.T, s *PostgresStore, name string, n int) (Service, Change) {
	t.Helper()
	svc, change, err := s.ScaleService(ctx, "shop", "", name, n, t0)
	if err != nil {
		t.Fatalf("scale %s to %d: %v", name, n, err)
	}
	return svc, change
}

func TestScaleSpreadsReplicas(t *testing.T) {
	s := replicaSetup(t, 3)
	svc, change := scale(t, s, "web", 3)
	nodes := placementNodes(svc)
	if svc.Replicas != 3 || len(nodes) != 3 || slices.Contains(nodes, "") {
		t.Fatalf("replicas %d on %v", svc.Replicas, nodes)
	}
	if sorted := slices.Sorted(slices.Values(nodes)); !slices.Equal(sorted, []string{"n1", "n2", "n3"}) {
		t.Errorf("replicas on %v, want one on each node", nodes)
	}
	for _, n := range []string{"n1", "n2", "n3"} {
		if !slices.Contains(change.Nodes, n) {
			t.Errorf("change %v misses %s", change.Nodes, n)
		}
	}

	// Each node runs its replica as its own workload.
	var names []string
	for _, n := range []string{"n1", "n2", "n3"} {
		_, services, err := s.NodeServices(ctx, n)
		if err != nil {
			t.Fatal(err)
		}
		for _, svc := range services {
			names = append(names, svc.WorkloadName())
		}
	}
	slices.Sort(names)
	if want := []string{"shop-web", "shop-web-r2", "shop-web-r3"}; !slices.Equal(names, want) {
		t.Errorf("workloads %v, want %v", names, want)
	}

	// A new spec reaches every replica's node.
	before := map[string]uint64{}
	for _, n := range []string{"n1", "n2", "n3"} {
		before[n] = generation(t, s, n)
	}
	put(t, s, "shop", workload.Spec{Name: "web", Image: "nginx:2"}, "")
	for _, n := range []string{"n1", "n2", "n3"} {
		if generation(t, s, n) == before[n] {
			t.Errorf("%s was not told of the new spec", n)
		}
		pending, err := s.PendingDeploys(ctx, n)
		if err != nil {
			t.Fatal(err)
		}
		if len(pending) != 1 || pending[0].Name != "web" {
			t.Errorf("%s pending deploys %v", n, pending)
		}
	}

	// More replicas than nodes: at most two on one.
	svc, _ = scale(t, s, "web", 5)
	count := map[string]int{}
	for _, n := range placementNodes(svc) {
		count[n]++
	}
	for n, c := range count {
		if n == "" || c > 2 {
			t.Errorf("replicas spread %v", count)
		}
	}

	// Fewer: the removed replicas' nodes hear of it.
	svc, change = scale(t, s, "web", 2)
	if len(svc.Placements()) != 2 || len(svc.ReplicaNodes) != 1 || svc.ReplicaNodes[0].Ordinal != 2 {
		t.Errorf("after scaling down: %+v", svc.Placements())
	}
	if len(change.Nodes) < 2 {
		t.Errorf("scaling down told %v", change.Nodes)
	}
	if _, _, err := s.ScaleService(ctx, "shop", "", "web", 2, t0); err != nil {
		t.Errorf("same count: %v", err)
	}
}

func TestScaleRefusals(t *testing.T) {
	s := replicaSetup(t, 2)
	for _, n := range []int{0, MaxReplicas + 1} {
		if _, _, err := s.ScaleService(ctx, "shop", "", "web", n, t0); !errors.Is(err, ErrInvalid) {
			t.Errorf("%d replicas: %v", n, err)
		}
	}
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "db"}, ServiceOptions{Database: &Database{Engine: "postgres"}}, t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ScaleService(ctx, "shop", "", "db", 2, t0); !errors.Is(err, ErrInvalid) {
		t.Errorf("database: %v", err)
	}
	put(t, s, "shop", workload.Spec{Name: "files", Image: "nginx", Volumes: []workload.Volume{{Name: "data", Path: "/data"}}}, "")
	if _, _, err := s.ScaleService(ctx, "shop", "", "files", 2, t0); !errors.Is(err, ErrInvalid) {
		t.Errorf("volumes: %v", err)
	}
	if _, _, err := s.ScaleService(ctx, "shop", "", "nope", 2, t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing service: %v", err)
	}

	// A replicated service cannot gain volumes.
	scale(t, s, "web", 2)
	_, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "web", Image: "nginx",
		Volumes: []workload.Volume{{Name: "data", Path: "/data"}}}, ServiceOptions{}, t0)
	if !errors.Is(err, ErrInvalid) {
		t.Errorf("volumes on a replicated service: %v", err)
	}
	// Nor can a new service take a replica's workload name.
	if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "web-r2", Image: "nginx"}, ServiceOptions{}, t0); !errors.Is(err, ErrConflict) {
		t.Errorf("a service named like a replica: %v", err)
	}
	// Nor a replica a service's.
	put(t, s, "shop", workload.Spec{Name: "api-r2", Image: "nginx"}, "")
	put(t, s, "shop", workload.Spec{Name: "api", Image: "nginx"}, "")
	if _, _, err := s.ScaleService(ctx, "shop", "", "api", 2, t0); !errors.Is(err, ErrConflict) {
		t.Errorf("a replica named like a service: %v", err)
	}
}

func TestPublishedPortsOneReplicaPerNode(t *testing.T) {
	s := replicaSetup(t, 2)
	put(t, s, "shop", workload.Spec{Name: "dns", Image: "coredns", Ports: []workload.Port{{ContainerPort: 53, HostPort: 5353, Protocol: "udp"}}}, "")
	svc, _ := scale(t, s, "dns", 3)
	nodes := placementNodes(svc)
	if nodes[0] == "" || nodes[1] == "" || nodes[0] == nodes[1] || nodes[2] != "" {
		t.Errorf("replicas on %v, want two nodes and one waiting", nodes)
	}
}

func TestSpreadReplicas(t *testing.T) {
	s := replicaSetup(t, 3)
	svc, _ := scale(t, s, "web", 2)
	if got := placementNodes(svc); !slices.Equal(got, []string{"n1", "n2"}) {
		t.Fatalf("replicas on %v", got)
	}

	// n1 went offline: its replica moves to the node with none.
	_, moves, err := s.SpreadReplicas(ctx, []string{"n1"})
	if err != nil {
		t.Fatal(err)
	}
	svc, _ = s.GetService(ctx, "shop", "", "web")
	if got := placementNodes(svc); !slices.Equal(got, []string{"n3", "n2"}) {
		t.Errorf("after n1 went: %v", got)
	}
	if len(moves) != 1 || moves[0].Replica != 1 || moves[0].From != "n1" || moves[0].To != "n3" {
		t.Errorf("moves %+v", moves)
	}
	// Nothing to do now, n1 back or not.
	for _, avoid := range [][]string{{"n1"}, nil} {
		change, moves, err := s.SpreadReplicas(ctx, avoid)
		if err != nil || len(change.Nodes) != 0 || len(moves) != 0 {
			t.Errorf("avoid %v: moved %+v, told %v, %v", avoid, moves, change.Nodes, err)
		}
	}

	// Two offline: both replicas share n1, then spread back out.
	if _, _, err := s.SpreadReplicas(ctx, []string{"n2", "n3"}); err != nil {
		t.Fatal(err)
	}
	svc, _ = s.GetService(ctx, "shop", "", "web")
	if got := placementNodes(svc); !slices.Equal(got, []string{"n1", "n1"}) {
		t.Errorf("with n2 and n3 gone: %v", got)
	}
	if _, _, err := s.SpreadReplicas(ctx, nil); err != nil {
		t.Fatal(err)
	}
	svc, _ = s.GetService(ctx, "shop", "", "web")
	if got := placementNodes(svc); got[0] == got[1] {
		t.Errorf("not spread back out: %v", got)
	}
}

func TestRemovedNodeReplacesReplica(t *testing.T) {
	s := replicaSetup(t, 3)
	scale(t, s, "web", 2)
	if _, err := s.DeleteNode(ctx, "n2", NodeRemoval{}); err != nil {
		t.Fatal(err)
	}
	svc, _ := s.GetService(ctx, "shop", "", "web")
	if got := placementNodes(svc); !slices.Equal(got, []string{"n1", "n3"}) {
		t.Errorf("after removing n2: %v", got)
	}
	// Deleting the service tells every replica's node.
	g1, g3 := generation(t, s, "n1"), generation(t, s, "n3")
	if _, err := s.DeleteService(ctx, "shop", "", "web"); err != nil {
		t.Fatal(err)
	}
	if generation(t, s, "n1") == g1 || generation(t, s, "n3") == g3 {
		t.Error("a replica's node was not told of the delete")
	}
	_, services, err := s.NodeServices(ctx, "n3")
	if err != nil || len(services) != 0 {
		t.Errorf("n3 still runs %v, %v", services, err)
	}
}

func TestReplicaPeersAndMesh(t *testing.T) {
	s := replicaSetup(t, 2)
	scale(t, s, "web", 2)
	peers, err := s.ReplicaPeers(ctx, []string{"n1"})
	if err != nil || !slices.Equal(peers, []string{"n1", "n2"}) {
		t.Errorf("peers %v, %v", peers, err)
	}
	nb, err := s.MeshNeighbours(ctx, "n2")
	if err != nil || !slices.Equal(nb, []string{"n1"}) {
		t.Errorf("neighbours of n2 %v, %v", nb, err)
	}
}

// Two changes that tell the same servers wait for each other in one order, or
// each would wait for the other.
func TestBumpNodesLocksInOrder(t *testing.T) {
	s := openStore(t)
	// In the table b is before a.
	enroll(t, s, "node-b", t0)
	enroll(t, s, "node-a", t0)
	first, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(ctx) }()
	if err := bumpNodes(ctx, first, []string{"node-b"}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return bumpNodes(ctx, tx, []string{"node-b", "node-a"}) })
	}()
	// The second has node-a while it waits for node-b.
	for i := 0; ; i++ {
		var free int
		if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM (SELECT 1 FROM nodes WHERE id = 'node-a' FOR UPDATE SKIP LOCKED) n").Scan(&free); err != nil {
			t.Fatal(err)
		}
		if free == 0 {
			break
		}
		if i > 200 {
			t.Fatal("it waits for node-b without node-a")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var a, b int
	if err := s.pool.QueryRow(ctx, `SELECT (SELECT generation FROM nodes WHERE id = 'node-a'), (SELECT generation FROM nodes WHERE id = 'node-b')`).Scan(&a, &b); err != nil || b != a+1 {
		t.Errorf("generations %d and %d, %v", a, b, err)
	}
}

func TestPoolSize(t *testing.T) {
	s := openStore(t)
	if n := s.pool.Config().MaxConns; n < minConns {
		t.Errorf("%d connections", n)
	}
	url := s.pool.Config().ConnString()
	sep := "?"
	if strings.Contains(url, "?") {
		sep = "&"
	}
	own, err := Open(ctx, url+sep+"pool_max_conns=3")
	if err != nil {
		t.Fatal(err)
	}
	defer own.Close()
	if n := own.pool.Config().MaxConns; n != 3 {
		t.Errorf("a size of one's own became %d", n)
	}
}
