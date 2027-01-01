package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/sysupdate"
)

// newUpdater looks after this machine's own updates.
func newUpdater(dataDir string, logger *slog.Logger) *sysupdate.Updater {
	u := &sysupdate.Updater{Dir: dataDir, Run: sysupdate.Exec, Log: logger,
		Running: func(ctx context.Context) bool {
			return exec.CommandContext(ctx, "systemctl", "is-active", "--quiet", sysupdate.Unit+".service").Run() == nil
		},
		Launch: func(ctx context.Context, plan string) error {
			exe, err := os.Executable()
			if err != nil {
				return err
			}
			// A unit left over from an earlier installation would block the name.
			_ = exec.CommandContext(ctx, "systemctl", "reset-failed", sysupdate.Unit+".service").Run()
			out, err := exec.CommandContext(ctx, "systemd-run", "--unit="+sysupdate.Unit, "--collect",
				"--description=DokForge: install system updates", exe, "install-updates", plan).CombinedOutput()
			if err != nil {
				return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
			}
			return nil
		},
	}
	if os.Getenv("INVOCATION_ID") == "" {
		u.Ready = "the agent does not run under systemd, so it cannot do this; run the install command on that server again"
	} else if _, err := exec.LookPath("systemd-run"); err != nil {
		u.Ready = "the server has no systemd-run, so DokForge cannot do this"
	} else if os.Geteuid() != 0 {
		u.Ready = "the agent does not run as root, so it cannot do this"
	}
	return u
}

// systemRequest answers dokd's requests about this machine.
func systemRequest(ctx context.Context, u *sysupdate.Updater, req *agentv1.WatchRequestsResponse) *agentv1.ReplyRequest {
	var err error
	switch {
	case req.GetCheckSystem() != nil:
		err = u.Check(ctx)
	case req.GetInstallUpdates() != nil:
		in := req.GetInstallUpdates()
		err = u.Install(ctx, in.GetSecurityOnly(), in.GetDocker())
	default:
		err = u.Restart(ctx)
	}
	if err != nil {
		return &agentv1.ReplyRequest{Error: err.Error()}
	}
	return &agentv1.ReplyRequest{Reply: &agentv1.ReplyRequest_System{System: u.Status()}}
}

// installUpdates is `dok-agent install-updates`, which runs in a unit of its
// own.
func installUpdates(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return errors.New("install-updates needs the path of a plan")
	}
	return sysupdate.Apply(ctx, args[0], func(ctx context.Context, env []string, out io.Writer, name string, args ...string) error {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Env, cmd.Stdout, cmd.Stderr = append(os.Environ(), env...), out, out
		return cmd.Run()
	}, time.Now)
}
