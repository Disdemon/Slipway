package sysupdate

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"testing"
	"time"
)

// TestRealSystem looks for and installs updates for real. It changes the
// system it runs on, so CI runs it in containers of old Debian and Ubuntu
// images: see deploy/test-updates.sh.
func TestRealSystem(t *testing.T) {
	if os.Getenv("DOKFORGE_UPDATE_THIS_SYSTEM") != "yes" {
		t.Skip("set DOKFORGE_UPDATE_THIS_SYSTEM=yes in a container that may change")
	}
	ctx := context.Background()
	u := &Updater{Dir: t.TempDir(), Run: Exec, Log: slog.New(slog.NewTextHandler(os.Stderr, nil)), Poll: 100 * time.Millisecond,
		Running: func(context.Context) bool { return false },
		Launch: func(ctx context.Context, path string) error {
			// Its result is in the plan; the process has ended by then.
			_ = Apply(ctx, path, func(ctx context.Context, env []string, out io.Writer, name string, args ...string) error {
				cmd := exec.CommandContext(ctx, name, args...)
				cmd.Env, cmd.Stdout, cmd.Stderr = append(os.Environ(), env...), out, out
				return cmd.Run()
			}, time.Now)
			return nil
		},
	}
	u.Load(ctx)
	if err := u.Check(ctx); err != nil {
		t.Fatal(err)
	}
	before := u.Status()
	security := len(pick(before.GetUpdates(), true, false))
	t.Logf("%s: %d updates, %d of them security fixes", before.GetName(), len(before.GetUpdates()), security)
	if before.GetName() == "" || len(before.GetUpdates()) == 0 || security == 0 {
		t.Fatal("an old image must have updates, and security fixes among them")
	}
	for _, only := range []bool{true, false} {
		if len(pick(u.Status().GetUpdates(), only, false)) == 0 {
			continue
		}
		if err := u.Install(ctx, only, false); err != nil {
			t.Fatal(err)
		}
		if in := wait(t, u); in.GetError() != "" {
			t.Fatalf("install, security only %t: %s\n%s", only, in.GetError(), in.GetOutput())
		}
		// The look that follows an installation is under this lock.
		u.busy.Lock()
		left := len(pick(u.Status().GetUpdates(), only, false))
		u.busy.Unlock()
		for range 600 {
			if left == 0 {
				break
			}
			time.Sleep(100 * time.Millisecond)
			left = len(pick(u.Status().GetUpdates(), only, false))
		}
		if left != 0 {
			t.Fatalf("security only %t: %d updates are left: %v", only, left, u.Status().GetUpdates())
		}
	}
}
