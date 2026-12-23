package reconcile

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/Disdemon/Slipway/internal/docker"
	"github.com/Disdemon/Slipway/internal/workload"
)

func TestContainerConfigFiles(t *testing.T) {
	w := &Workloads{NodeID: "n1"}
	cfg := w.containerConfig(workload.Spec{Name: "web", Image: "app:1", Env: map[string]string{"A": "1", "CONF": "x"},
		Files: []workload.File{{Path: "/etc/app.conf", Variable: "CONF"}}}, "app:1", "h")
	if !slices.Equal(cfg.Env, []string{"A=1"}) || !slices.Equal(cfg.Files, []docker.File{{Path: "/etc/app.conf", Content: "x"}}) {
		t.Errorf("env %v, files %v", cfg.Env, cfg.Files)
	}
}

// TestFilesInRealDocker runs when SLIPWAY_DOCKER_TESTS=1, as CI sets.
func TestFilesInRealDocker(t *testing.T) {
	if os.Getenv("SLIPWAY_DOCKER_TESTS") != "1" {
		t.Skip("set SLIPWAY_DOCKER_TESTS=1 to run against the local Docker daemon")
	}
	client, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	id := "files-" + hex.EncodeToString(b)
	var desired Desired
	w := &Workloads{Runtime: client, NodeID: id, Desired: func() Desired { return desired },
		Log: slog.New(slog.NewTextHandler(os.Stderr, nil)), StopTimeout: time.Second, PullTimeout: 2 * time.Minute}
	list := func() []docker.Container {
		t.Helper()
		cs, err := client.ListContainers(context.Background(), map[string]string{LabelNode: id})
		if err != nil {
			t.Fatal(err)
		}
		return cs
	}
	t.Cleanup(func() {
		for _, c := range list() {
			_ = client.RemoveContainer(context.Background(), c.ID)
		}
		_ = client.RemoveVolume(context.Background(), workload.DockerVolumeName(id))
	})
	for _, content := range []string{"first", "second"} {
		desired = Desired{Known: true, Generation: 1, Workloads: []workload.Spec{{
			Name: id, Image: "busybox:1.37", Command: []string{"sleep", "300"},
			Env:     map[string]string{"CONF": content},
			Volumes: []workload.Volume{{Name: id, Path: "/data"}},
			Files: []workload.File{{Path: "/etc/new/dir/app.conf", Variable: "CONF"}, {Path: "/tmp/app.conf", Variable: "CONF"},
				{Path: "/data/app.conf", Variable: "CONF"}},
		}}}
		if err := w.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
		cs := list()
		if len(cs) != 1 {
			t.Fatalf("%d containers, want 1", len(cs))
		}
		// As another user, so the file and its new directories must be
		// readable by everyone; and /tmp must keep its mode.
		var out, stderr bytes.Buffer
		code, err := client.Exec(ctx, cs[0].ID, []string{"su", "-s", "/bin/sh", "nobody", "-c",
			"cat /etc/new/dir/app.conf /tmp/app.conf /data/app.conf; stat -c :%a /tmp; echo ${CONF-unset}"}, nil, &out, &stderr)
		if err != nil || code != 0 {
			t.Fatalf("exit %d, %v: %s", code, err, stderr.String())
		}
		if want := content + content + content + ":1777\nunset\n"; out.String() != want {
			t.Errorf("got %q, want %q", out.String(), want)
		}
	}
}
