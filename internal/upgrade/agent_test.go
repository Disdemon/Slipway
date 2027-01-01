package upgrade

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// An agent's upgrade that nobody confirms is taken back, also when the server
// was restarted since and the timer is gone.
func TestAgentGuard(t *testing.T) {
	ctx := context.Background()
	realUnits, realCommand := unitDir, command
	t.Cleanup(func() { unitDir, command = realUnits, realCommand })

	var calls []string
	lost := false // the server was restarted, and units without a file are gone
	command = func(_ context.Context, name string, args ...string) ([]byte, error) {
		call := name + " " + strings.Join(args, " ")
		calls = append(calls, call)
		if lost && strings.HasPrefix(call, "systemctl start") {
			return []byte("Unit not found."), errors.New("exit status 5")
		}
		return nil, nil
	}
	called := func(prefix string) bool {
		for _, c := range calls {
			if strings.HasPrefix(c, prefix) {
				return true
			}
		}
		return false
	}
	install := func() (exe, data string) {
		t.Helper()
		calls, lost = nil, false
		unitDir, data = t.TempDir(), t.TempDir()
		exe = filepath.Join(t.TempDir(), "slip-agent")
		if err := errors.Join(os.WriteFile(exe, []byte("v1"), 0o755), os.WriteFile(exe+".new", []byte("v2"), 0o755)); err != nil {
			t.Fatal(err)
		}
		if err := installAgent(ctx, exe, data, "v1", "v2", exe+".new", 7*time.Minute); err != nil {
			t.Fatal(err)
		}
		if got := read(exe); got != "v2" {
			t.Fatalf("installed %q", got)
		}
		return exe, data
	}

	exe, data := install()
	unit := read(unitPath(BootUnit))
	if !strings.Contains(unit, "upgrade-guard --data-dir "+unitArg(data)+" --wait 7m0s\n") || !strings.Contains(unit, unitArg(exe+".previous")) ||
		!called("systemctl enable "+BootUnit) || !called("systemd-run --unit="+GuardUnit) {
		t.Errorf("unit:\n%s\ncalls: %q", unit, calls)
	}
	Confirm(ctx, data)
	if m, err := Pending(data); m != nil || err != nil || read(unitPath(BootUnit)) != "" || !called("systemctl disable "+BootUnit) {
		t.Errorf("confirmed: %+v %v, calls %q", m, err, calls)
	}
	if rolled, err := Guard(ctx, data, 0); rolled || err != nil || read(exe) != "v2" {
		t.Errorf("took back a confirmed agent: %v %v", rolled, err)
	}

	// Nobody confirmed it.
	exe, data = install()
	if rolled, err := Guard(ctx, data, time.Millisecond); !rolled || err != nil || read(exe) != "v1" {
		t.Errorf("rolled back %v, %v, to %q", rolled, err, read(exe))
	}
	if read(unitPath(BootUnit)) != "" || !called("systemctl restart "+AgentUnit) || called("systemctl stop "+BootUnit) {
		t.Errorf("calls %q", calls)
	}

	// Stopped while it waits: that says nothing of the agent.
	exe, data = install()
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if rolled, err := Guard(stopped, data, time.Hour); rolled || err != nil || read(exe) != "v2" {
		t.Errorf("stopped: %v %v %q", rolled, err, read(exe))
	}

	// slipd asks to go back after a restart of the server.
	lost = true
	if err := RollBackNow(ctx, data); err != nil || !called("systemd-run --collect --description=Slipway agent upgrade guard "+exe+".previous upgrade-guard") {
		t.Errorf("go back now: %v, calls %q", err, calls)
	}
	Confirm(ctx, data)
	if err := RollBackNow(ctx, data); err == nil {
		t.Error("went back from nothing")
	}
}

func read(path string) string {
	data, _ := os.ReadFile(path)
	return string(data)
}
