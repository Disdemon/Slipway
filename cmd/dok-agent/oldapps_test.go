package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/backup"
	"github.com/Disdemon/DokForge/internal/beside"
	"github.com/Disdemon/DokForge/internal/docker"
)

type fakeOldDocker struct {
	beside.Docker
	left []string
}

func (d *fakeOldDocker) DisconnectNetwork(_ context.Context, network, container string) error {
	d.left = append(d.left, container+" "+network)
	return nil
}

// fakeExec says whether a copy runs in a container.
type fakeExec struct {
	backup.Docker
	copies bool
}

func (d *fakeExec) Exec(context.Context, string, []string, []string, io.Writer, io.Writer) (int, error) {
	if d.copies {
		return 0, nil
	}
	return 1, nil
}

// A database does not stay on the other platform's network when dokd forgets
// it there, and not while it still copies.
func TestLeavesTheOldNetwork(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	d, x := &fakeOldDocker{}, &fakeExec{copies: true}
	start := func() *oldApps {
		m, err := beside.New("dokploy", d, "n1", filepath.Join(dir, "beside.json"), slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		return &oldApps{manager: m, backups: &backup.Runner{Docker: x, TempDir: dir}}
	}
	began := time.Now()
	o := start()
	if err := o.note(func(all []reached) []reached {
		return append(all, reached{Container: "db", Network: "dokploy-network", Since: began})
	}); err != nil {
		t.Fatal(err)
	}
	// The agent restarted too.
	o = start()
	o.sweep(ctx, began.Add(time.Minute))
	o.sweep(ctx, began.Add(time.Hour))
	if len(d.left) != 0 {
		t.Fatalf("left during a copy: %v", d.left)
	}
	x.copies = false
	o.sweep(ctx, began.Add(time.Minute))
	if len(d.left) != 0 {
		t.Fatalf("left before the copy could begin: %v", d.left)
	}
	o.sweep(ctx, began.Add(time.Hour))
	start().sweep(ctx, began.Add(time.Hour))
	if !slices.Equal(d.left, []string{"db dokploy-network"}) {
		t.Errorf("left %v", d.left)
	}
}

func TestLeftThere(t *testing.T) {
	old := map[string]docker.Mount{
		"/data": {Type: "volume", Source: "app-data"}, "/etc/app": {Type: "bind", Source: "/srv/app"}, "/cache": {Type: "volume", Source: "app-cache"},
		"/var/run/docker.sock": {Type: "bind", Source: "/var/run/docker.sock"}, "/etc/localtime": {Type: "bind", Source: "/etc/localtime"},
	}
	got := strings.Join(leftThere(old, []*agentv1.OldFolder{{Path: "/data", Volume: "v"}}), ", ")
	if got != "/cache (volume app-cache on the server), /etc/app (folder /srv/app on the server)" {
		t.Error(got)
	}
}

// A database's own files are copied only while nothing writes to them.
func TestNoCopyOfADatabaseThatRuns(t *testing.T) {
	d := &listedDocker{list: []docker.Container{{ID: "c", State: "running", Labels: map[string]string{"com.docker.swarm.service.name": "vectors"}}}}
	if err := json.Unmarshal([]byte(`[{"Type":"volume","Name":"vectors-data","Destination":"/var/lib/postgresql/data"},{"Type":"volume","Name":"notes","Destination":"/notes"}]`), &d.list[0].Mounts); err != nil {
		t.Fatal(err)
	}
	m, err := beside.New("dokploy", d, "n1", filepath.Join(t.TempDir(), "beside.json"), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	o := &oldApps{manager: m, backups: &backup.Runner{TempDir: t.TempDir()}}
	_, err = o.copyFiles(t.Context(), beside.App{Name: "vectors"}, &agentv1.OldAppRequest{Workload: "w", Folders: []*agentv1.OldFolder{{Path: "/var/lib/postgresql/data", Volume: "v"}}})
	if err == nil || !strings.Contains(err.Error(), "Stop it at Dokploy") {
		t.Errorf("copied a database that runs: %v", err)
	}
	for at, want := range map[string]bool{"/var/lib/postgresql": true, "/data/db/": true, "/data": false, "/var/lib/mysql-files": false} {
		if got := databaseFolder([]*agentv1.OldFolder{{Path: at}}) != ""; got != want {
			t.Errorf("%s: %v", at, got)
		}
	}
}

// A single file does not keep the other folders from being copied.
func TestASingleFileIsToldOf(t *testing.T) {
	file := filepath.Join(t.TempDir(), "settings")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	d := &listedDocker{list: []docker.Container{{ID: "c", State: "exited", Labels: map[string]string{"com.docker.swarm.service.name": "app"}}}}
	if err := json.Unmarshal([]byte(`[{"Type":"bind","Source":"`+file+`","Destination":"/settings"}]`), &d.list[0].Mounts); err != nil {
		t.Fatal(err)
	}
	m, err := beside.New("dokploy", d, "n1", filepath.Join(t.TempDir(), "beside.json"), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	o := &oldApps{manager: m, backups: &backup.Runner{TempDir: t.TempDir()}}
	_, err = o.copyFiles(t.Context(), beside.App{Name: "app"}, &agentv1.OldAppRequest{Workload: "w", Folders: []*agentv1.OldFolder{{Path: "/settings", Volume: "v"}}})
	if err == nil || !strings.Contains(err.Error(), "single file") {
		t.Errorf("%v", err)
	}
}

// What an earlier copy took is from before the app was stopped. A move that
// took it for its own would lose what was saved since.
func TestAnEarlierCopyIsNotTakenForTheNewOne(t *testing.T) {
	shop := func(service, state string) docker.Container {
		c := docker.Container{ID: service, Names: []string{"/shop-" + service + "-1"}, State: state, Labels: map[string]string{"com.docker.compose.project": "shop", "com.docker.compose.service": service}}
		if err := json.Unmarshal([]byte(`[{"Type":"volume","Name":"uploads","Destination":"/uploads"}]`), &c.Mounts); err != nil {
			t.Fatal(err)
		}
		return c
	}
	d := &listedDocker{list: []docker.Container{shop("web", "exited"), shop("worker", "running")}}
	m, err := beside.New("dokploy", d, "n1", filepath.Join(t.TempDir(), "beside.json"), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	o := &oldApps{manager: m, backups: &backup.Runner{TempDir: t.TempDir()}, copies: map[string]*agentv1.OldAppReply{"w": {State: "running"}}}
	rep, err := o.copyFiles(t.Context(), beside.App{Name: "shop", Part: "web"}, &agentv1.OldAppRequest{Workload: "w", Folders: []*agentv1.OldFolder{{Path: "/uploads", Volume: "v"}}})
	if err == nil || !strings.Contains(err.Error(), "an earlier copy") {
		t.Errorf("%v %v", rep, err)
	}
	// Another app that runs has the same files, and is named.
	if on, err := o.user(t.Context(), []backup.OldFolder{{From: docker.Mount{Type: "volume", Source: "uploads"}}}); err != nil || on != "shop-worker-1" {
		t.Errorf("%q %v", on, err)
	}
}

// listedDocker has containers.
type listedDocker struct {
	beside.Docker
	list []docker.Container
}

func (d *listedDocker) ListAllContainers(context.Context) ([]docker.Container, error) {
	return slices.Clone(d.list), nil
}
