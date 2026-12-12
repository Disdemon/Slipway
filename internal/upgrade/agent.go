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
// binary back if slipd does not confirm the new one in time.
const GuardUnit = "slip-agent-upgrade-guard"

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
	previous := exe + ".previous"
	if err := copyFile(exe, previous); err != nil {
		return fmt.Errorf("keep a copy of the running agent: %w", err)
	}
	m := Marker{From: from, To: to, Binary: exe, Previous: previous, Deadline: time.Now().Add(confirmWithin)}
	if err := writeJSON(filepath.Join(dataDir, markerFile), m); err != nil {
		return err
	}
	// A guard left from an earlier upgrade would block the name.
	_ = exec.CommandContext(ctx, "systemctl", "stop", GuardUnit+".timer").Run()
	_ = exec.CommandContext(ctx, "systemctl", "reset-failed", GuardUnit+".timer", GuardUnit+".service").Run()
	secs := strconv.Itoa(int(confirmWithin / time.Second))
	out, err := exec.CommandContext(ctx, "systemd-run", "--unit="+GuardUnit, "--collect",
		"--description=Slipway agent upgrade guard", "--on-active="+secs+"s", "--timer-property=AccuracySec=1s",
		previous, "upgrade-guard", "--data-dir", dataDir).CombinedOutput()
	if err != nil {
		os.Remove(filepath.Join(dataDir, markerFile))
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
	_ = exec.CommandContext(ctx, "systemctl", "stop", GuardUnit+".timer").Run()
	_ = os.Remove(filepath.Join(dataDir, markerFile))
}

// RollBackNow runs the guard at once, which puts the old agent back and
// restarts it.
func RollBackNow(ctx context.Context) error {
	return exec.CommandContext(ctx, "systemctl", "start", "--no-block", GuardUnit+".service").Run()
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
// restarts the agent.
func Guard(ctx context.Context, dataDir string) (bool, error) {
	m, err := Pending(dataDir)
	if err != nil || m == nil {
		return false, err
	}
	if err := copyFile(m.Previous, m.Binary); err != nil {
		return false, fmt.Errorf("put the old agent back: %w", err)
	}
	_ = os.Remove(filepath.Join(dataDir, markerFile))
	if out, err := exec.CommandContext(ctx, "systemctl", "restart", AgentUnit).CombinedOutput(); err != nil {
		return true, fmt.Errorf("restart the agent: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return true, nil
}
