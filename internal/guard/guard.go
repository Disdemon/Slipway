// Package guard keeps memory back for the system and Slipway: every app and
// database on a server runs in one systemd slice, which may not use all of
// the server's memory. See docs/adr/0057-protecting-the-server.md.
package guard

import (
	"context"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/Disdemon/Slipway/internal/docker"
)

// Slice is the systemd slice apps run in.
const Slice = "slipway.slice"

const mib = 1 << 20

// Reserve is how much of a server's memory apps may not use: a tenth, at
// least 256 MiB and at most 2 GiB, but never more than a quarter.
func Reserve(total int64) int64 {
	return min(max(total/10, 256*mib), 2048*mib, total/4)
}

// Usable is how much memory a server's apps may use together.
func Usable(total int64) int64 { return max(total-Reserve(total), 0) }

// Apps sets up the slice when the first container needs it.
type Apps struct {
	Docker interface {
		Info(ctx context.Context) (docker.Info, error)
	}
	Log *slog.Logger
	// Run runs a command; exec by default.
	Run func(ctx context.Context, name string, args ...string) error

	mu     sync.Mutex
	done   bool
	parent string
	total  int64
}

// MemTotal returns the server's memory, or 0 while Docker does not answer.
func (a *Apps) MemTotal(ctx context.Context) int64 {
	a.Parent(ctx)
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.total
}

// Parent returns the cgroup parent for an app's container: the slice, with
// its limit set, or "" where that cannot be done. Only Docker's systemd
// driver on cgroup v2 can put containers in a slice; elsewhere apps run as
// before, and the kernel still kills them before Slipway.
func (a *Apps) Parent(ctx context.Context) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.done {
		return a.parent
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	info, err := a.Docker.Info(ctx)
	if err != nil {
		return "" // Docker does not answer: ask again for the next container
	}
	a.done, a.total = true, info.MemTotal
	if info.CgroupDriver != "systemd" || info.CgroupVersion != "2" || info.MemTotal <= 0 {
		a.Log.Info("no memory is kept back for the system: Docker does not use systemd's cgroups v2",
			"cgroup_driver", info.CgroupDriver, "cgroup_version", info.CgroupVersion)
		return ""
	}
	run := a.Run
	if run == nil {
		run = command
	}
	// Not kept across a reboot: the agent sets it again when it starts,
	// from the memory the server then has.
	usable := Usable(info.MemTotal)
	if err := run(ctx, "systemctl", "set-property", "--runtime", Slice, fmt.Sprintf("MemoryMax=%d", usable)); err != nil {
		a.Log.Warn("no memory is kept back for the system", "err", err)
		return ""
	}
	a.Log.Info("memory kept back for the system", "apps_may_use", usable, "of", info.MemTotal)
	a.parent = Slice
	return a.parent
}

func command(ctx context.Context, name string, args ...string) error {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}
