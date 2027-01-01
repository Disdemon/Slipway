package beside

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Disdemon/Slipway/internal/docker"
)

// Other platforms clean up after themselves with Docker's own prune commands,
// which know nothing of Slipway: "clean volumes" in Dokploy deletes every
// volume that no container has. A service that is stopped has none, so its data
// would go. Such a volume gets a tiny container that holds on to it. So do the
// volumes and the images of an old app that Slipway stopped, or there would be
// no way back to it after a night.

const (
	// keepImage runs the container that holds a volume.
	keepImage = "alpine:3.22"
	// keepEvery is how often the volumes are looked at.
	keepEvery = 20 * time.Second
	// volumePrefix is how the names of Slipway's volumes begin.
	volumePrefix = "slipway-"
	// keepsImage is before the ID of an image in the label of the container
	// that holds on to it. No volume's name has a colon.
	keepsImage = "image:"
	// holdPath is where the agent's own program is in such a container, which
	// may have no other that does nothing.
	holdPath = "/slipway-hold"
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
	RemoveContainerVolumes(ctx context.Context, id string) error
}

// Keeper keeps the volumes of Slipway that nothing uses from being cleaned up
// by another platform on the server.
type Keeper struct {
	Docker KeeperDocker
	// Needed is whether the other platform is still there; nil is yes.
	Needed func() bool
	// Theirs are images and volumes of the other platform that have to stay
	// too, and Program this agent's own, which does nothing as "hold".
	Theirs  func() (images, volumes []string)
	Program string
	Log     *slog.Logger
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
		if k.Theirs != nil {
			images, volumes := k.Theirs()
			for _, v := range volumes {
				idle[v] = !used[v]
			}
			for _, i := range images {
				idle[keepsImage+i] = true
			}
		}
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
		remove := k.Docker.RemoveContainer
		if strings.HasPrefix(v, keepsImage) {
			remove = k.Docker.RemoveContainerVolumes // some images ask for volumes
		}
		if err := remove(ctx, c.ID); err != nil {
			return err
		}
	}
	var errs []error
	for v, on := range idle {
		if !on {
			continue
		}
		hold := k.hold
		if strings.HasPrefix(v, keepsImage) {
			hold = k.holdImage
		}
		if err := hold(ctx, v); err != nil {
			errs = append(errs, fmt.Errorf("hold %s: %w", v, err))
		}
	}
	return errors.Join(errs...)
}

// holdImage runs a container of an image that does nothing.
func (k *Keeper) holdImage(ctx context.Context, what string) error {
	image := strings.TrimPrefix(what, keepsImage)
	if there, err := k.Docker.ImageExists(ctx, image); err != nil || !there || k.Program == "" {
		return err // gone already: there is nothing left to hold
	}
	return k.start(ctx, what, docker.ContainerConfig{
		Image:      image,
		Entrypoint: []string{holdPath},
		Cmd:        []string{"hold"},
		User:       "65534",
		WorkingDir: "/",
		HostConfig: docker.HostConfig{Mounts: []docker.Mount{{Type: "bind", Source: k.Program, Target: holdPath, ReadOnly: true}}},
	})
}

// hold runs a container that has a volume.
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
	return k.start(ctx, volume, docker.ContainerConfig{
		Image:      keepImage,
		Entrypoint: []string{"sleep"},
		Cmd:        []string{"infinity"},
		HostConfig: docker.HostConfig{Mounts: []docker.Mount{{Type: "volume", Source: volume, Target: "/kept", ReadOnly: true}}},
	})
}

func (k *Keeper) start(ctx context.Context, keeps string, cfg docker.ContainerConfig) error {
	cfg.Labels = map[string]string{docker.LabelKeeps: keeps}
	cfg.HostConfig.NetworkMode = "none"
	cfg.HostConfig.RestartPolicy = docker.RestartPolicy{Name: "unless-stopped"}
	sum := sha256.Sum256([]byte(keeps))
	id, err := k.Docker.CreateContainer(ctx, "slipway-keep-"+hex.EncodeToString(sum[:6]), cfg)
	if err != nil {
		return err
	}
	if err := k.Docker.StartContainer(ctx, id); err != nil {
		_ = k.Docker.RemoveContainer(context.WithoutCancel(ctx), id)
		return err
	}
	return nil
}
