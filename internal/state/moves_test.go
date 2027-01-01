package state

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/Slipway/internal/workload"
)

// moveSetup has web, with a volume and a domain, deployed on n1.
func moveSetup(t *testing.T) (*PostgresStore, Service) {
	t.Helper()
	s := replicaSetup(t, 3)
	svc, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "files", Image: "nginx",
		Volumes: []workload.Volume{{Name: "data", Path: "/data"}}}, ServiceOptions{PinnedNode: "n1", Domains: []Domain{{Host: "files.example.com", Port: 80}}}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishDeploy(ctx, svc.ID, svc.Deploy.Number, DeploySucceeded, "", t0); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"n1", "n2", "n3"} {
		if _, err := s.SetNodeMesh(ctx, n, "key-"+n, n+".example.com:51820", 64); err != nil {
			t.Fatal(err)
		}
	}
	return s, reload(t, s, "files")
}

func reload(t *testing.T, s *PostgresStore, name string) Service {
	t.Helper()
	svc, err := s.GetService(ctx, "shop", "", name)
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func startMove(t *testing.T, s *PostgresStore, name, to string) Service {
	t.Helper()
	svc, change, err := s.StartMove(ctx, "shop", "", name, to, false, t0)
	if err != nil {
		t.Fatalf("move %s to %s: %v", name, to, err)
	}
	if m := svc.ActiveMove(); m == nil || m.Status != MovePreparing || !slices.Contains(change.Nodes, to) || !slices.Contains(change.Nodes, m.FromNode) {
		t.Fatalf("move %+v, change %v", m, change)
	}
	return svc
}

// step takes one step of a move, which must be possible.
func moveStep(t *testing.T, svc Service, change Change, ok bool, err error) Service {
	t.Helper()
	if err != nil || !ok || len(change.Nodes) != 2 {
		t.Fatalf("ok %v, change %v, err %v", ok, change, err)
	}
	return svc
}

func finishMove(t *testing.T, s *PostgresStore, name, to string) Service {
	t.Helper()
	svc := startMove(t, s, name, to)
	n := svc.ActiveMove().Number
	a, b, c, err := s.BeginMoveCopy(ctx, svc.ID, n, t0)
	moveStep(t, a, b, c, err)
	a, b, c, err = s.MoveCopied(ctx, svc.ID, n, 2048, 3, t0.Add(time.Minute))
	moveStep(t, a, b, c, err)
	a, b, c, err = s.MoveArrived(ctx, svc.ID, n, t0.Add(2*time.Minute))
	return moveStep(t, a, b, c, err)
}

func TestMove(t *testing.T) {
	s, svc := moveSetup(t)
	svc = startMove(t, s, "files", "n2")
	if svc.OfflineForMove() || svc.NodeID != "n1" {
		t.Fatalf("offline while preparing, or on %s", svc.NodeID)
	}
	n := svc.ActiveMove().Number
	if _, _, ok, err := s.MoveArrived(ctx, svc.ID, n, t0); ok || err != nil {
		t.Fatalf("skipped a step: %v %v", ok, err)
	}
	a, b, c, err := s.BeginMoveCopy(ctx, svc.ID, n, t0)
	if svc = moveStep(t, a, b, c, err); !svc.OfflineForMove() || svc.NodeID != "n1" {
		t.Fatalf("copying: %+v on %s", svc.Moves, svc.NodeID)
	}
	if changed, err := s.SetMoveProgress(ctx, svc.ID, n, 1024, 2048); !changed || err != nil {
		t.Fatalf("progress: %v %v", changed, err)
	}
	if changed, err := s.SetMoveProgress(ctx, svc.ID, n, 1024, 2048); changed || err != nil {
		t.Fatalf("same progress: %v %v", changed, err)
	}
	a, b, c, err = s.MoveCopied(ctx, svc.ID, n, 2048, 3, t0.Add(time.Minute))
	if svc = moveStep(t, a, b, c, err); svc.NodeID != "n2" || svc.PinnedNode != "n2" {
		t.Fatalf("on %s, pinned to %s", svc.NodeID, svc.PinnedNode)
	}
	a, b, c, err = s.MoveArrived(ctx, svc.ID, n, t0.Add(2*time.Minute))
	svc = moveStep(t, a, b, c, err)
	m := svc.Moves[0]
	if m.Status != MoveSucceeded || m.Cleanup != CopyKept || !m.Forwarding || m.Bytes != 2048 || m.Files != 3 || svc.ActiveMove() != nil {
		t.Fatalf("move %+v", m)
	}
	if got := svc.Forwarders(); !slices.Equal(got, []string{"n1"}) {
		t.Fatalf("forwarders %v", got)
	}

	// n1 hears of changes to it, and stays in the environment's network.
	if peers, err := s.ReplicaPeers(ctx, []string{"n2"}); err != nil || !slices.Contains(peers, "n1") {
		t.Fatalf("peers %v, %v", peers, err)
	}
	if near, err := s.MeshNeighbours(ctx, "n2"); err != nil || !slices.Contains(near, "n1") {
		t.Fatalf("neighbours %v, %v", near, err)
	}
	events, err := s.Timeline(ctx, TimelineFilter{Project: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(events, func(e TimelineEvent) bool { return e.Kind == EventMove && strings.HasPrefix(e.Title, "Moved from") }) {
		t.Fatalf("timeline %+v", events)
	}

	svc, change, err := s.CleanUpMoves(ctx, "shop", "", "files", false, t0)
	if err != nil || !slices.Contains(change.Nodes, "n1") || len(svc.Forwarders()) != 0 || svc.Moves[0].Cleanup != CopyDeleting {
		t.Fatalf("clean up: %+v, %v, %v", svc.Moves, change, err)
	}
	if _, _, err := s.StartMove(ctx, "shop", "", "files", "n1", false, t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("moved onto a copy being deleted: %v", err)
	}
	if _, err := s.MoveCleaned(ctx, svc.ID, 1, "in use"); err != nil {
		t.Fatal(err)
	}
	if m := reload(t, s, "files").Moves[0]; m.Cleanup != CopyKept || m.CleanupError != "in use" || m.Status != MoveSucceeded {
		t.Fatalf("after a failed clean-up: %+v", m)
	}
	if _, _, err := s.CleanUpMoves(ctx, "shop", "", "files", false, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MoveCleaned(ctx, svc.ID, 1, ""); err != nil {
		t.Fatal(err)
	}
	if m := reload(t, s, "files").Moves[0]; m.Cleanup != "" || m.CleanupError != "" {
		t.Fatalf("after clean-up: %+v", m)
	}
	if _, _, err := s.CleanUpMoves(ctx, "shop", "", "files", false, t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("cleaned up twice: %v", err)
	}
}

func TestMoveFailsBack(t *testing.T) {
	for _, at := range []MoveStatus{MovePreparing, MoveCopying, MoveStarting} {
		t.Run(string(at), func(t *testing.T) {
			s, svc := moveSetup(t)
			svc = startMove(t, s, "files", "n2")
			if at != MovePreparing {
				a, b, c, err := s.BeginMoveCopy(ctx, svc.ID, 1, t0)
				moveStep(t, a, b, c, err)
			}
			if at == MoveStarting {
				a, b, c, err := s.MoveCopied(ctx, svc.ID, 1, 1, 1, t0)
				moveStep(t, a, b, c, err)
			}
			a, b, c, err := s.FailMove(ctx, svc.ID, 1, "no luck", t0)
			svc = moveStep(t, a, b, c, err)
			if at == MoveStarting {
				// It may run on n2 still: it does not start on n1 before n2
				// says that it does not.
				if m := svc.ActiveMove(); m == nil || m.Status != MoveReturning || !svc.OfflineForMove() || svc.NodeID != "n1" || m.Forwarding {
					t.Fatalf("on %s, move %+v", svc.NodeID, svc.Moves[0])
				}
				if _, err := s.DeleteNode(ctx, "n2", NodeRemoval{}); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "--cancel --force") {
					t.Fatalf("removed the server it may run on: %v", err)
				}
				a, b, c, err = s.MoveReturned(ctx, svc.ID, 1, t0)
				svc = moveStep(t, a, b, c, err)
			}
			m := svc.Moves[0]
			if svc.NodeID != "n1" || svc.PinnedNode != "n1" || m.Status != MoveFailed || m.Message != "no luck" || m.Forwarding || svc.OfflineForMove() {
				t.Fatalf("on %s, pinned %s, move %+v", svc.NodeID, svc.PinnedNode, m)
			}
			// What it may have written on n2 is kept.
			if want := map[MoveStatus]string{MovePreparing: "", MoveCopying: CopyDeleting, MoveStarting: CopyKept}[at]; m.Cleanup != want || m.LeftOn() != "n2" {
				t.Fatalf("clean-up %q on %s, want %q", m.Cleanup, m.LeftOn(), want)
			}
			if _, _, ok, err := s.FailMove(ctx, svc.ID, 1, "again", t0); ok || err != nil {
				t.Fatalf("failed twice: %v %v", ok, err)
			}
		})
	}
}

// Moving back replaces the copy the first move left, and only once the new
// one is complete.
func TestMoveBack(t *testing.T) {
	s, _ := moveSetup(t)
	finishMove(t, s, "files", "n2")
	svc := startMove(t, s, "files", "n1")
	if got := svc.ReplacedVolumes(); !slices.Equal(got, []string{"shop-data"}) {
		t.Fatalf("replaces %v", got)
	}
	a, b, c, err := s.BeginMoveCopy(ctx, svc.ID, 2, t0)
	moveStep(t, a, b, c, err)
	a, b, c, err = s.FailMove(ctx, svc.ID, 2, "broke", t0)
	if svc = moveStep(t, a, b, c, err); svc.NodeID != "n2" || svc.Moves[0].Cleanup != CopyKept {
		t.Fatalf("on %s, moves %+v", svc.NodeID, svc.Moves)
	}
	if _, err := s.MoveCleaned(ctx, svc.ID, 2, ""); err != nil {
		t.Fatal(err)
	}
	svc = finishMove(t, s, "files", "n1")
	if got := svc.Forwarders(); svc.NodeID != "n1" || !slices.Equal(got, []string{"n2"}) {
		t.Fatalf("on %s, forwarders %v", svc.NodeID, got)
	}
	for _, m := range svc.Moves {
		if m.LeftOn() == "n1" && (m.Cleanup != "" || m.Forwarding) {
			t.Fatalf("something is still left on n1: %+v", m)
		}
	}
}

// The copy a move left is not deleted when the service lost its other files,
// or uses the copy again, or something else does.
func TestCleanUpSparesTheOnlyCopy(t *testing.T) {
	kept := func(t *testing.T, s *PostgresStore, force bool, want string) {
		t.Helper()
		if _, _, err := s.CleanUpMoves(ctx, "shop", "", "files", force, t0); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), want) {
			t.Fatalf("clean up: %v, want %q", err, want)
		}
	}
	place := func(t *testing.T, s *PostgresStore, node any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, "UPDATE services SET node_id = $1, pinned_node_id = $1 WHERE name = 'files'", node); err != nil {
			t.Fatal(err)
		}
	}
	// lose removes a server, and has the service start on another with empty
	// folders.
	lose := func(t *testing.T, s *PostgresStore, node, next string) Change {
		t.Helper()
		change, err := s.DeleteNode(ctx, node, NodeRemoval{Losing: []string{"shop/files"}})
		if err != nil {
			t.Fatal(err)
		}
		place(t, s, next)
		return change
	}
	move := func(t *testing.T, s *PostgresStore, to string, useCopy bool, want string) {
		t.Helper()
		_, _, err := s.StartMove(ctx, "shop", "", "files", to, useCopy, t0)
		if want == "" && err != nil || want != "" && (!errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), want)) {
			t.Fatalf("move to %s: %v, want %q", to, err, want)
		}
	}
	t.Run("not replaced, but started on", func(t *testing.T) {
		s, _ := moveSetup(t)
		svc := finishMove(t, s, "files", "n2")
		move(t, s, "n3", true, "has no copy")
		lose(t, s, "n2", "n3")
		move(t, s, "n1", false, "--use-copy")
		move(t, s, "n1", true, "")
		if got := reload(t, s, "files"); len(got.ReplacedVolumes()) != 0 || !got.ActiveMove().UseCopy {
			t.Fatalf("replaces %v, move %+v", got.ReplacedVolumes(), got.ActiveMove())
		}
		// Failing half way does not delete the copy it was to start on.
		a, b, c, err := s.BeginMoveCopy(ctx, svc.ID, 2, t0)
		moveStep(t, a, b, c, err)
		a, b, c, err = s.FailMove(ctx, svc.ID, 2, "no", t0)
		if got := moveStep(t, a, b, c, err); got.Moves[1].Cleanup != "" || !got.strayOn("n1") {
			t.Fatalf("moves %+v", got.Moves)
		}
		move(t, s, "n1", true, "")
		a, b, c, err = s.BeginMoveCopy(ctx, svc.ID, 3, t0)
		moveStep(t, a, b, c, err)
		a, b, c, err = s.MoveCopied(ctx, svc.ID, 3, 0, 0, t0)
		moveStep(t, a, b, c, err)
		a, b, c, err = s.MoveArrived(ctx, svc.ID, 3, t0)
		if got := moveStep(t, a, b, c, err); got.NodeID != "n1" || got.strayOn("n1") || !got.strayOn("n3") {
			t.Fatalf("on %s, moves %+v", got.NodeID, got.Moves)
		}
	})
	t.Run("after the service moved on", func(t *testing.T) {
		s, _ := moveSetup(t)
		finishMove(t, s, "files", "n2")
		lose(t, s, "n2", "n3")
		enroll(t, s, "n4", t0)
		if _, err := s.SetNodeMesh(ctx, "n4", "key-n4", "n4.example.com:51820", 64); err != nil {
			t.Fatal(err)
		}
		finishMove(t, s, "files", "n4")
		kept(t, s, false, "may be the only one")
	})
	t.Run("after it came back and was lost", func(t *testing.T) {
		s, svc := moveSetup(t)
		startMove(t, s, "files", "n2")
		a, b, c, err := s.BeginMoveCopy(ctx, svc.ID, 1, t0)
		moveStep(t, a, b, c, err)
		a, b, c, err = s.MoveCopied(ctx, svc.ID, 1, 1, 1, t0)
		moveStep(t, a, b, c, err)
		a, b, c, err = s.AbandonMove(ctx, svc.ID, 1, "off", t0)
		moveStep(t, a, b, c, err)
		// What it wrote there meanwhile is not replaced without a word.
		move(t, s, "n2", false, "may be the only one")
		lose(t, s, "n1", "n3")
		kept(t, s, false, "may be the only one")
	})
	t.Run("newer files after going back to older ones", func(t *testing.T) {
		s, svc := moveSetup(t)
		finishMove(t, s, "files", "n2")
		finishMove(t, s, "files", "n3")
		move(t, s, "n1", true, "")
		a, b, c, err := s.BeginMoveCopy(ctx, svc.ID, 3, t0)
		moveStep(t, a, b, c, err)
		a, b, c, err = s.MoveCopied(ctx, svc.ID, 3, 0, 0, t0)
		moveStep(t, a, b, c, err)
		a, b, c, err = s.MoveArrived(ctx, svc.ID, 3, t0)
		moveStep(t, a, b, c, err)
		if _, err := s.DeleteNode(ctx, "n3", NodeRemoval{Losing: []string{"shop/files"}}); err != nil {
			t.Fatal(err)
		}
		kept(t, s, false, "may be the only one")
		move(t, s, "n2", false, "--use-copy")
	})
	t.Run("a copy that broke off", func(t *testing.T) {
		s, svc := moveSetup(t)
		finishMove(t, s, "files", "n2")
		startMove(t, s, "files", "n1")
		a, b, c, err := s.BeginMoveCopy(ctx, svc.ID, 2, t0)
		moveStep(t, a, b, c, err)
		a, b, c, err = s.FailMove(ctx, svc.ID, 2, "broke off", t0)
		moveStep(t, a, b, c, err)
		// Neither while it is deleted, nor once that failed, does anything
		// count on what is there.
		move(t, s, "n1", true, "may not be whole")
		if _, err := s.MoveCleaned(ctx, svc.ID, 2, "docker timed out"); err != nil {
			t.Fatal(err)
		}
		move(t, s, "n1", true, "may not be whole")
		if _, err := s.DeleteNode(ctx, "n2", NodeRemoval{Losing: []string{"shop/files"}}); err != nil {
			t.Fatal(err)
		}
		kept(t, s, true, "may not be whole")
		// It cannot run on that copy, but what is in it may be all there is.
		place(t, s, "n3")
		kept(t, s, false, "may be the only one")
		move(t, s, "n1", false, "may not be whole")
		move(t, s, "n1", true, "may not be whole")
		if _, _, err := s.CleanUpMoves(ctx, "shop", "", "files", true, t0); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a forced clean-up that failed", func(t *testing.T) {
		s, _ := moveSetup(t)
		finishMove(t, s, "files", "n2")
		lose(t, s, "n2", "n3")
		svc, _, err := s.CleanUpMoves(ctx, "shop", "", "files", true, t0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.MoveCleaned(ctx, svc.ID, 1, "docker timed out"); err != nil {
			t.Fatal(err)
		}
		move(t, s, "n1", false, "--use-copy")
	})
	t.Run("a clean-up that still waits", func(t *testing.T) {
		s, _ := moveSetup(t)
		finishMove(t, s, "files", "n2")
		if _, _, err := s.CleanUpMoves(ctx, "shop", "", "files", false, t0); err != nil {
			t.Fatal(err)
		}
		change := lose(t, s, "n2", "n3")
		if m := reload(t, s, "files").Moves[0]; m.Cleanup != CopyKept || !m.Stray || !slices.Contains(change.Nodes, "n1") {
			t.Fatalf("move %+v, told %v", m, change.Nodes)
		}
	})
	t.Run("not on a server", func(t *testing.T) {
		s, _ := moveSetup(t)
		finishMove(t, s, "files", "n2")
		place(t, s, nil)
		kept(t, s, false, "not on a server")
		kept(t, s, true, "not on a server")
	})
	t.Run("on a third server, without its files", func(t *testing.T) {
		s, _ := moveSetup(t)
		finishMove(t, s, "files", "n2")
		lose(t, s, "n2", "n3")
		kept(t, s, false, "may be the only one")
		if _, _, err := s.CleanUpMoves(ctx, "shop", "", "files", true, t0); err != nil {
			t.Fatalf("with force: %v", err)
		}
	})
	t.Run("in use by the service again", func(t *testing.T) {
		s, _ := moveSetup(t)
		finishMove(t, s, "files", "n2")
		if _, _, err := s.CleanUpMoves(ctx, "shop", "", "files", false, t0); err != nil {
			t.Fatal(err)
		}
		place(t, s, "n1") // before n1 had deleted it
		if m := reload(t, s, "files").Moves[0]; m.Cleanup != "" || m.Forwarding {
			t.Fatalf("still to be deleted: %+v", m)
		}
		kept(t, s, true, "left nothing")
		// Nor does it come back once the service moves on.
		if svc := finishMove(t, s, "files", "n3"); slices.ContainsFunc(svc.Moves, func(m Move) bool { return m.Cleanup == CopyDeleting }) {
			t.Fatalf("moves %+v", svc.Moves)
		}
	})
	t.Run("in use by another service", func(t *testing.T) {
		s, _ := moveSetup(t)
		finishMove(t, s, "files", "n2")
		if _, _, err := s.PutService(ctx, "shop", "", workload.Spec{Name: "other", Image: "nginx",
			Volumes: []workload.Volume{{Name: "data", Path: "/data"}}}, ServiceOptions{}, t0); err != nil {
			t.Fatal(err)
		}
		// As services that were apart before they were kept together.
		if _, err := s.pool.Exec(ctx, "UPDATE services SET node_id = 'n1' WHERE name = 'other'"); err != nil {
			t.Fatal(err)
		}
		kept(t, s, true, "shop/other uses the volume")
	})
}

