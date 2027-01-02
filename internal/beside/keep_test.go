package beside

import (
	"context"
	"log/slog"
	"slices"
	"testing"

	"github.com/Disdemon/DokForge/internal/docker"
)

type keeperDocker struct {
	fakeDocker
	volumes []docker.Volume
}

func (k *keeperDocker) ListVolumes(context.Context, map[string]string) ([]docker.Volume, error) {
	return k.volumes, nil
}
func (k *keeperDocker) ImageExists(context.Context, string) (bool, error) { return true, nil }
func (k *keeperDocker) PullImage(context.Context, string) error           { return nil }
func (k *keeperDocker) CreateContainer(_ context.Context, name string, cfg docker.ContainerConfig) (string, error) {
	k.list = append(k.list, container(name, "created", cfg.HostConfig.Mounts[0].Source, cfg.Labels))
	return name, nil
}
func (k *keeperDocker) RemoveContainer(_ context.Context, id string) error {
	k.list = slices.DeleteFunc(k.list, func(c docker.Container) bool { return c.ID == id })
	return nil
}

func (k *keeperDocker) RemoveContainerVolumes(ctx context.Context, id string) error {
	return k.RemoveContainer(ctx, id)
}

func container(id, state, volume string, labels map[string]string) docker.Container {
	c := docker.Container{ID: id, State: state, Labels: labels, Mounts: make([]docker.Mounted, 1)}
	c.Mounts[0].Type, c.Mounts[0].Name = "volume", volume
	return c
}

func (k *keeperDocker) held() []string {
	var out []string
	for _, c := range k.list {
		if v := c.Labels[docker.LabelKeeps]; v != "" && c.Running() {
			out = append(out, v)
		}
	}
	slices.Sort(out)
	return out
}

func TestVolumesAreKept(t *testing.T) {
	needed := true
	d := &keeperDocker{volumes: []docker.Volume{{Name: "dokforge-shop-db"}, {Name: "dokforge-shop-web"}, {Name: "old-app-files"}, {Name: "dokforge-shop-once"}}}
	d.list = []docker.Container{container("web", "running", "dokforge-shop-web", nil), container("once", "exited", "dokforge-shop-once", nil)}
	k := &Keeper{Docker: d, Needed: func() bool { return needed }, Log: slog.New(slog.DiscardHandler)}
	pass := func(want ...string) {
		t.Helper()
		if err := k.pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := d.held(); !slices.Equal(got, want) {
			t.Errorf("held = %v, want %v", got, want)
		}
	}
	// Also of what runs: a deploy may stop it first, and has no time to wait.
	all := []string{"dokforge-shop-db", "dokforge-shop-once", "dokforge-shop-web"}
	pass(all...)
	was := len(d.list)
	pass(all...)
	if len(d.list) != was {
		t.Errorf("%d containers after the second pass, %d after the first", len(d.list), was)
	}
	// One that was stopped is made again, and one of a deleted volume goes.
	for _, c := range d.list {
		if c.Labels[docker.LabelKeeps] == "dokforge-shop-db" {
			d.set(c.ID, "exited")
		}
	}
	d.volumes = d.volumes[:3]
	pass(all[0], all[2])
	// The other platform is gone.
	needed = false
	pass()
}

// What was deleted would come back empty, and seem to be all there is.
func TestSecureDoesNotMakeWhatIsGone(t *testing.T) {
	d := &keeperDocker{volumes: []docker.Volume{{Name: "wiki_data"}}}
	k := &Keeper{Docker: d, Theirs: func() ([]string, []string) { return nil, []string{"wiki_data", "shop_data"} }, Log: slog.New(slog.DiscardHandler)}
	if err := k.Secure(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := d.held(); !slices.Equal(got, []string{"wiki_data"}) {
		t.Errorf("held %v", got)
	}
}
