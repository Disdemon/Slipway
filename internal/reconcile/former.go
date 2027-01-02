package reconcile

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Files that were there before the workload that gets them. See
// docs/adr/0131-data-outlives-what-it-was-made-for.md.

// FormerDocker is what Former needs of Docker; *docker.Client implements it.
type FormerDocker interface {
	ListContainers(ctx context.Context, labels map[string]string) ([]docker.Container, error)
	StopContainer(ctx context.Context, id string, timeout time.Duration) error
	RemoveContainer(ctx context.Context, id string) error
	ListNetworks(ctx context.Context, labels map[string]string) ([]docker.Network, error)
	RemoveNetwork(ctx context.Context, name string) error
}

// Former clears up after the nodes that this server was before it joined
// again: nobody else does, and their proxy has the ports this one needs.
// Volumes stay.
type Former struct {
	Docker FormerDocker
	// Nodes are their IDs, and Done forgets them once nothing is left.
	Nodes []string
	Done  func() error
	Log   *slog.Logger
}

// Reconcile removes what is left. Until it succeeds nothing new may start:
// two databases on the same files destroy them.
func (f *Former) Reconcile(ctx context.Context) error {
	if len(f.Nodes) == 0 {
		return nil
	}
	all, err := f.Docker.ListContainers(ctx, map[string]string{LabelManaged: "true"})
	if err != nil {
		return fmt.Errorf("list containers: %w", err)
	}
	for _, c := range all {
		// Each kind of container has the node's ID in a label of its own.
		theirs := false
		for _, v := range c.Labels {
			theirs = theirs || slices.Contains(f.Nodes, v)
		}
		if !theirs {
			continue
		}
		if err := f.remove(ctx, c); err != nil {
			return err
		}
	}
	for _, id := range f.Nodes {
		networks, err := f.Docker.ListNetworks(ctx, map[string]string{LabelNode: id})
		if err != nil {
			return fmt.Errorf("list networks: %w", err)
		}
		for _, n := range networks {
			if err := f.Docker.RemoveNetwork(ctx, n.Name); err != nil {
				f.Log.Warn("a network from before this server joined again stays", "network", n.Name, "err", err)
			}
		}
	}
	if err := f.Done(); err != nil {
		return err
	}
	f.Nodes = nil
	return nil
}

func (f *Former) remove(ctx context.Context, c docker.Container) error {
	if c.Running() || c.State == "restarting" {
		if err := f.Docker.StopContainer(ctx, c.ID, MoveStopTimeout); err != nil {
			return fmt.Errorf("stop %s, from before this server joined again: %w", c.Name(), err)
		}
	}
	if err := f.Docker.RemoveContainer(ctx, c.ID); err != nil {
		return fmt.Errorf("remove %s, from before this server joined again: %w", c.Name(), err)
	}
	f.Log.Info("container from before this server joined again removed", "container", c.Name())
	return nil
}

// claimVolumes makes sure that a workload gets the files it is meant to have,
// and is alone on them.
func (w *Workloads) claimVolumes(ctx context.Context, spec workload.Spec) error {
	if len(spec.Volumes) == 0 {
		return nil
	}
	w.mu.Lock()
	needed := w.needsVolume[spec.Name]
	w.mu.Unlock()
	if needed != "" {
		volumes, err := w.Runtime.ListVolumes(ctx, nil)
		if err != nil {
			return fmt.Errorf("list volumes: %w", err)
		}
		name := workload.DockerVolumeName(needed)
		if !slices.ContainsFunc(volumes, func(v docker.Volume) bool { return v.Name == name }) {
			return fmt.Errorf("its files are not on this server: there is no volume %s. It was not started, as it would begin empty", name)
		}
	}
	// A server that joined again may still run it as the node it was.
	var names []string
	for _, v := range spec.Volumes {
		names = append(names, workload.DockerVolumeName(v.Name))
	}
	all, err := w.Runtime.ListContainers(ctx, map[string]string{LabelManaged: "true"})
	if err != nil {
		return fmt.Errorf("list containers: %w", err)
	}
	for _, c := range all {
		if node := c.Labels[LabelNode]; node == "" || node == w.NodeID || !c.Uses(names...) {
			continue
		}
		if err := w.Runtime.StopContainer(ctx, c.ID, MoveStopTimeout); err != nil {
			return fmt.Errorf("stop %s, which uses the same files: %w", c.Name(), err)
		}
		if err := w.Runtime.RemoveContainer(ctx, c.ID); err != nil {
			return fmt.Errorf("remove %s, which uses the same files: %w", c.Name(), err)
		}
		w.Log.Info("container of an earlier node on the same files removed", "workload", spec.Name, "container", c.Name())
	}
	return nil
}
