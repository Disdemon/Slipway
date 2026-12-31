package backup

import (
	"context"
	"errors"
	"fmt"
	"time"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/docker"
	"github.com/Disdemon/Slipway/internal/reconcile"
)

// OldFolder is a folder of another platform's app on this server, and the
// volume here that gets what is in it.
type OldFolder struct {
	From   docker.Mount
	Volume string
}

// oldNoRoom is how copyOld ends when the disk has no room.
const oldNoRoom = 5

// copyOld replaces what is in each /new/N with what is in /old/N, keeping
// owners, modes and times. It looks whether there is room before it deletes
// anything.
const copyOld = `set -e
need=$(du -sk /old | cut -f1)
free=$(df -Pk /new/0 | awk 'NR==2 {print $4}')
[ $((need + need / 10)) -lt "$free" ] || exit 5
i=0
while [ -d "/new/$i" ]; do
  find "/new/$i" -mindepth 1 -maxdepth 1 -exec rm -rf {} +
  cp -a "/old/$i/." "/new/$i/"
  i=$((i + 1))
done`

// CopyOld replaces the files in a workload's volumes with those of another
// platform's app on this server. The workload is stopped meanwhile; the old
// app is only read.
func (r *Runner) CopyOld(ctx context.Context, workload string, folders []OldFolder) error {
	if len(folders) == 0 {
		return errors.New("it has no volumes")
	}
	d, err := r.volumeDocker()
	if err != nil {
		return err
	}
	job := &agentv1.Backup{Workload: workload}
	for i, f := range folders {
		job.Volumes = append(job.Volumes, &agentv1.BackupVolume{Name: fmt.Sprint(i), Volume: f.Volume})
	}
	if err := checkVolumes(job); err != nil {
		return err
	}
	// Docker would make a missing volume, and without the labels Slipway
	// knows its own by.
	mine, err := r.Docker.ListContainers(ctx, map[string]string{reconcile.LabelWorkload: workload})
	if err != nil {
		return err
	}
	if len(mine) == 0 {
		return errors.New("it has not started here yet, so it has no folders")
	}
	if ok, err := d.ImageExists(ctx, HelperImage); err != nil {
		return err
	} else if !ok {
		if err := d.PullImage(ctx, HelperImage); err != nil {
			return fmt.Errorf("pull %s: %w", HelperImage, err)
		}
	}
	release, err := r.hold(ctx, job, "stopped while its files are copied")
	if err != nil {
		return err
	}
	defer release()
	cfg := docker.ContainerConfig{
		Image:      HelperImage,
		Cmd:        []string{"sh", "-c", copyOld},
		Labels:     map[string]string{reconcile.LabelManaged: "true", LabelHelper: workload},
		HostConfig: docker.HostConfig{NetworkMode: "none"},
	}
	for i, f := range folders {
		from := f.From
		from.Target, from.ReadOnly = fmt.Sprintf("/old/%d", i), true
		cfg.HostConfig.Mounts = append(cfg.HostConfig.Mounts, from,
			docker.Mount{Type: "volume", Source: f.Volume, Target: fmt.Sprintf("/new/%d", i)})
	}
	id, err := d.CreateContainer(ctx, fmt.Sprintf("slipway-volume-old-%s-%d", workload, time.Now().Unix()), cfg)
	if err != nil {
		return fmt.Errorf("create the helper container: %w", err)
	}
	defer r.removeHelper(d, id)
	if err := r.Docker.StartContainer(ctx, id); err != nil {
		return fmt.Errorf("start the helper container: %w", err)
	}
	code, err := d.WaitContainer(ctx, id)
	switch {
	case err != nil:
		return err
	case code == oldNoRoom:
		return errors.New("the server's disk has no room for a second copy of the files. Nothing changed")
	case code != 0:
		logs, _ := d.Logs(ctx, id, docker.LogOptions{Tail: 20})
		return fmt.Errorf("copying ended with %d: %s", code, lastLines(logs))
	}
	return nil
}
