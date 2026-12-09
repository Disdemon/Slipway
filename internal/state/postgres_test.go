package state

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Disdemon/Slipway/internal/jointoken"
	"github.com/Disdemon/Slipway/internal/pgtest"
	"github.com/Disdemon/Slipway/internal/workload"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

var (
	ctx = context.Background()
	t0  = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
)

// openStore returns a store on a fresh, migrated database.
func openStore(t *testing.T) *PostgresStore {
	t.Helper()
	s, err := Open(ctx, pgtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	m, err := NewMigrator(s.Pool())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatal(err)
	}
	return s
}

func addToken(t *testing.T, s *PostgresStore, id, secret string, uses int) {
	t.Helper()
	err := s.AddJoinToken(ctx, JoinToken{
		ID:         id,
		SecretHash: jointoken.HashSecret(secret),
		CreatedAt:  t0,
		ExpiresAt:  t0.Add(time.Hour),
		UsesLeft:   uses,
	})
	if err != nil {
		t.Fatal(err)
	}
}

// enroll adds a node through a fresh single-use token.
func enroll(t *testing.T, s *PostgresStore, id string, at time.Time) Change {
	t.Helper()
	addToken(t, s, "tok-"+id, "secret", 1)
	change, err := s.EnrollNode(ctx, "tok-"+id, "secret", t0, Node{ID: id, EnrolledAt: at})
	if err != nil {
		t.Fatalf("enroll %s: %v", id, err)
	}
	return change
}

func put(t *testing.T, s *PostgresStore, project string, spec workload.Spec, pinned string) (Service, Change) {
	t.Helper()
	svc, change, err := s.PutService(ctx, project, spec, pinned, t0)
	if err != nil {
		t.Fatalf("put %s/%s: %v", project, spec.Name, err)
	}
	return svc, change
}

