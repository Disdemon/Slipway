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

	"github.com/Disdemon/DokForge/internal/docker"
	"github.com/Disdemon/DokForge/internal/workload"
)

func TestContainerConfigFiles(t *testing.T) {
	w := &Workloads{NodeID: "n1"}
	cfg := w.containerConfig(workload.Spec{Name: "web", Image: "app:1", Env: map[string]string{"A": "1", "CONF": "x"},
		Files: []workload.File{{Path: "/etc/app.conf", Variable: "CONF"}}}, "app:1", "h")
	if !slices.Equal(cfg.Env, []string{"A=1"}) || !slices.Equal(cfg.Files, []docker.File{{Path: "/etc/app.conf", Content: "x"}}) {
		t.Errorf("env %v, files %v", cfg.Env, cfg.Files)
	}
}

func TestContainerConfigSettings(t *testing.T) {
	w := &Workloads{NodeID: "n1"}
	cfg := w.containerConfig(workload.Spec{Name: "web", Image: "app:1", Container: &workload.Container{WorkDir: "/app", Hostname: "mail",
		Hosts: map[string]string{"b": "10.0.0.5", "a": workload.HostGateway}, Limits: map[string]workload.Limit{"nofile": {Soft: 1, Hard: 2}},
		NoNewPrivileges: true, DropCapabilities: []string{"ALL"}, KeepCapabilities: []string{"CHOWN"}}}, "app:1", "h")
	h := cfg.HostConfig
	if cfg.WorkingDir != "/app" || cfg.Hostname != "mail" || !slices.Equal(h.ExtraHosts, []string{"a:host-gateway", "b:10.0.0.5"}) ||
		len(h.Ulimits) != 1 || h.Ulimits[0] != (docker.Ulimit{Name: "nofile", Soft: 1, Hard: 2}) || !slices.Equal(h.SecurityOpt, []string{"no-new-privileges:true"}) ||
		!slices.Equal(h.CapDrop, []string{"ALL"}) || !slices.Equal(h.CapAdd, []string{"CHOWN"}) {
		t.Errorf("%+v %+v", cfg, h)
	}
}

// TestFilesInRealDocker runs when DOKFORGE_DOCKER_TESTS=1, as CI sets.
func TestFilesInRealDocker(t *testing.T) {
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1 to run against the local Docker daemon")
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

// TestContainerSettingsInRealDocker runs when DOKFORGE_DOCKER_TESTS=1.
func TestContainerSettingsInRealDocker(t *testing.T) {
	if os.Getenv("DOKFORGE_DOCKER_TESTS") != "1" {
		t.Skip("set DOKFORGE_DOCKER_TESTS=1 to run against the local Docker daemon")
	}
	client, err := docker.NewFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	id := "settings-" + hex.EncodeToString(b)
	desired := Desired{Known: true, Generation: 1, Workloads: []workload.Spec{{
		Name: id, Image: "busybox:1.37", Command: []string{"sleep", "300"},
		Container: &workload.Container{WorkDir: "/srv/app", Hostname: "mail.example.com",
			Hosts:  map[string]string{"ldap": "10.0.0.5", "host.docker.internal": workload.HostGateway},
			Limits: map[string]workload.Limit{"nofile": {Soft: 1234, Hard: 4321}}, NoNewPrivileges: true,
			DropCapabilities: []string{"ALL"}, KeepCapabilities: []string{"CHOWN", "SETUID"}},
	}}}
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
	})
	if err := w.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	cs := list()
	if len(cs) != 1 {
		t.Fatalf("%d containers, want 1", len(cs))
	}
	var out, stderr bytes.Buffer
	code, err := client.Exec(ctx, cs[0].ID, []string{"sh", "-c",
		`pwd; hostname; awk '$2 == "ldap" {print $1}' /etc/hosts; grep -c host.docker.internal /etc/hosts; ` +
			`awk '/open files/ {print $4, $5}' /proc/1/limits; awk '/^(CapEff|NoNewPrivs)/ {print $2}' /proc/1/status`}, nil, &out, &stderr)
	if err != nil || code != 0 {
		t.Fatalf("exit %d, %v: %s", code, err, stderr.String())
	}
	// 0x81 is CHOWN and SETUID.
	if want := "/srv/app\nmail.example.com\n10.0.0.5\n1\n1234 4321\n0000000000000081\n1\n"; out.String() != want {
		t.Errorf("got %q, want %q", out.String(), want)
	}
	// They are the same the next time: nothing is replaced.
	if err := w.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if again := list(); len(again) != 1 || again[0].ID != cs[0].ID {
		t.Errorf("replaced: %v", again)
	}
}
