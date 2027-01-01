package beside

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Disdemon/Slipway/internal/docker"
)

// Other platforms clean up after themselves with Docker's own prune commands,
// which know nothing of Slipway: "clean volumes" in Dokploy deletes every
// volume that no container has. A service that is stopped has none, so its data
// would go. Such a volume gets a tiny container that holds on to it.

const (
	// keepImage runs the container that holds a volume.
	keepImage = "alpine:3.22"
	// keepEvery is how often the volumes are looked at.
	keepEvery = 20 * time.Second
	// volumePrefix is how the names of Slipway's volumes begin.
	volumePrefix = "slipway-"
)

// KeeperDocker is what a Keeper needs from Docker. *docker.Client implements
// it.
type KeeperDocker interface {
	ListVolumes(ctx context.Context, labels map[string]string) ([]docker.Volume, error)
	ListAllContainers(ctx context.Context) ([]docker.Container, error)
	ImageExists(ctx context.Context, ref string) (bool, error)
	PullImage(ctx context.Context, ref string) error
	CreateContainer(ctx context.Context, name string, cfg docker.ContainerConfig) (string, error)
	StartContainer(ctx context.Context, id string) error
	RemoveContainer(ctx context.Context, id string) error
}

// Keeper keeps the volumes of Slipway that nothing uses from being cleaned up
// by another platform on the server.
type Keeper struct {
	Docker KeeperDocker
	// Needed is whether the other platform is still there; nil is yes.
	Needed func() bool
	Log    *slog.Logger
}

// Run looks after the volumes until ctx ends.
func (k *Keeper) Run(ctx context.Context) {
	t := time.NewTicker(keepEvery)
	defer t.Stop()
	for {
		if err := k.pass(ctx); err != nil && ctx.Err() == nil {
			k.Log.Warn("volumes that nothing uses are not protected from the other platform's clean-up", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (k *Keeper) pass(ctx context.Context) error {
	containers, err := k.Docker.ListAllContainers(ctx)
	if err != nil {
		return err
	}
	held := map[string]docker.Container{}
	used := map[string]bool{}
	for _, c := range containers {
		if v := c.Labels[docker.LabelKeeps]; v != "" {
			held[v] = c
			continue
		}
		// One that is stopped does not count: it is cleaned up first.
		if c.Running() {
			for _, m := range c.Mounts {
				if m.Type == "volume" {
					used[m.Name] = true
				}
			}
		}
	}
	idle := map[string]bool{}
	if k.Needed == nil || k.Needed() {
		volumes, err := k.Docker.ListVolumes(ctx, nil)
		if err != nil {
			return err
		}
		for _, v := range volumes {
			if strings.HasPrefix(v.Name, volumePrefix) && !used[v.Name] {
				idle[v.Name] = true
			}
		}
	}
	for v, c := range held {
		if idle[v] && c.Running() {
			delete(idle, v)
			continue
		}
		if err := k.Docker.RemoveContainer(ctx, c.ID); err != nil {
			return err
		}
	}
	for v := range idle {
		if err := k.hold(ctx, v); err != nil {
			return fmt.Errorf("hold %s: %w", v, err)
		}
	}
	return nil
}

func (k *Keeper) hold(ctx context.Context, volume string) error {
	there, err := k.Docker.ImageExists(ctx, keepImage)
	if err != nil {
		return err
	}
	if !there {
		if err := k.Docker.PullImage(ctx, keepImage); err != nil {
			return err
		}
	}
	sum := sha256.Sum256([]byte(volume))
	id, err := k.Docker.CreateContainer(ctx, "slipway-keep-"+hex.EncodeToString(sum[:6]), docker.ContainerConfig{
		Image:      keepImage,
		Entrypoint: []string{"sleep"},
		Cmd:        []string{"infinity"},
		Labels:     map[string]string{docker.LabelKeeps: volume},
		HostConfig: docker.HostConfig{
			NetworkMode:   "none",
			RestartPolicy: docker.RestartPolicy{Name: "unless-stopped"},
			Mounts:        []docker.Mount{{Type: "volume", Source: volume, Target: "/kept", ReadOnly: true}},
		},
	})
	if err != nil {
		return err
	}
	if err := k.Docker.StartContainer(ctx, id); err != nil {
		_ = k.Docker.RemoveContainer(context.WithoutCancel(ctx), id)
		return err
	}
	return nil
}
