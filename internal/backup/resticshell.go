package backup

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/reconcile"
)

// Running restic: in a container with no network, which reaches its
// repository only through a socket the agent serves.

// LabelRestic marks a restic container with what it is for: job or dump.
const LabelRestic = "dokforge.restic"

const (
	socketDir  = "/run/dokforge"
	socketName = "s.sock"
	cacheDir   = "/cache"
	// resticRepo is the repository as restic in the container names it.
	resticRepo = "rest:http+unix://" + socketDir + "/" + socketName + ":" + repoPath
)

// ResticSpec is what one job's or download's restic needs.
type ResticSpec struct {
	Workload string
	// Role is job or dump, and ID tells containers of one role apart.
	Role, ID string
	// Mounts are the volumes, each under /volumes.
	Mounts []docker.Mount
	// Cache is a directory to keep restic's cache in; empty for none.
	Cache string
	// Repository serves the repository.
	Repository http.Handler
	Password   string
}

// ResticShell runs restic commands for one job, from the folder that has
// volumes in it.
type ResticShell interface {
	Run(ctx context.Context, args []string, stdout, stderr io.Writer) (int, error)
	Close()
}

type containerShell struct {
	r        *Runner
	d        VolumeDocker
	id       string
	password string
	cached   bool
	close    []func()
}

func (s *containerShell) Run(ctx context.Context, args []string, stdout, stderr io.Writer) (int, error) {
	cmd := []string{"restic", "--repo", resticRepo}
	if s.cached {
		cmd = append(cmd, "--cache-dir", cacheDir)
	} else {
		cmd = append(cmd, "--no-cache")
	}
	// The password goes with each command, not into the container's own
	// settings, which docker inspect shows.
	return s.r.Docker.Exec(ctx, s.id, append(cmd, args...), []string{"RESTIC_PASSWORD=" + s.password}, stdout, stderr)
}

func (s *containerShell) Close() {
	for i := len(s.close) - 1; i >= 0; i-- {
		s.close[i]()
	}
}

// openContainer serves the repository on a socket in a directory of the
// agent's own, and starts a container that sees only that and the volumes.
func (r *Runner) openContainer(ctx context.Context, spec ResticSpec) (_ ResticShell, err error) {
	d, err := r.volumeDocker()
	if err != nil {
		return nil, err
	}
	ok, err := d.ImageExists(ctx, ResticImage)
	if err != nil {
		return nil, err
	}
	if !ok {
		if err := d.PullImage(ctx, ResticImage); err != nil {
			return nil, fmt.Errorf("pull %s: %w", ResticImage, err)
		}
	}
	// One left by an agent that stopped mid-job holds the volumes: it goes.
	labels := map[string]string{LabelRestic: spec.Role}
	if spec.Role == "job" {
		labels[LabelHelper] = spec.Workload
		if err := r.removeContainers(ctx, d, labels); err != nil {
			return nil, err
		}
	}
	sh := &containerShell{r: r, d: d, password: spec.Password, cached: spec.Cache != ""}
	defer func() {
		if err != nil {
			sh.Close()
		}
	}()

	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, err
	}
	// Short, as a socket's path has to be.
	dir := filepath.Join(r.ResticDir, "s", hex.EncodeToString(b[:]))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	sh.close = append(sh.close, func() { _ = os.RemoveAll(dir) })
	l, err := net.Listen("unix", filepath.Join(dir, socketName))
	if err != nil {
		return nil, fmt.Errorf("serve the repository: %w", err)
	}
	srv := &http.Server{Handler: spec.Repository, ReadHeaderTimeout: time.Minute}
	go func() {
		if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
			r.Log.Warn("serve a backup repository", "err", err)
		}
	}()
	sh.close = append(sh.close, func() { _ = srv.Close() })

	cfg := docker.ContainerConfig{
		Image:      ResticImage,
		Entrypoint: []string{"sleep"},
		// Should the agent stop for good, the container ends by itself.
		Cmd:        []string{fmt.Sprint(int(Timeout.Seconds()))},
		WorkingDir: "/",
		Labels:     map[string]string{reconcile.LabelManaged: "true"},
		HostConfig: docker.HostConfig{
			NetworkMode: "none",
			Mounts:      append([]docker.Mount{{Type: "bind", Source: dir, Target: socketDir}}, spec.Mounts...),
		},
	}
	for k, v := range labels {
		cfg.Labels[k] = v
	}
	if spec.Cache != "" {
		cfg.HostConfig.Mounts = append(cfg.HostConfig.Mounts, docker.Mount{Type: "bind", Source: spec.Cache, Target: cacheDir})
	}
	id, err := d.CreateContainer(ctx, fmt.Sprintf("dokforge-restic-%s-%s-%s", spec.Role, spec.Workload, spec.ID), cfg)
	if err != nil {
		return nil, fmt.Errorf("create the restic container: %w", err)
	}
	sh.id = id
	sh.close = append(sh.close, func() { r.removeHelper(d, id) })
	if err := r.Docker.StartContainer(ctx, id); err != nil {
		return nil, fmt.Errorf("start the restic container: %w", err)
	}
	return sh, nil
}

func (r *Runner) removeContainers(ctx context.Context, d VolumeDocker, labels map[string]string) error {
	left, err := r.Docker.ListContainers(ctx, labels)
	if err != nil {
		return err
	}
	for _, c := range left {
		if err := d.RemoveContainer(ctx, c.ID); err != nil {
			return fmt.Errorf("remove an old helper container: %w", err)
		}
	}
	return nil
}

// sweepRestic removes what a restic job or download of an agent that stopped
// left behind.
func (r *Runner) sweepRestic(ctx context.Context) {
	d, err := r.volumeDocker()
	if err != nil || r.ResticDir == "" {
		return
	}
	for _, role := range []string{"job", "dump"} {
		if err := r.removeContainers(ctx, d, map[string]string{LabelRestic: role}); err != nil {
			r.Log.Warn("remove old restic containers", "err", err)
		}
	}
	if err := os.RemoveAll(filepath.Join(r.ResticDir, "s")); err != nil {
		r.Log.Warn("remove old restic sockets", "err", err)
	}
}
