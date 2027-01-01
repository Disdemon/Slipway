package backup

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/reconcile"
)

// TestVolumesInDocker backs up a container's volumes and restores them the
// way an agent does, in Docker, and checks that the files, their owners and
// modes, and links come back and that files made since are gone. It runs
// only with DOKFORGE_DOCKER_TESTS=1, as in CI.
func TestVolumesInDocker(t *testing.T) {
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1 to back up volumes in Docker")
	}
	dc, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := dc.PullImage(ctx, HelperImage); err != nil {
		t.Fatal(err)
	}
	const wl = "dokforge-test-volumes"
	vols := []*agentv1.BackupVolume{{Name: "data", Volume: wl + "-data"}, {Name: "uploads", Volume: wl + "-uploads"}}
	id, err := dc.CreateContainer(ctx, wl, docker.ContainerConfig{
		Image:  HelperImage,
		Cmd:    []string{"sleep", "3600"},
		Labels: map[string]string{reconcile.LabelWorkload: wl},
		HostConfig: docker.HostConfig{Mounts: []docker.Mount{
			{Type: "volume", Source: vols[0].Volume, Target: "/data"},
			{Type: "volume", Source: vols[1].Volume, Target: "/uploads"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Another service that uses the same files, and counts its starts.
	other, err := dc.CreateContainer(ctx, wl+"-other", docker.ContainerConfig{
		Image:      HelperImage,
		Cmd:        []string{"sh", "-c", "echo x >>/starts; exec sleep 3600"},
		Labels:     map[string]string{reconcile.LabelWorkload: wl + "-other", reconcile.LabelManaged: "true"},
		HostConfig: docker.HostConfig{Mounts: []docker.Mount{{Type: "volume", Source: vols[1].Volume, Target: "/shared"}}},
	})
	if err != nil {
		_ = dc.RemoveContainer(ctx, id)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		_ = dc.RemoveContainer(ctx, id)
		_ = dc.RemoveContainer(ctx, other)
		for _, v := range vols {
			_ = dc.RemoveVolume(ctx, v.Volume)
		}
	})
	for _, c := range []string{id, other} {
		if err := dc.StartContainer(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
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
		ln /data/sub/a.txt /data/hard && ln -s sub/a.txt /data/sym && echo up > /uploads/u`)
	state := `stat -c '%n %u:%g %a %h' /data/sub/a.txt && readlink /data/sym && cat /data/hard /uploads/u && ls /data`
	want := sh(state)

	var mu sync.Mutex
	objects := map[string][]byte{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPut {
			objects[r.URL.Path], _ = io.ReadAll(r.Body)
			return
		}
		w.Write(objects[r.URL.Path])
	}))
	defer srv.Close()
	run := func(job *agentv1.Backup) *agentv1.BackupStatus {
		t.Helper()
		ds := &agentv1.DesiredState{Backups: []*agentv1.Backup{job}}
		r := &Runner{
			Docker:  dc,
			Current: func() *agentv1.DesiredState { return ds },
			Changed: func() <-chan struct{} { return make(chan struct{}) },
			URL: func(_ context.Context, _ string, number uint64) (string, error) {
				return fmt.Sprintf("%s/obj/%d", srv.URL, min(number, 1)), nil
			},
			Upload: func(_ context.Context, _ string, number uint64, _ int64) (*agentv1.GetBackupURLResponse, error) {
				return &agentv1.GetBackupURLResponse{Url: fmt.Sprintf("%s/obj/%d", srv.URL, number)}, nil
			},
			TempDir: t.TempDir(),
			Log:     slog.Default(),
			Pauses:  &reconcile.Pauses{},
		}
		for r.Pass(ctx) {
		}
		return r.Statuses()[0]
	}
	running := func() bool {
		list, err := dc.ListContainers(ctx, map[string]string{reconcile.LabelWorkload: wl})
		return err == nil && len(list) == 1 && list[0].State == "running"
	}

	st := run(&agentv1.Backup{Workload: wl, Number: 1, Engine: EngineVolumes, Kind: agentv1.BackupKind_BACKUP_KIND_BACKUP, Stop: true, Volumes: vols})
	if st.GetState() != agentv1.BackupState_BACKUP_STATE_SUCCEEDED || len(objects["/obj/1"]) == 0 {
		t.Fatalf("backup %v", st)
	}
	if !running() {
		t.Fatal("not running again after the backup")
	}

	sh(`rm -rf /data/sub /data/sym && echo new > /data/extra && echo changed > /uploads/u`)
	st = run(&agentv1.Backup{Workload: wl, Number: 2, Engine: EngineVolumes, Kind: agentv1.BackupKind_BACKUP_KIND_RESTORE, Volumes: vols})
	if st.GetState() != agentv1.BackupState_BACKUP_STATE_SUCCEEDED {
		t.Fatalf("restore %v", st)
	}
	if !running() {
		t.Fatal("not running again after the restore")
	}
	if got := sh(state); got != want {
		t.Fatalf("after the restore:\n%s\nwant:\n%s", got, want)
	}
	var out, errOut bytes.Buffer
	if code, err := dc.Exec(ctx, other, []string{"sh", "-c", "cat /starts /shared/u"}, nil, &out, &errOut); err != nil || code != 0 || out.String() != "x\nx\nx\nup\n" {
		t.Fatalf("the service that shares the volume was not stopped for the backup and the restore: %q, exit %d, %v %s", out.String(), code, err, errOut.String())
	}
	if helpers, _ := dc.ListContainers(ctx, map[string]string{LabelHelper: wl}); len(helpers) != 0 {
		t.Fatalf("helpers left: %v", helpers)
	}
}
