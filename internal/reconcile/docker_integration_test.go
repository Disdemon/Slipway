package reconcile

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/Disdemon/Slipway/internal/docker"
	"github.com/Disdemon/Slipway/internal/workload"
)

// TestAgainstRealDocker drives a real Docker daemon. It runs when
// SLIPWAY_DOCKER_TESTS=1, as CI sets; it pulls busybox from Docker Hub.
func TestAgainstRealDocker(t *testing.T) {
	if os.Getenv("SLIPWAY_DOCKER_TESTS") != "1" {
		t.Skip("set SLIPWAY_DOCKER_TESTS=1 to run against the local Docker daemon")
	}
	client, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := client.Ping(ctx); err != nil {
		t.Fatalf("docker: %v", err)
	}

	// A node ID of its own keeps this test away from anything else on the host.
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	nodeID := "test-" + hex.EncodeToString(b)
	var desired Desired
	w := &Workloads{
		Runtime:     client,
		NodeID:      nodeID,
		Desired:     func() Desired { return desired },
		Log:         slog.New(slog.NewTextHandler(os.Stderr, nil)),
		StopTimeout: time.Second,
		PullTimeout: 2 * time.Minute,
	}
	list := func() []docker.Container {
		t.Helper()
		cs, err := client.ListContainers(ctx, map[string]string{LabelNode: nodeID})
		if err != nil {
			t.Fatal(err)
		}
		return cs
	}
	t.Cleanup(func() {
		// ctx is cancelled by now: deferred calls run before cleanups.
		bg := context.Background()
		cs, err := client.ListContainers(bg, map[string]string{LabelNode: nodeID})
		if err != nil {
			t.Errorf("cleanup: %v", err)
			return
		}
		for _, c := range cs {
			_ = client.RemoveContainer(bg, c.ID)
		}
	})

	spec := workload.Spec{
		Name:    "it-" + hex.EncodeToString(b),
		Image:   "busybox:1.37",
		Command: []string{"sleep", "300"},
		Env:     map[string]string{"VERSION": "1"},
	}
	desired = Desired{Known: true, Generation: 1, Workloads: []workload.Spec{spec}}
	if err := w.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	cs := list()
	if len(cs) != 1 || !cs[0].Running() {
		t.Fatalf("after create: %+v", cs)
	}
	first := cs[0].ID

	// Unchanged: the same container stays.
	if err := w.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if cs := list(); len(cs) != 1 || cs[0].ID != first {
		t.Fatalf("an unchanged spec replaced the container: %+v", cs)
	}

	// Changed: a new container replaces the old one.
	spec.Env["VERSION"] = "2"
	desired = Desired{Known: true, Generation: 2, Workloads: []workload.Spec{spec}}
	if err := w.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if cs := list(); len(cs) != 1 || cs[0].ID == first || !cs[0].Running() {
		t.Fatalf("after change: %+v", cs)
	}

	// Removed from the desired state: the container goes.
	desired = Desired{Known: true, Generation: 3}
	if err := w.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if cs := list(); len(cs) != 0 {
		t.Fatalf("after removal: %+v", cs)
	}
}