// A deploy or cron run that may still start a container holds up the copy.
func TestCopyWaitsForWhatMayWrite(t *testing.T) {
	s, svc := moveSetup(t)
	startMove(t, s, "files", "n2")
	set := func(sql string) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, sql, svc.ID); err != nil {
			t.Fatal(err)
		}
	}
	waits := func() {
		t.Helper()
		if _, change, ok, err := s.BeginMoveCopy(ctx, svc.ID, 1, t0); ok || err != nil || len(change.Nodes) != 0 {
			t.Fatalf("did not wait: %v, %v, %v", ok, change, err)
		}
		if m := reload(t, s, "files").ActiveMove(); m.Status != MovePreparing {
			t.Fatalf("move %+v", m)
		}
	}
	set("UPDATE deploys SET status = 'pending' WHERE service_id = $1")
	waits()
	set("UPDATE deploys SET status = 'succeeded' WHERE service_id = $1")
	a, b, c, err := s.BeginMoveCopy(ctx, svc.ID, 1, t0)
	moveStep(t, a, b, c, err)
}

func TestAbandonMove(t *testing.T) {
	s, svc := moveSetup(t)
	startMove(t, s, "files", "n2")
	if _, _, ok, err := s.AbandonMove(ctx, svc.ID, 1, "off", t0); ok || err != nil {
		t.Fatalf("abandoned before it started: %v %v", ok, err)
	}
	a, b, c, err := s.BeginMoveCopy(ctx, svc.ID, 1, t0)
	moveStep(t, a, b, c, err)
	a, b, c, err = s.MoveCopied(ctx, svc.ID, 1, 1, 1, t0)
	moveStep(t, a, b, c, err)
	a, b, c, err = s.AbandonMove(ctx, svc.ID, 1, "off", t0)
	svc = moveStep(t, a, b, c, err)
	if m := svc.Moves[0]; svc.NodeID != "n1" || m.Status != MoveFailed || m.Message != "off" || m.Cleanup != CopyKept || m.Forwarding {
		t.Fatalf("on %s, move %+v", svc.NodeID, m)
	}
	if _, err := s.DeleteNode(ctx, "n2", NodeRemoval{Losing: []string{"shop/files"}}); err != nil {
		t.Fatal(err)
	}
}