func generation(t *testing.T, s *PostgresStore, id string) uint64 {
	t.Helper()
	n, err := s.GetNode(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return n.Generation
}

// ---- Migrations ----

func TestMigrationsRoundTrip(t *testing.T) {
	s, err := Open(ctx, pgtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m, err := NewMigrator(s.Pool())
	if err != nil {
		t.Fatal(err)
	}
	all, _ := Migrations()

	for round := 0; round < 2; round++ {
		ran, err := m.Up(ctx)
		if err != nil || len(ran) != len(all) {
			t.Fatalf("round %d up: ran %d of %d, %v", round, len(ran), len(all), err)
		}
		if ran, err := m.Up(ctx); err != nil || len(ran) != 0 {
			t.Fatalf("second up ran %d, %v", len(ran), err)
		}
		status, err := m.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, st := range status {
			if !st.Applied {
				t.Fatalf("migration %d not applied", st.Version)
			}
		}
		if ran, err := m.Down(ctx, len(all)); err != nil || len(ran) != len(all) {
			t.Fatalf("round %d down: ran %d of %d, %v", round, len(ran), len(all), err)
		}
		var tables int
		if err := s.Pool().QueryRow(ctx,
			"SELECT count(*) FROM pg_tables WHERE schemaname = 'public' AND tablename <> 'schema_migrations'").Scan(&tables); err != nil {
			t.Fatal(err)
		}
		if tables != 0 {
			t.Fatalf("%d tables left after rolling everything back", tables)
		}
	}
}

func TestMigratorRefusesNewerSchema(t *testing.T) {
	s := openStore(t)
	if _, err := s.Pool().Exec(ctx, "INSERT INTO schema_migrations (version, name) VALUES (9999, 'from_the_future')"); err != nil {
		t.Fatal(err)
	}
	m, _ := NewMigrator(s.Pool())
	if _, err := m.Up(ctx); !errors.Is(err, ErrSchemaTooNew) {
		t.Fatalf("err = %v, want ErrSchemaTooNew", err)
	}
}

// ---- Tokens and nodes ----

func TestEnrollConsumesUses(t *testing.T) {
	s := openStore(t)
	addToken(t, s, "tok", "secret", 2)
	for _, id := range []string{"n1", "n2"} {
		if _, err := s.EnrollNode(ctx, "tok", "secret", t0, Node{ID: id, EnrolledAt: t0}); err != nil {
			t.Fatalf("enroll %s: %v", id, err)
		}
	}
	if _, err := s.EnrollNode(ctx, "tok", "secret", t0, Node{ID: "n3", EnrolledAt: t0}); !errors.Is(err, ErrTokenRejected) {
		t.Fatalf("third use: err = %v", err)
	}
	if _, err := s.GetNode(ctx, "n3"); !errors.Is(err, ErrNotFound) {
		t.Fatal("a rejected enrollment created a node")
	}
}

func TestEnrollRejects(t *testing.T) {
	s := openStore(t)
	addToken(t, s, "tok", "secret", 5)
	for name, c := range map[string]struct {
		id, secret string
		at         time.Time
	}{
		"unknown token": {"nope", "secret", t0},
		"wrong secret":  {"tok", "guess", t0},
		"expired":       {"tok", "secret", t0.Add(time.Hour)},
	} {
		if _, err := s.EnrollNode(ctx, c.id, c.secret, c.at, Node{ID: "n-" + name, EnrolledAt: t0}); !errors.Is(err, ErrTokenRejected) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestSingleUseTokenUnderRace(t *testing.T) {
	s := openStore(t)
	addToken(t, s, "tok", "secret", 1)
	var wg sync.WaitGroup
	results := make(chan error, 8)
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.EnrollNode(ctx, "tok", "secret", t0, Node{ID: "n" + string(rune('a'+i)), EnrolledAt: t0})
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	ok := 0
	for err := range results {
		if err == nil {
			ok++
		} else if !errors.Is(err, ErrTokenRejected) {
			t.Errorf("unexpected error: %v", err)
		}
	}
	if ok != 1 {
		t.Fatalf("%d enrollments succeeded with a single-use token", ok)
	}
}

func TestNodeInfoAndList(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "b", t0.Add(time.Minute))
	enroll(t, s, "a", t0)
	if err := s.UpdateNodeInfo(ctx, "a", NodeInfo{Hostname: "web-a", OS: "linux", Arch: "arm64", AgentVersion: "1.0"}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateNodeInfo(ctx, "zz", NodeInfo{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown node: %v", err)
	}
	nodes, err := s.ListNodes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 2 || nodes[0].ID != "a" || nodes[0].Arch != "arm64" || nodes[1].ID != "b" {
		t.Fatalf("nodes = %+v", nodes)
	}
	if gen, err := s.BumpGeneration(ctx, "a"); err != nil || gen != 2 {
		t.Fatalf("bump = %d, %v", gen, err)
	}
}

// ---- Projects ----

func TestProjects(t *testing.T) {
	s := openStore(t)
	projects, err := s.ListProjects(ctx)
	if err != nil || len(projects) != 1 || projects[0].Name != "default" {
		t.Fatalf("initial projects = %+v, %v", projects, err)
	}
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateProject(ctx, "shop", t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate: err = %v", err)
	}
	if _, err := s.CreateProject(ctx, "Not Valid", t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad name: err = %v", err)
	}

	put(t, s, "shop", workload.Spec{Name: "web", Image: "nginx"}, "")
	if err := s.DeleteProject(ctx, "shop"); !errors.Is(err, ErrConflict) {
		t.Fatalf("delete with services: err = %v", err)
	}
	if _, err := s.DeleteService(ctx, "shop", "web"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteProject(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteProject(ctx, "shop"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: err = %v", err)
	}
}

// ---- Services and placement ----

func TestServiceWaitsForFirstNode(t *testing.T) {
	s := openStore(t)
	svc, change := put(t, s, "default", workload.Spec{Name: "web", Image: "nginx"}, "")
	if svc.NodeID != "" || len(change.Nodes) != 0 {
		t.Fatalf("placed without nodes: %+v %+v", svc, change)
	}

	change = enroll(t, s, "n1", t0)
	if !slices.Equal(change.Nodes, []string{"n1"}) {
		t.Fatalf("enroll change = %+v", change)
	}
	if gen := generation(t, s, "n1"); gen != 2 {
		t.Fatalf("generation = %d, want 2 after placing the waiting service", gen)
	}
	_, workloads, err := s.NodeWorkloads(ctx, "n1")
	if err != nil || len(workloads) != 1 || workloads[0].Name != "default-web" {
		t.Fatalf("workloads = %+v, %v", workloads, err)
	}
}

func TestPlacementSpreadsAndAvoidsPortClashes(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	enroll(t, s, "n2", t0.Add(time.Minute))

	a, _ := put(t, s, "default", workload.Spec{Name: "a", Image: "x", Ports: []workload.Port{{HostPort: 80, ContainerPort: 80}}}, "")
	b, _ := put(t, s, "default", workload.Spec{Name: "b", Image: "x"}, "")
	if a.NodeID != "n1" || b.NodeID != "n2" {
		t.Fatalf("a on %s, b on %s; want least-loaded spreading n1, n2", a.NodeID, b.NodeID)
	}
	// n1 and n2 now have one service each. c wants port 80, taken on n1.
	c, _ := put(t, s, "default", workload.Spec{Name: "c", Image: "x", Ports: []workload.Port{{HostPort: 80, ContainerPort: 8080}}}, "")
	if c.NodeID != "n2" {
		t.Fatalf("c on %s, want n2 (port 80 is taken on n1)", c.NodeID)
	}
	// Port 80 is now taken everywhere.
	_, _, err := s.PutService(ctx, "default", workload.Spec{Name: "d", Image: "x", Ports: []workload.Port{{HostPort: 80, ContainerPort: 80}}}, "", t0)
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("d: err = %v, want no server can run it", err)
	}
}

func TestUpdatesStayOnTheirNodeAndBumpIt(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	web, _ := put(t, s, "default", workload.Spec{Name: "web", Image: "nginx:1.26"}, "")
	enroll(t, s, "n2", t0.Add(time.Minute)) // emptier, but web must not move
	before := generation(t, s, "n1")

	web2, change := put(t, s, "default", workload.Spec{Name: "web", Image: "nginx:1.27"}, "")
	if web2.NodeID != web.NodeID || web2.ID != web.ID {
		t.Fatalf("update moved or recreated the service: %+v -> %+v", web, web2)
	}
	if !slices.Equal(change.Nodes, []string{"n1"}) || generation(t, s, "n1") != before+1 {
		t.Fatalf("change = %+v, generation %d -> %d", change, before, generation(t, s, "n1"))
	}

	// Putting the same spec again changes nothing.
	_, change = put(t, s, "default", workload.Spec{Name: "web", Image: "nginx:1.27"}, "")
	if len(change.Nodes) != 0 || generation(t, s, "n1") != before+1 {
		t.Fatalf("no-op put changed %+v", change)
	}
}

func TestPinning(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	enroll(t, s, "n2", t0.Add(time.Minute))
	web, _ := put(t, s, "default", workload.Spec{Name: "web", Image: "nginx"}, "")
	if web.NodeID != "n1" {
		t.Fatalf("web on %s", web.NodeID)
	}
	// Pinning to n2 moves it and tells both nodes.
	web, change := put(t, s, "default", workload.Spec{Name: "web", Image: "nginx"}, "n2")
	if web.NodeID != "n2" || !slices.Equal(change.Nodes, []string{"n1", "n2"}) {
		t.Fatalf("after pin: %+v, change %+v", web, change)
	}
	if _, _, err := s.PutService(ctx, "default", workload.Spec{Name: "api", Image: "x"}, "n9", t0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("pin to missing node: err = %v", err)
	}
}

func TestNodeRemoval(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	enroll(t, s, "n2", t0.Add(time.Minute))
	vol := []workload.Volume{{Name: "data", Path: "/data"}}
	put(t, s, "default", workload.Spec{Name: "stateless", Image: "x"}, "n1")
	put(t, s, "default", workload.Spec{Name: "stateless2", Image: "x"}, "")
	put(t, s, "default", workload.Spec{Name: "db", Image: "postgres", Volumes: vol}, "")
	// Unpin stateless so it may move.
	put(t, s, "default", workload.Spec{Name: "stateless", Image: "x"}, "")

	services, _ := s.ListServices(ctx, "")
	onN1 := 0
	for _, svc := range services {
		if svc.NodeID == "n1" {
			onN1++
		}
	}
	if onN1 == 0 {
		t.Fatal("test setup: nothing on n1")
	}

	change, err := s.DeleteNode(ctx, "n1")
	if err != nil {
		t.Fatal(err)
	}
	services, _ = s.ListServices(ctx, "")
	for _, svc := range services {
		switch {
		case len(svc.Spec.Volumes) > 0 && svc.WasPlaced && svc.NodeID != "n2":
			if svc.NodeID != "" {
				t.Errorf("%s with volumes moved to %s", svc.Name, svc.NodeID)
			}
		case svc.NodeID != "n2":
			t.Errorf("%s left unplaced on %q, want moved to n2", svc.Name, svc.NodeID)
		}
	}
	if !slices.Equal(change.Nodes, []string{"n2"}) {
		t.Fatalf("change = %+v", change)
	}
	if _, err := s.DeleteNode(ctx, "n1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
}

func TestStatefulServiceWaitsUntilPinned(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	db, _ := put(t, s, "default", workload.Spec{Name: "db", Image: "postgres", Volumes: []workload.Volume{{Name: "data", Path: "/data"}}}, "")
	if db.NodeID != "n1" {
		t.Fatal("db not placed")
	}
	if _, err := s.DeleteNode(ctx, "n1"); err != nil {
		t.Fatal(err)
	}
	enroll(t, s, "n2", t0)
	services, _ := s.ListServices(ctx, "default")
	if services[0].NodeID != "" {
		t.Fatalf("db moved to %s on its own; its data is on the removed node", services[0].NodeID)
	}
	db, _ = put(t, s, "default", db.Spec, "n2")
	if db.NodeID != "n2" {
		t.Fatalf("pinning did not move db: %+v", db)
	}
}

func TestWorkloadNamesAreScopedToTheProject(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	spec := workload.Spec{Name: "web", Image: "nginx", Volumes: []workload.Volume{{Name: "data", Path: "/data"}}}
	put(t, s, "default", spec, "")
	put(t, s, "shop", spec, "")
	_, workloads, err := s.NodeWorkloads(ctx, "n1")
	if err != nil {
		t.Fatal(err)
	}
	var names, volumes []string
	for _, w := range workloads {
		names = append(names, w.Name)
		volumes = append(volumes, w.Volumes[0].Name)
	}
	if !slices.Equal(names, []string{"default-web", "shop-web"}) || !slices.Equal(volumes, []string{"default-data", "shop-data"}) {
		t.Fatalf("names %q, volumes %q", names, volumes)
	}
}

func TestServiceValidationAndDeletion(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	for name, spec := range map[string]workload.Spec{
		"bad name":     {Name: "Web", Image: "x"},
		"long name":    {Name: "a-service-name-that-is-far-too-long-x", Image: "x"},
		"bad spec":     {Name: "web", Image: ""},
		"bad volume":   {Name: "web", Image: "x", Volumes: []workload.Volume{{Name: "d", Path: "rel"}}},
		"port clashes": {Name: "web", Image: "x", Ports: []workload.Port{{HostPort: 80, ContainerPort: 80}, {HostPort: 80, ContainerPort: 81}}},
	} {
		if _, _, err := s.PutService(ctx, "default", spec, "", t0); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	if _, _, err := s.PutService(ctx, "nope", workload.Spec{Name: "web", Image: "x"}, "", t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown project: err = %v", err)
	}

	put(t, s, "default", workload.Spec{Name: "web", Image: "x"}, "")
	before := generation(t, s, "n1")
	change, err := s.DeleteService(ctx, "default", "web")
	if err != nil || !slices.Equal(change.Nodes, []string{"n1"}) || generation(t, s, "n1") != before+1 {
		t.Fatalf("delete: %+v, %v", change, err)
	}
	if _, err := s.DeleteService(ctx, "default", "web"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
	if _, err := s.ListServices(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("list unknown project: %v", err)
	}
}
