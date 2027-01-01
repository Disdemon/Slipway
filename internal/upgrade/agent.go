package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// GuardUnit is the systemd timer and service that put an agent's old
// binary back if slipd does not confirm the new one in time. They are gone
// after a reboot, and BootUnit does the same then.
const GuardUnit = "slip-agent-upgrade-guard"

// BootUnit runs the guard when the server comes up with an upgrade that nobody
// confirmed. It is there only while one waits. It has a name of its own, as
// older agents make GuardUnit anew for each upgrade, which systemd refuses for
// a unit that has a file.
const BootUnit = "slip-agent-upgrade-boot"

// AgentUnit is slip-agent's own systemd unit.
const AgentUnit = "slip-agent"

// markerFile, in the agent's data directory, says an upgrade waits for
// slipd to confirm it.
const markerFile = "upgrade.json"

// Marker is written before an agent replaces its binary.
type Marker struct {
	From     string    `json:"from"`
	To       string    `json:"to"`
	Binary   string    `json:"binary"`
	Previous string    `json:"previous"`
	Deadline time.Time `json:"deadline"`
}

// AgentReady says why this agent cannot replace its own binary, or "" if it
// can: it must run under systemd, as install.sh sets it up.
func AgentReady() string {
	if os.Getenv("INVOCATION_ID") == "" {
		return "the agent does not run under systemd; run the install command on that server again to upgrade it"
	}
	if _, err := exec.LookPath("systemd-run"); err != nil {
		return "the server has no systemd-run; run the install command on it again to upgrade it"
	}
	return ""
}

// InstallAgent puts the checked binary at newPath in place of the running
// agent, after arranging for the old one to come back unless Confirm is
// called within confirmWithin. The caller exits next, so systemd starts the
// new binary.
func InstallAgent(ctx context.Context, dataDir, from, to, newPath string, confirmWithin time.Duration) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return err
	}
	return installAgent(ctx, exe, dataDir, from, to, newPath, confirmWithin)
}

// command runs a program and returns what it printed. Tests replace it.
var command = func(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

func installAgent(ctx context.Context, exe, dataDir, from, to, newPath string, confirmWithin time.Duration) error {
	previous := exe + ".previous"
	if err := copyFile(exe, previous); err != nil {
		return fmt.Errorf("keep a copy of the running agent: %w", err)
	}
	m := Marker{From: from, To: to, Binary: exe, Previous: previous, Deadline: time.Now().Add(confirmWithin)}
	if err := writeJSON(filepath.Join(dataDir, markerFile), m); err != nil {
		return err
	}
	if err := installBootUnit(ctx, m, dataDir, confirmWithin); err != nil {
		Confirm(ctx, dataDir)
		return fmt.Errorf("set up the rollback after a restart of the server: %w", err)
	}
	// A guard left from an earlier upgrade would block the name.
	_, _ = command(ctx, "systemctl", "stop", GuardUnit+".timer")
	_, _ = command(ctx, "systemctl", "reset-failed", GuardUnit+".timer", GuardUnit+".service")
	secs := strconv.Itoa(int(confirmWithin / time.Second))
	out, err := command(ctx, "systemd-run", "--unit="+GuardUnit, "--collect",
		"--description=Slipway agent upgrade guard", "--on-active="+secs+"s", "--timer-property=AccuracySec=1s",
		previous, "upgrade-guard", "--data-dir", dataDir)
	if err != nil {
		Confirm(ctx, dataDir)
		return fmt.Errorf("set up the rollback timer: %w: %s", err, strings.TrimSpace(string(out)))
	}
	if err := copyFile(newPath, exe); err != nil {
		Confirm(ctx, dataDir)
		return fmt.Errorf("install the new agent: %w", err)
	}
	return nil
}

// Confirm keeps the new agent: the guard is stopped and the marker removed.
func Confirm(ctx context.Context, dataDir string) {
	_ = os.Remove(filepath.Join(dataDir, markerFile))
	_, _ = command(ctx, "systemctl", "stop", GuardUnit+".timer")
	if _, err := os.Stat(unitPath(BootUnit)); err == nil {
		_, _ = command(ctx, "systemctl", "stop", BootUnit+".service")
		dropBootUnit(ctx)
	}
}

// installBootUnit has the old agent watch the new one after a reboot too. The
// time to confirm starts again then, as slipd may have been away as well.
func installBootUnit(ctx context.Context, m Marker, dataDir string, confirmWithin time.Duration) error {
	marker := filepath.Join(dataDir, markerFile)
	body := `# Written by Slipway for the upgrade to ` + m.To + `, and removed after it.
[Unit]
Description=Slipway agent upgrade guard, after a restart of the server
ConditionPathExists=` + strings.ReplaceAll(marker, "%", "%%") + `

[Service]
ExecStart=` + unitArg(m.Previous) + ` upgrade-guard --data-dir ` + unitArg(dataDir) + ` --wait ` + confirmWithin.String() + `

[Install]
WantedBy=multi-user.target
`
	if err := os.WriteFile(unitPath(BootUnit), []byte(body), 0o644); err != nil {
		return err
	}
	for _, args := range [][]string{{"daemon-reload"}, {"enable", BootUnit + ".service"}} {
		if out, err := command(ctx, "systemctl", args...); err != nil {
			return fmt.Errorf("systemctl %s: %w: %s", args[0], err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

func dropBootUnit(ctx context.Context) {
	_, _ = command(ctx, "systemctl", "disable", BootUnit+".service")
	_ = os.Remove(unitPath(BootUnit))
	_, _ = command(ctx, "systemctl", "daemon-reload")
}

// RollBackNow runs the guard at once, which puts the old agent back and
// restarts it.
func RollBackNow(ctx context.Context, dataDir string) error {
	if _, err := command(ctx, "systemctl", "start", "--no-block", GuardUnit+".service"); err == nil {
		return nil
	}
	// The server was restarted since, and the unit is gone.
	m, err := Pending(dataDir)
	if err != nil {
		return err
	}
	if m == nil {
		return errors.New("there is no upgrade to go back from")
	}
	if out, err := command(ctx, "systemd-run", "--collect", "--description=Slipway agent upgrade guard",
		m.Previous, "upgrade-guard", "--data-dir", dataDir); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Pending returns the upgrade waiting for confirmation, if there is one.
func Pending(dataDir string) (*Marker, error) {
	data, err := os.ReadFile(filepath.Join(dataDir, markerFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m Marker
	return &m, json.Unmarshal(data, &m)
}

// Guard is what the guard unit runs, as the old binary: unless the upgrade
// was confirmed, it puts itself back in place of the new agent and
// restarts the agent. It waits first, for as long as slipd has to confirm.
func Guard(ctx context.Context, dataDir string, wait time.Duration) (bool, error) {
	if sleep(ctx, wait) != nil {
		// Confirm stops the unit. So does a reboot, and then it starts again.
		return false, nil
	}
	m, err := Pending(dataDir)
	if err != nil || m == nil {
		return false, err
	}
	if err := copyFile(m.Previous, m.Binary); err != nil {
		return false, fmt.Errorf("put the old agent back: %w", err)
	}
	_ = os.Remove(filepath.Join(dataDir, markerFile))
	// Not stopped: it may be what runs this.
	dropBootUnit(ctx)
	if out, err := command(ctx, "systemctl", "restart", AgentUnit); err != nil {
		return true, fmt.Errorf("restart the agent: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return true, nil
}