func TestMoveRefusals(t *testing.T) {
	s, _ := moveSetup(t)
	refused := func(name, to string, kind error, want string) {
		t.Helper()
		if _, _, err := s.StartMove(ctx, "shop", "", name, to, false, t0); !errors.Is(err, kind) || !strings.Contains(err.Error(), want) {
			t.Errorf("move %s to %s: %v, want %q", name, to, err, want)
		}
	}
	refused("files", "n1", ErrInvalid, "already")
	refused("files", "n9", ErrNotFound, "does not exist")
	refused("web", "n3", ErrConflict, "being deployed")
	scale(t, s, "web", 2)
	refused("web", "n3", ErrInvalid, "replicas")

	// A server of its own would start it without its files.
	_, _, err := s.PutService(ctx, "shop", "", reload(t, s, "files").Spec, ServiceOptions{PinnedNode: "n2"}, t0)
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "slip move files") {
		t.Errorf("pinned elsewhere: %v", err)
	}

	startMove(t, s, "files", "n2")
	refused("files", "n3", ErrConflict, "being moved")
	for what, try := range map[string]func() error{
		"redeploy": func() error { _, _, err := s.Redeploy(ctx, "shop", "", "files", t0); return err },
		"scale":    func() error { _, _, err := s.ScaleService(ctx, "shop", "", "files", 1, t0); return err },
		"delete":   func() error { _, err := s.DeleteService(ctx, "shop", "", "files"); return err },
		"backup": func() error {
			_, _, err := s.QueueBackup(ctx, "shop", "", "files", BackupRequest{Kind: KindBackup}, t0)
			return err
		},
		"remove its server": func() error { _, err := s.DeleteNode(ctx, "n1", NodeRemoval{}); return err },
	} {
		if err := try(); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "being moved") {
			t.Errorf("%s: %v", what, err)
		}
	}

	// Removing the server it goes to ends the move.
	if _, err := s.DeleteNode(ctx, "n2", NodeRemoval{}); err != nil {
		t.Fatal(err)
	}
	if svc := reload(t, s, "files"); svc.NodeID != "n1" || svc.Moves[0].Status != MoveFailed || svc.Moves[0].Cleanup != "" {
		t.Fatalf("on %s, move %+v", svc.NodeID, svc.Moves[0])
	}

	startMove(t, s, "files", "n3")
	if svc, _, err := s.CancelMove(ctx, "shop", "", "files", t0); err != nil || svc.ActiveMove() != nil {
		t.Fatalf("cancel: %v", err)
	}
	if _, _, err := s.CancelMove(ctx, "shop", "", "files", t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("canceled twice: %v", err)
	}
	moving, err := s.ServicesMoving(ctx, "")
	if err != nil || len(moving) != 0 {
		t.Fatalf("still moving: %v, %v", moving, err)
	}
}
