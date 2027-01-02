package reconcile

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/workload"
)

func (f *fakeRuntime) ListNetworks(context.Context, map[string]string) ([]docker.Network, error) {
	return []docker.Network{{Name: "dokforge-old"}}, nil
}

func (f *fakeRuntime) RemoveNetwork(_ context.Context, name string) error {
	f.record("remove network %s", name)
	return nil
}

// put adds a container of a node that uses a volume.
func (f *fakeRuntime) put(id, node, state, volume string) {
	f.containers[id] = &fakeContainer{Container: docker.Container{ID: id, Names: []string{"/" + id}, State: state,
		Labels: map[string]string{LabelManaged: "true", LabelNode: node},
		Mounts: []docker.Mounted{{Type: "volume", Name: volume}}}}
}

func whatIsLeft(f *fakeRuntime) []string {
	var out []string
	for id := range f.containers {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func db() workload.Spec {
	return workload.Spec{Name: "db", Image: "postgres:17", Volumes: []workload.Volume{{Name: "db-data", Path: "/data"}}}
}

func TestFormer(t *testing.T) {
	rt := newFakeRuntime()
	rt.put("old-db", "node-0", "running", "v")
	rt.put("old-web", "node-0", "exited", "")
	rt.put("new-db", "node-1", "running", "v")
	done := 0
	f := &Former{Docker: rt, Nodes: []string{"node-0"}, Done: func() error { done++; return nil }, Log: slog.New(slog.DiscardHandler)}
	for range 2 {
		if err := f.Reconcile(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if got := whatIsLeft(rt); !slices.Equal(got, []string{"new-db"}) || done != 1 {
		t.Fatalf("left %v, done %d times", got, done)
	}
	if calls := rt.takeCalls(); !slices.Contains(calls, "stop old-db") || !slices.Contains(calls, "remove network dokforge-old") {
		t.Fatalf("calls %q", calls)
	}
}

// Two containers are never on the same files, whoever started the other one.
func TestVolumesHaveOneContainer(t *testing.T) {
	h := newHarness()
	h.rt.put("old-db", "node-0", "running", workload.DockerVolumeName("db-data"))
	h.rt.put("old-other", "node-0", "running", workload.DockerVolumeName("other"))
	h.set(1, db())
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	calls := h.rt.takeCalls()
	stop := slices.Index(calls, "stop old-db")
	start := slices.IndexFunc(calls, func(c string) bool { return strings.HasPrefix(c, "start ") })
	if stop < 0 || start < stop {
		t.Fatalf("calls %q", calls)
	}
	if got := whatIsLeft(h.rt); len(got) != 2 || slices.Contains(got, "old-db") || !slices.Contains(got, "old-other") {
		t.Fatalf("left %v", got)
	}
}

// A database that is made on files that were there before does not begin
// empty where they are not.
func TestNeedsItsVolume(t *testing.T) {
	h := newHarness()
	h.set(1, db())
	h.desired.NeedsVolume = map[string]string{"db": "db-data"}
	_ = h.pass(t)
	if len(h.rt.containers) != 0 || len(h.status.GetWorkloads()) != 1 || !strings.Contains(h.status.GetWorkloads()[0].GetMessage(), "files are not on this server") {
		t.Fatalf("containers %v, status %+v", whatIsLeft(h.rt), h.status)
	}
	name := workload.DockerVolumeName("db-data")
	h.rt.volumes[name] = docker.Volume{Name: name}
	h.set(2, db())
	h.desired.NeedsVolume = map[string]string{"db": "db-data"}
	h.desired.Deploys = map[string]uint64{"db": 2}
	if err := h.pass(t); err != nil {
		t.Fatal(err)
	}
	if len(h.rt.running()) != 1 {
		t.Fatalf("status %+v", h.status)
	}
}
