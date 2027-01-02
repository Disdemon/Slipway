package guard

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/Disdemon/DokForge/internal/docker"
)

func TestReserve(t *testing.T) {
	for _, c := range []struct{ total, want int64 }{
		{0, 0}, {512, 128}, {1024, 256}, {2048, 256}, {4096, 409}, {8192, 819}, {65536, 2048},
	} {
		if got := Reserve(c.total*mib) / mib; got != c.want {
			t.Errorf("of %d MiB: %d kept, want %d", c.total, got, c.want)
		}
	}
}

func TestCeiling(t *testing.T) {
	for _, c := range []struct{ usable, want int64 }{{0, 0}, {768, 720}, {3200, 3000}, {63488, 62464}} {
		if got := Ceiling(c.usable*mib) / mib; got != c.want {
			t.Errorf("of %d MiB: %d for one app, want %d", c.usable, got, c.want)
		}
	}
}

type fakeInfo struct {
	info docker.Info
	err  error
}

func (f *fakeInfo) Info(context.Context) (docker.Info, error) { return f.info, f.err }

func TestApps(t *testing.T) {
	good := docker.Info{MemTotal: 4096 * mib, CgroupDriver: "systemd", CgroupVersion: "2"}
	d := &fakeInfo{info: good, err: errors.New("not up yet")}
	var ran []string
	var fail error
	apps := func() *Apps {
		return &Apps{Docker: d, Log: slog.New(slog.DiscardHandler), Run: func(_ context.Context, name string, args ...string) error {
			ran = append(ran, name+" "+strings.Join(args, " "))
			return fail
		}}
	}
	a := apps()
	if p := a.Parent(t.Context()); p != "" || len(ran) != 0 {
		t.Fatalf("without Docker: %q %v", p, ran)
	}
	d.err = nil
	for range 2 {
		if p := a.Parent(t.Context()); p != Slice {
			t.Fatalf("parent %q", p)
		}
	}
	if len(ran) != 1 || ran[0] != "systemctl set-property --runtime dokforge.slice MemoryMax=3865470567" {
		t.Errorf("ran %q", ran)
	}
	if c := apps().Ceiling(t.Context()); c != 3623878657 {
		t.Errorf("ceiling %d", c)
	}
	fail = errors.New("no systemd")
	if a := apps(); a.Parent(t.Context()) != "" || a.Ceiling(t.Context()) != 0 {
		t.Errorf("a slice that was not made is used: %q, ceiling %d", a.Parent(t.Context()), a.Ceiling(t.Context()))
	}
	ran = nil
	for _, info := range []docker.Info{{MemTotal: 1, CgroupDriver: "cgroupfs", CgroupVersion: "2"}, {MemTotal: 1, CgroupDriver: "systemd", CgroupVersion: "1"}} {
		d.info = info
		if p := apps().Parent(t.Context()); p != "" || len(ran) != 0 {
			t.Errorf("%+v: %q %v", info, p, ran)
		}
	}
}
