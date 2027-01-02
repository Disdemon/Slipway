package beside

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/DokForge/internal/docker"
)

// Other platforms clean up after themselves with Docker's own prune commands,
// which know nothing of DokForge: "clean volumes" in Dokploy deletes every
// volume that no container has. A service that is stopped has none, nor has one
// whose container is just being replaced, so its data would go. So each volume
// of DokForge gets a tiny container that holds on to it, for as long as the other
// platform is there. So do the volumes and the images of an old app that DokForge
// stopped, or there would be no way back to it after a night.

const (
	// keepImage runs the container that holds a volume.
	keepImage = "alpine:3.22"
	// keepEvery is how often the volumes are looked at.
	keepEvery = 20 * time.Second
	// volumePrefix is how the names of DokForge's volumes begin.
	volumePrefix = "dokforge-"
	// keepsImage is before the ID of an image in the label of the container
	// that holds on to it. No volume's name has a colon.
	keepsImage = "image:"
	// holdPath is where the agent's own program is in such a container, which
	// may have no other that does nothing.
	holdPath = "/dokforge-hold"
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

// Keeper keeps the volumes of DokForge from being cleaned up by another platform
// on the server.
type Keeper struct {
	Docker KeeperDocker
	// Needed is whether the other platform is still there; nil is yes.
	Needed func() bool
	// Theirs are images and volumes of the other platform that have to stay
	// too, and Program this agent's own, which does nothing as "hold".
	Theirs  func() (images, volumes []string)
	Program string
	Log     *slog.Logger

	// mu is held by a pass: two would hold the same volume twice.
	mu sync.Mutex
}

// Run looks after the volumes until ctx ends.
func (k *Keeper) Run(ctx context.Context) {
	t := time.NewTicker(keepEvery)
	defer t.Stop()
	for {
		if err := k.pass(ctx); err != nil && ctx.Err() == nil {
			k.Log.Warn("volumes are not protected from the other platform's clean-up", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Secure holds on to what the old apps need that are stopped, or are about to
// be. It returns once all of it is safe: a clean-up does not wait for the next
// pass.
func (k *Keeper) Secure(ctx context.Context) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.Needed != nil && !k.Needed() {
		return nil
	}
	held, err := k.held(ctx)
	if err != nil {
		return err
	}
	want := map[string]bool{}
	if k.Theirs != nil {
		volumes, err := k.Docker.ListVolumes(ctx, nil)
		if err != nil {
			return err
		}
		images, theirs := k.Theirs()
		for _, v := range theirs {
			// Docker would make one that is gone again, but empty.
			if slices.ContainsFunc(volumes, func(x docker.Volume) bool { return x.Name == v }) {
				want[v] = true
			}
		}
		for _, i := range images {
			want[keepsImage+i] = true
		}
	}
	return k.holdAll(ctx, want, held)
}

func (k *Keeper) pass(ctx context.Context) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	held, err := k.held(ctx)
	if err != nil {
		return err
	}
	want := map[string]bool{}
	if k.Needed == nil || k.Needed() {
		volumes, err := k.Docker.ListVolumes(ctx, nil)
		if err != nil {
			return err
		}
		there := map[string]bool{}
		for _, v := range volumes {
			there[v.Name] = true
			if strings.HasPrefix(v.Name, volumePrefix) {
				want[v.Name] = true
			}
		}
		if k.Theirs != nil {
			images, volumes := k.Theirs()
			for _, v := range volumes {
				// Docker would make one that is gone again, but empty.
				if there[v] {
					want[v] = true
				}
			}
			for _, i := range images {
				want[keepsImage+i] = true
			}
		}
	}
	for v, c := range held {
		if want[v] && c.Running() {
			continue
		}
		if err := k.letGo(ctx, v, c); err != nil {
			return err
		}
		delete(held, v)
	}
	return k.holdAll(ctx, want, held)
}

// held are the containers that hold on to something, by what it is.
func (k *Keeper) held(ctx context.Context) (map[string]docker.Container, error) {
	containers, err := k.Docker.ListAllContainers(ctx)
	if err != nil {
		return nil, err
	}
	held := map[string]docker.Container{}
	for _, c := range containers {
		if v := c.Labels[docker.LabelKeeps]; v != "" {
			held[v] = c
		}
	}
	return held, nil
}

func (k *Keeper) letGo(ctx context.Context, what string, c docker.Container) error {
	if strings.HasPrefix(what, keepsImage) {
		return k.Docker.RemoveContainerVolumes(ctx, c.ID) // some images ask for volumes
	}
	return k.Docker.RemoveContainer(ctx, c.ID)
}

// holdAll holds on to all that is wanted and not held yet.
func (k *Keeper) holdAll(ctx context.Context, want map[string]bool, held map[string]docker.Container) error {
	var errs []error
	for v := range want {
		if c, ok := held[v]; ok {
			if c.Running() {
				continue
			}
			// One that is stopped does not count: it is cleaned up first.
			if err := k.letGo(ctx, v, c); err != nil {
				errs = append(errs, err)
				continue
			}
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
	id, err := k.Docker.CreateContainer(ctx, "dokforge-keep-"+hex.EncodeToString(sum[:6]), cfg)
	if err != nil {
		return err
	}
	if err := k.Docker.StartContainer(ctx, id); err != nil {
		_ = k.Docker.RemoveContainer(context.WithoutCancel(ctx), id)
		return err
	}
	return nil
}
