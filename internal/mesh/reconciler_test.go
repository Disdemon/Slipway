package mesh

import (
	"context"
	"log/slog"
	"slices"
	"testing"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
)

type fakeDocker struct{ nets []string }

func (f *fakeDocker) ListNetworks(context.Context, map[string]string) ([]docker.Network, error) {
	var out []docker.Network
	for _, n := range f.nets {
		out = append(out, docker.Network{Name: n})
	}
	return out, nil
}

func (f *fakeDocker) RemoveNetwork(_ context.Context, name string) error {
	f.nets = slices.DeleteFunc(f.nets, func(n string) bool { return n == name })
	return nil
}

// A network that waits for the subnet of one that goes is made in a pass
// straight after, and nothing else asks for one.
func TestCleanupWakesForAWaitingNetwork(t *testing.T) {
	for _, c := range []struct {
		name  string
		have  []string
		wakes int
	}{
		{"one goes, the new one waits", []string{"dokforge-old"}, 1},
		{"one goes, all are there", []string{"dokforge-old", "dokforge-new"}, 0},
		{"none goes, one is missing", nil, 0},
	} {
		wakes := 0
		r := &Reconciler{
			Desired: func() *agentv1.Mesh {
				return &agentv1.Mesh{Networks: []*agentv1.MeshNetwork{{Name: "dokforge-new"}}}
			},
			Docker: &fakeDocker{nets: c.have}, Log: slog.New(slog.DiscardHandler),
			Wake: func() { wakes++ }, ready: true,
		}
		if err := r.Cleanup(t.Context()); err != nil {
			t.Fatal(err)
		}
		if wakes != c.wakes {
			t.Errorf("%s: woke %d times, want %d", c.name, wakes, c.wakes)
		}
	}
}
