package controlplane

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Disdemon/DokForge/internal/backup"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/reconcile"
	"github.com/Disdemon/DokForge/internal/state"
)

// TestResticVolumesInDocker backs up and restores a container's volumes the
// way an agent does: restic in its own container, with no network, reaching
// a bucket in memory only through the agent and dokd. Owners, modes, links
// and attributes come back, files made since are gone, a service with stop
// set is stopped and started, and a download holds the files. It runs only
// with DOKFORGE_DOCKER_TESTS=1, as in CI.
func TestResticVolumesInDocker(t *testing.T) {
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1 to back up volumes in Docker")
	}
	dc, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if err := dc.PullImage(ctx, backup.HelperImage); err != nil {
		t.Fatal(err)
	}
	h := newResticHarness(t, "restictest")
	h.runner.Docker = dc
	_, err = h.cp.SetVolumeBackup(ctx, h.project, "", "web", state.VolumeBackup{Stop: true})
	h.must(err)
	const wl = "restictest-web"
	first, err := h.cp.BackupNow(ctx, h.project, "", "web")
	h.must(err)
	vols := h.desired().GetBackups()[0].GetVolumes()

	// The service: it counts its starts, so that stopping it shows.
	id, err := dc.CreateContainer(ctx, wl, docker.ContainerConfig{
		Image:  backup.HelperImage,
		Cmd:    []string{"sh", "-c", "echo x >>/starts; exec sleep 3600"},
		Labels: map[string]string{reconcile.LabelWorkload: wl},
		HostConfig: docker.HostConfig{Mounts: []docker.Mount{
			{Type: "volume", Source: vols[0].GetVolume(), Target: "/data"},
			{Type: "volume", Source: vols[1].GetVolume(), Target: "/uploads"},
		}},
	})
	h.must(err)
	t.Cleanup(func() {
		ctx := context.Background()
		_ = dc.RemoveContainer(ctx, id)
		for _, v := range vols {
			_ = dc.RemoveVolume(ctx, v.GetVolume())
		}
	})
	h.must(dc.StartContainer(ctx, id))
	sh := func(cmd string) string {
		t.Helper()
		var out, errOut bytes.Buffer
		code, err := dc.Exec(ctx, id, []string{"sh", "-c", cmd}, nil, &out, &errOut)
		if err != nil || code != 0 {
			t.Fatalf("%s: exit %d, %v: %s", cmd, code, err, errOut.String())
		}
		return strings.TrimSpace(out.String())
	}
	sh(`mkdir -p /data/sub && echo hello > /data/sub/a.txt && chown 1000:1001 /data/sub/a.txt && chmod 600 /data/sub/a.txt &&
		ln /data/sub/a.txt /data/hard && ln -s sub/a.txt /data/sym && chown 1002:1003 /data/sub /uploads && chmod 750 /data/sub &&
		echo up > /uploads/u`)
	sh(`apk add --no-cache attr >/dev/null && setfattr -n user.note -v kept /data/sub/a.txt`)
	look := `stat -c '%n %u:%g %a %h' /data/sub /data/sub/a.txt /data/hard /uploads && readlink /data/sym &&
		cat /data/hard /uploads/u && ls /data /uploads && getfattr --only-values -n user.note /data/sub/a.txt`
	want := sh(look)

	h.work()
	b := h.backups()[first.Number]
	if b.Snapshot == "" || b.Added == 0 {
		t.Fatalf("backup %+v", b)
	}
	if got := sh("cat /starts"); got != "x\nx" {
		t.Fatalf("the service was not stopped for the backup: %q", got)
	}

	sh(`rm -rf /data/sub /data/sym && echo new > /data/extra && echo changed > /uploads/u && chown 0:0 /uploads`)
	_, err = h.cp.Restore(ctx, h.project, "", "web", first.Number)
	h.must(err)
	h.work()
	h.backups()
	if got := sh(look); got != want {
		t.Fatalf("after the restore:\n%s\nwant:\n%s", got, want)
	}

	file, archive := h.download(first.Number)
	if file == "" || len(archive) == 0 {
		t.Fatal("nothing was downloaded")
	}
	for _, role := range []string{"job", "dump"} {
		// The download's container is removed just after its last byte.
		for range 100 {
			if left, _ := dc.ListContainers(ctx, map[string]string{backup.LabelRestic: role}); len(left) == 0 {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if left, _ := dc.ListContainers(ctx, map[string]string{backup.LabelRestic: role}); len(left) != 0 {
			t.Fatalf("restic containers left: %v", left)
		}
	}
}
