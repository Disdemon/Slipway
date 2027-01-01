package main

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/backup"
	"github.com/Disdemon/Slipway/internal/beside"
	"github.com/Disdemon/Slipway/internal/docker"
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

// A database does not stay on the other platform's network when slipd forgets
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
