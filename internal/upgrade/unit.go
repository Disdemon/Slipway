package upgrade

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ApplyUnit is the systemd unit that carries a plan out, apart from slipd's
// own, as slipd is stopped meanwhile. It is there only while an upgrade is
// under way, and starts again with the server.
const ApplyUnit = "slipd-upgrade"

// unitDir is where systemd reads units that stay. Tests replace it.
var unitDir = "/etc/systemd/system"

func unitPath(name string) string { return filepath.Join(unitDir, name+".service") }

// applyUnit carries out the plan at path. KillMode: a command it runs must not
// fail before it knows that the server goes down.
func applyUnit(p Plan, path string) string {
	return `# Written by Slipway for the upgrade to ` + p.To + `, and removed after it.
[Unit]
Description=Slipway upgrade
ConditionPathExists=` + strings.ReplaceAll(path, "%", "%%") + `
After=network-online.target docker.service
Wants=network-online.target docker.service

[Service]
ExecStart=` + unitArg(p.Helper) + ` upgrade apply --plan ` + unitArg(path) + `
Restart=on-failure
RestartSec=5
KillMode=mixed

[Install]
WantedBy=multi-user.target
`
}

// unitArg writes an argument as a unit's command line has it.
func unitArg(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`, `$`, `$$`).Replace(s) + `"`
}

// startUnit has the plan at path carried out in ApplyUnit.
func startUnit(ctx context.Context, p Plan, path string) error {
	if err := copyFile(p.Binary, p.Helper); err != nil {
		return fmt.Errorf("keep a copy of the running slipd: %w", err)
	}
	return enableUnit(ctx, ApplyUnit, applyUnit(p, path), true)
}

// enableUnit writes a service and has it start with the server, and now too if
// asked.
func enableUnit(ctx context.Context, name, body string, now bool) error {
	if err := os.WriteFile(unitPath(name), []byte(body), 0o644); err != nil {
		return err
	}
	var out bytes.Buffer
	sys := HostSystem{Log: &out}
	steps := [][]string{{"daemon-reload"}, {"enable", name + ".service"}}
	if now {
		// One left over from before would block the start.
		_ = sys.Run(ctx, nil, "systemctl", "reset-failed", name+".service")
		out.Reset()
		steps = append(steps, []string{"start", "--no-block", name + ".service"})
	}
	for _, args := range steps {
		if err := sys.Run(ctx, nil, "systemctl", args...); err != nil {
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(out.String()))
		}
	}
	return nil
}

// dropUnit takes a service away that enableUnit wrote. If it runs, it goes on.
func dropUnit(ctx context.Context, name string, sys System) {
	if _, err := os.Stat(unitPath(name)); err != nil {
		return
	}
	_ = sys.Run(ctx, nil, "systemctl", "disable", name+".service")
	_ = os.Remove(unitPath(name))
	_ = sys.Run(ctx, nil, "systemctl", "daemon-reload")
}

// Forget removes what only an upgrade under way needs: the plan, which has the
// database's address in it, and the unit.
func Forget(ctx context.Context, p Plan, sys System) {
	_ = os.Remove(PlanPath(p.DataDir))
	dropUnit(ctx, ApplyUnit, sys)
	// What an upgrade runs from is the copy slipd can go back to.
	if p.Helper != "" && p.Helper != p.Binary+".previous" {
		_ = os.Remove(p.Helper)
	}
}

// Tidied reports whether Forget is done: an upgrade that is over still has its
// plan and its unit for a moment.
func Tidied(dataDir string) bool {
	for _, path := range []string{PlanPath(dataDir), unitPath(ApplyUnit)} {
		if _, err := os.Stat(path); err == nil {
			return false
		}
	}
	return true
}

// UnderWay reports whether ApplyUnit is at work on this server, or waits to
// try again.
func UnderWay(ctx context.Context) bool {
	s, _ := HostSystem{}.Output(ctx, "systemctl", "is-active", ApplyUnit+".service")
	switch s {
	case "", "inactive", "failed", "unknown":
		return false
	}
	return true
}

// ---- changes of the database, which slipd makes as it starts ----

// migration is the change of the database a slipd is at. The slipd that is
// being checked writes it, and the older one that checks it reads it, so its
// fields must stay.
type migration struct {
	Name string    `json:"name"`
	At   time.Time `json:"at"`
}

// How often a slipd says that it is still at a change, and when that counts as
// silence. Tests shorten them.
var (
	migrationBeat   = 5 * time.Second
	migrationSilent = 30 * time.Second
)

// NoteMigrations returns a function to call with each change of the database as
// it starts, and one to call after the last: until then the file says that
// slipd is at work, so that an upgrade does not take it for one that hangs.
func NoteMigrations(dataDir string) (at func(name string), done func()) {
	path := filepath.Join(Dir(dataDir), migrationFile)
	stop := make(chan struct{})
	ended := make(chan struct{})
	names := make(chan string)
	go func() {
		defer close(ended)
		name := ""
		beat := time.NewTicker(migrationBeat)
		defer beat.Stop()
		for {
			select {
			case <-stop:
				_ = os.Remove(path)
				return
			case name = <-names:
			case <-beat.C:
			}
			if name != "" {
				_ = writeJSON(path, migration{Name: name, At: time.Now()})
			}
		}
	}()
	return func(name string) { names <- name }, func() { close(stop); <-ended }
}

// migrating returns the change of the database a starting slipd is at, or "".
func migrating(dataDir string) string {
	data, err := os.ReadFile(filepath.Join(Dir(dataDir), migrationFile))
	var m migration
	if err != nil || json.Unmarshal(data, &m) != nil || time.Since(m.At) > migrationSilent {
		return ""
	}
	return m.Name
}
