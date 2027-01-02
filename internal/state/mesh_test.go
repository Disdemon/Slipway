package state

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/Disdemon/DokForge/internal/workload"
)

func TestMesh(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "node-a", t0)
	enroll(t, s, "node-b", t0.Add(1))
	for _, p := range []string{"shop", "other"} {
		if _, err := s.CreateProject(ctx, p, t0); err != nil {
			t.Fatal(err)
		}
	}

	// No key yet: no block, no networks.
	view, _, err := s.NodeMesh(ctx, "node-a")
	if err != nil || view.Self.Index != -1 || len(view.Environments) != 0 {
		t.Fatalf("view %+v, %v", view, err)
	}

	genB := generation(t, s, "node-b")
	bumped, err := s.SetNodeMesh(ctx, "node-a", "key-a", "", 4)
	if err != nil || len(bumped) != 2 || generation(t, s, "node-b") != genB+1 {
		t.Fatalf("bumped %v, %v", bumped, err)
	}
	if bumped, err := s.SetNodeMesh(ctx, "node-a", "key-a", "", 4); err != nil || len(bumped) != 0 {
		t.Fatalf("unchanged key bumped %v, %v", bumped, err)
	}
	if _, err := s.SetNodeMesh(ctx, "node-b", "key-b", "203.0.113.2:51820", 4); err != nil {
		t.Fatal(err)
	}

	put(t, s, "shop", workload.Spec{Name: "web", Image: "nginx:1.27"}, "node-a")
	put(t, s, "shop", workload.Spec{Name: "db", Image: "postgres:17"}, "node-b")
	put(t, s, "other", workload.Spec{Name: "api", Image: "nginx:1.27"}, "node-a")

	view, _, err = s.NodeMesh(ctx, "node-a")
	if err != nil {
		t.Fatal(err)
	}
	if view.Self.Index != 0 || len(view.Nodes) != 1 || view.Nodes[0].ID != "node-b" || view.Nodes[0].Index != 1 ||
		view.Nodes[0].Endpoint != "203.0.113.2:51820" {
		t.Fatalf("self %+v, nodes %+v", view.Self, view.Nodes)
	}
	if len(view.Environments) != 2 || view.Environments[0].Slot != 1 || view.Environments[1].Slot != 2 {
		t.Fatalf("environments %+v", view.Environments)
	}
	shop := view.Environments[slices.IndexFunc(view.Environments, func(e MeshEnvironment) bool { return e.Project == "shop" })]
	// node-b has no network for shop until its own view is made.
	if len(shop.Peers) != 0 || len(shop.Remote) != 1 || shop.Remote[0].Name != "db" || shop.Remote[0].Workload != "shop-db" {
		t.Fatalf("shop %+v", shop)
	}

	genA := generation(t, s, "node-a")
	viewB, bumped, err := s.NodeMesh(ctx, "node-b")
	if err != nil || len(viewB.Environments) != 1 || viewB.Environments[0].Slot != 1 {
		t.Fatalf("node-b %+v, %v", viewB, err)
	}
	if !slices.Equal(bumped, []string{"node-a"}) || generation(t, s, "node-a") != genA+1 {
		t.Fatalf("node-b's new network should bump node-a: %v", bumped)
	}
	if p := viewB.Environments[0].Peers; len(p) != 1 || p[0].NodeID != "node-a" || p[0].Index != 0 {
		t.Fatalf("node-b peers %+v", p)
	}
	if n, err := s.MeshNeighbours(ctx, "node-b"); err != nil || !slices.Equal(n, []string{"node-a"}) {
		t.Fatalf("neighbours %v, %v", n, err)
	}

	// The service leaves node-b: its network is freed and node-a told.
	if _, err := s.DeleteService(ctx, "shop", "", "db"); err != nil {
		t.Fatal(err)
	}
	viewB, bumped, err = s.NodeMesh(ctx, "node-b")
	if err != nil || len(viewB.Environments) != 0 || !slices.Equal(bumped, []string{"node-a"}) {
		t.Fatalf("after delete %+v, bumped %v, %v", viewB, bumped, err)
	}
}

func TestPrivateHostIsTheMeshName(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "node-a", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	svc, _ := put(t, s, "shop", workload.Spec{Name: "db", Image: "postgres:17"}, "")
	if got := svc.Resolved[VarPrivateHost]; got != "db.shop.internal" {
		t.Fatalf("private host %q", got)
	}
	if got := (Service{Name: "db", Project: "shop", Environment: "staging"}).PrivateHost(); got != "db.staging.shop.internal" {
		t.Fatalf("staging private host %q", got)
	}

	// A service resolved under the old name is deployed again with the new.
	// (Stored as plain JSON, as before secrets were sealed: that is read
	// too.)
	old := maps.Clone(svc.Resolved)
	old[VarPrivateHost] = "shop-db"
	raw, _ := json.Marshal(old)
	if _, err := s.pool.Exec(ctx, `UPDATE services SET resolved_env = $1`, raw); err != nil {
		t.Fatal(err)
	}
	change, err := s.RefreshResolved(ctx, "mesh names", t0)
	if err != nil || !slices.Equal(change.Nodes, []string{"node-a"}) {
		t.Fatalf("refresh %+v, %v", change, err)
	}
	if change, err := s.RefreshResolved(ctx, "mesh names", t0); err != nil || len(change.Nodes) != 0 {
		t.Fatalf("second refresh %+v, %v", change, err)
	}
}
