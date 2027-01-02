package state

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/workload"
)

// Services that share a volume see the same files only on one server.
func TestSharedVolumesGoTogether(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	enroll(t, s, "n2", t0.Add(time.Minute))
	spec := func(name string, volumes ...string) workload.Spec {
		w := workload.Spec{Name: name, Image: "x"}
		for _, v := range volumes {
			w.Volumes = append(w.Volumes, workload.Volume{Name: v, Path: "/" + v})
		}
		return w
	}
	try := func(w workload.Spec, pinned string) error {
		_, _, err := s.PutService(ctx, "default", "", w, ServiceOptions{PinnedNode: pinned}, t0)
		return err
	}

	web, _ := put(t, s, "default", spec("web", "uploads"), "")
	worker, _ := put(t, s, "default", spec("worker", "uploads"), "")
	other, _ := put(t, s, "default", spec("other", "cache"), "")
	if web.NodeID != "n1" || worker.NodeID != "n1" || other.NodeID != "n2" {
		t.Fatalf("web on %s, worker on %s, other on %s", web.NodeID, worker.NodeID, other.NodeID)
	}
	// The same name in another project is another volume.
	if _, err := s.CreateProject(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	if apart, _ := put(t, s, "shop", spec("web", "uploads"), ""); apart.NodeID != "n2" {
		t.Errorf("another project's on %s", apart.NodeID)
	}
	if err := try(spec("late", "uploads"), "n2"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "shares files with default/web") {
		t.Errorf("pinned elsewhere: %v", err)
	}

	// One without files of its own goes to those it will share; one that has
	// some stays with them.
	late, _ := put(t, s, "default", spec("late"), "n2")
	if late.NodeID != "n2" {
		t.Fatalf("late on %s", late.NodeID)
	}
	late, change := put(t, s, "default", spec("late", "uploads"), "")
	if late.NodeID != "n1" || len(change.Nodes) != 2 {
		t.Errorf("late on %s, nodes told %v", late.NodeID, change.Nodes)
	}
	if err := try(spec("other", "cache", "uploads"), ""); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "move one of them first") {
		t.Errorf("files on two servers: %v", err)
	}
	// What already was apart can still be changed.
	if _, err := s.pool.Exec(ctx, "UPDATE services SET node_id = 'n2' WHERE name = 'worker'"); err != nil {
		t.Fatal(err)
	}
	w := spec("worker", "uploads")
	w.Image = "y"
	if worker, _ = put(t, s, "default", w, ""); worker.NodeID != "n2" {
		t.Errorf("worker went to %s, away from its files", worker.NodeID)
	}
}

// Services made before there is a server are placed together once there is.
func TestSharedVolumesWaitTogether(t *testing.T) {
	s := openStore(t)
	for _, name := range []string{"a", "b", "c"} {
		put(t, s, "default", workload.Spec{Name: name, Image: "x", Volumes: []workload.Volume{{Name: "data", Path: "/data"}}}, "")
	}
	enroll(t, s, "n1", t0)
	enroll(t, s, "n2", t0.Add(time.Minute))
	list, err := s.listServices(ctx, s.pool, "true")
	if err != nil {
		t.Fatal(err)
	}
	for _, svc := range list {
		if svc.NodeID != "n1" {
			t.Errorf("%s is on %q", svc.Name, svc.NodeID)
		}
	}
}

func TestEntrypointAndUserChanges(t *testing.T) {
	s := openStore(t)
	enroll(t, s, "n1", t0)
	put(t, s, "default", workload.Spec{Name: "web", Image: "x"}, "")
	entrypoint, user := []string{"/run.sh"}, "1000:1000"
	svc, _, err := s.ChangeSettings(ctx, "default", "", "web", SettingsChange{Entrypoint: &entrypoint, User: &user}, t0)
	if err != nil || svc.Workload().User != user || len(svc.Workload().Entrypoint) != 1 || svc.Deploy.Number != 2 {
		t.Fatalf("%+v, deploy %d, %v", svc.Workload(), svc.Deploy.Number, err)
	}
	bad := "a b"
	if _, _, err := s.ChangeSettings(ctx, "default", "", "web", SettingsChange{User: &bad}, t0); !errors.Is(err, ErrInvalid) {
		t.Errorf("a user with a space: %v", err)
	}
}
