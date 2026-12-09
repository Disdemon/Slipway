package state

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/Disdemon/Slipway/internal/jointoken"
	"github.com/Disdemon/Slipway/internal/workload"
)

var (
	ctx = context.Background()
	t0  = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
)

func openStore(t *testing.T) (*FileStore, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.json")
	s, err := OpenFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	return s, path
}

func addToken(t *testing.T, s *FileStore, id, secret string, uses int) {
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

func TestEnrollConsumesUses(t *testing.T) {
	s, _ := openStore(t)
	addToken(t, s, "tok", "secret", 2)

	for _, id := range []string{"n1", "n2"} {
		if err := s.EnrollNode(ctx, "tok", "secret", t0, Node{ID: id}); err != nil {
			t.Fatalf("enroll %s: %v", id, err)
		}
	}
	if err := s.EnrollNode(ctx, "tok", "secret", t0, Node{ID: "n3"}); !errors.Is(err, ErrTokenRejected) {
		t.Fatalf("third use: err = %v, want ErrTokenRejected", err)
	}
	if _, err := s.GetNode(ctx, "n3"); !errors.Is(err, ErrNotFound) {
		t.Fatal("a rejected enrollment created a node")
	}
}

func TestEnrollRejects(t *testing.T) {
	s, _ := openStore(t)
	addToken(t, s, "tok", "secret", 5)

	cases := map[string]struct {
		id, secret string
		at         time.Time
	}{
		"unknown token": {"nope", "secret", t0},
		"wrong secret":  {"tok", "guess", t0},
		"expired":       {"tok", "secret", t0.Add(time.Hour)},
	}
	for name, c := range cases {
		if err := s.EnrollNode(ctx, c.id, c.secret, c.at, Node{ID: "n-" + name}); !errors.Is(err, ErrTokenRejected) {
			t.Errorf("%s: err = %v, want ErrTokenRejected", name, err)
		}
	}
}

func TestPersistsAcrossReopen(t *testing.T) {
	s, path := openStore(t)
	addToken(t, s, "tok", "secret", 1)
	if err := s.EnrollNode(ctx, "tok", "secret", t0, Node{ID: "n1", Hostname: "web-1", EnrolledAt: t0, Generation: 1}); err != nil {
		t.Fatal(err)
	}
	if gen, err := s.BumpGeneration(ctx, "n1"); err != nil || gen != 2 {
		t.Fatalf("BumpGeneration = %d, %v", gen, err)
	}

	reopened, err := OpenFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	n, err := reopened.GetNode(ctx, "n1")
	if err != nil {
		t.Fatal(err)
	}
	if n.Hostname != "web-1" || n.Generation != 2 || !n.EnrolledAt.Equal(t0) {
		t.Fatalf("node after reopen = %+v", n)
	}
	// The single-use token was spent before the reopen.
	if err := reopened.EnrollNode(ctx, "tok", "secret", t0, Node{ID: "n2"}); !errors.Is(err, ErrTokenRejected) {
		t.Fatalf("spent token after reopen: err = %v", err)
	}
}

func TestUpdateListDelete(t *testing.T) {
	s, _ := openStore(t)
	addToken(t, s, "tok", "secret", 2)
	_ = s.EnrollNode(ctx, "tok", "secret", t0.Add(time.Minute), Node{ID: "b", EnrolledAt: t0.Add(time.Minute)})
	_ = s.EnrollNode(ctx, "tok", "secret", t0, Node{ID: "a", EnrolledAt: t0})

	if err := s.UpdateNodeInfo(ctx, "a", NodeInfo{Hostname: "web-a", OS: "linux", Arch: "arm64", AgentVersion: "1.0"}); err != nil {
		t.Fatal(err)
	}
	nodes, err := s.ListNodes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 2 || nodes[0].ID != "a" || nodes[0].Arch != "arm64" || nodes[1].ID != "b" {
		t.Fatalf("nodes = %+v", nodes)
	}

	if err := s.DeleteNode(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteNode(ctx, "a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: err = %v", err)
	}
	if _, err := s.BumpGeneration(ctx, "a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bump deleted node: err = %v", err)
	}
}

func TestWorkloads(t *testing.T) {
	s, path := openStore(t)
	addToken(t, s, "tok", "secret", 1)
	if err := s.EnrollNode(ctx, "tok", "secret", t0, Node{ID: "n1", Generation: 1}); err != nil {
		t.Fatal(err)
	}
	web := workload.Spec{Name: "web", Image: "nginx", Ports: []workload.Port{{HostPort: 80, ContainerPort: 80}}}
	if gen, err := s.PutWorkload(ctx, "n1", web); err != nil || gen != 2 {
		t.Fatalf("put web = %d, %v", gen, err)
	}
	// A second workload on the same host port is refused, and changes nothing.
	clash := workload.Spec{Name: "api", Image: "api:1", Ports: []workload.Port{{HostPort: 80, ContainerPort: 8080}}}
	if _, err := s.PutWorkload(ctx, "n1", clash); !errors.Is(err, ErrInvalidWorkload) {
		t.Fatalf("clash: err = %v", err)
	}
	// Replacing web with new settings is fine.
	web.Image = "nginx:1.27"
	if gen, err := s.PutWorkload(ctx, "n1", web); err != nil || gen != 3 {
		t.Fatalf("replace web = %d, %v", gen, err)
	}
	if _, err := s.PutWorkload(ctx, "nope", web); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown node: err = %v", err)
	}

	reopened, err := OpenFileStore(path)
	if err != nil {
		t.Fatal(err)
	}
	n, _ := reopened.GetNode(ctx, "n1")
	if len(n.Workloads) != 1 || n.Workloads[0].Image != "nginx:1.27" || n.Generation != 3 {
		t.Fatalf("after reopen: %+v", n)
	}

	if gen, err := reopened.DeleteWorkload(ctx, "n1", "web"); err != nil || gen != 4 {
		t.Fatalf("delete = %d, %v", gen, err)
	}
	if _, err := reopened.DeleteWorkload(ctx, "n1", "web"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: err = %v", err)
	}
}
