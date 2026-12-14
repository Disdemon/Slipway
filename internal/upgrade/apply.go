package upgrade

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Plan is what `slipd upgrade apply` needs, written by whatever started the
// upgrade. It holds the database URL, so only root can read it.
type Plan struct {
	ID        string    `json:"id"`
	From      string    `json:"from"`
	To        string    `json:"to"`
	StartedBy string    `json:"started_by"`
	StartedAt time.Time `json:"started_at"`
	// DataDir is slipd's data directory, which holds the status file.
	DataDir string `json:"data_dir"`
	// Binary is where slipd is installed; New is the checked new binary.
	Binary string `json:"binary"`
	New    string `json:"new"`
	// Unit is slipd's systemd unit.
	Unit string `json:"unit"`
	// VersionURL answers with the running slipd's version.
	VersionURL string `json:"version_url"`
	// DatabaseURL is slipd's database, which is dumped first and restored
	// if the new slipd is not healthy.
	DatabaseURL string `json:"database_url"`
	// PostgresImage has pg_dump and pg_restore for that database.
	PostgresImage string `json:"postgres_image"`
}

// ApplyUnit is the systemd unit `slipd upgrade apply` runs in, so it lives
// on while slipd is stopped.
const ApplyUnit = "slipd-upgrade"

// Prepare is how to start an upgrade of slipd.
type Prepare struct {
	Source Source
	// Version is the release to upgrade to. Empty means the latest one, or
	// with Source.Dir the one the folder holds.
	Version string
	// AllowDowngrade lets the target be older than From.
	AllowDowngrade bool
	// Plan has every field but ID, From, To, New and StartedAt.
	Plan Plan
	// From is the running version.
	From string
	// Launch runs `slipd upgrade apply` for the plan at path, in its own
	// systemd unit; nil means systemd-run.
	Launch func(ctx context.Context, path string) error
	// Progress, when set, is told of the status as it changes.
	Progress func(*Status)
	// Backup, when set, backs the control plane up once the release is
	// checked, before anything changes; its error stops the upgrade.
	Backup func(ctx context.Context) error
}

// Start fetches and checks the release, writes the plan and launches the
// step that replaces slipd. It returns once that step has started; the
// status file follows it from there.
func Start(ctx context.Context, p Prepare, st *Status) error {
	save := func() {
		_ = WriteStatus(p.Plan.DataDir, st)
		if p.Progress != nil {
			p.Progress(st)
		}
	}
	fail := func(err error) error {
		st.Finish(StateFailed, err.Error(), time.Now())
		save()
		return err
	}
	st.State, st.Step = StateDownloading, "Downloading "+cmpOr(p.Version, "the release")
	save()
	slipd := "slipd-linux-" + runtime.GOARCH
	agents := []string{"slip-agent-linux-amd64", "slip-agent-linux-arm64"}
	version := p.Version
	if p.Source.Dir != "" && version == "" {
		// The signature says which release the folder is. Only an unsigned
		// one, which was asked for, is run to say so itself.
		v, err := p.Source.SignedVersion(ctx)
		if err == nil && v == "" {
			v, err = versionOf(ctx, filepath.Join(p.Source.Dir, slipd))
		}
		if err != nil {
			return fail(err)
		}
		version = v
	}
	if p.Source.Dir == "" && version == "" {
		rel, err := p.Source.Latest(ctx)
		if err != nil {
			return fail(err)
		}
		version = rel.Version
	}
	if version == p.From {
		return fail(fmt.Errorf("slipd already runs %s", version))
	}
	// An older release is as well signed as a newer one, so going back has
	// to be asked for.
	if !p.AllowDowngrade && Newer(p.From, version) {
		return fail(fmt.Errorf("%s is older than the running %s; to go back to it, run slipd upgrade with --allow-downgrade", version, p.From))
	}
	st.To = version
	dir := ReleaseDir(p.Plan.DataDir, version)
	b, err := p.Source.Fetch(ctx, version, dir, []string{slipd}, agents)
	if err != nil {
		return fail(err)
	}
	got, err := versionOf(ctx, b.Files[slipd].Path)
	if err != nil {
		return fail(err)
	}
	if got != version {
		return fail(fmt.Errorf("the new slipd says it is %s, not %s", got, version))
	}
	_ = PruneReleases(p.Plan.DataDir, p.From, version)
	if p.Backup != nil {
		st.Step = "Backing up the control plane"
		save()
		if err := p.Backup(ctx); err != nil {
			return fail(err)
		}
	}

	plan := p.Plan
	plan.ID, plan.From, plan.To, plan.New = st.ID, p.From, version, b.Files[slipd].Path
	plan.StartedBy, plan.StartedAt = st.StartedBy, st.StartedAt
	path := PlanPath(plan.DataDir)
	if err := writeJSON(path, plan); err != nil {
		return fail(err)
	}
	st.State, st.Step = StateUpgrading, "Starting the upgrade"
	save()
	launch := p.Launch
	if launch == nil {
		launch = SystemdRun(plan.Binary)
	}
	if err := launch(ctx, path); err != nil {
		return fail(fmt.Errorf("start the upgrade: %w", err))
	}
	return nil
}

// versionOf asks a binary its version; tests replace it.
var versionOf = BinaryVersion

// SystemdRun launches `<binary> upgrade apply --plan PATH` in the
// slipd-upgrade unit, apart from slipd's own.
func SystemdRun(binary string) func(context.Context, string) error {
	return func(ctx context.Context, path string) error {
		// A unit left over from an earlier upgrade would block the name.
		_ = exec.CommandContext(ctx, "systemctl", "reset-failed", ApplyUnit+".service").Run()
		out, err := exec.CommandContext(ctx, "systemd-run", "--unit="+ApplyUnit, "--collect",
			"--description=Slipway upgrade", binary, "upgrade", "apply", "--plan", path).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	}
}

// ReadPlan reads a plan Start wrote.
func ReadPlan(path string) (Plan, error) {
	var p Plan
	data, err := os.ReadFile(path)
	if err != nil {
		return p, err
	}
	return p, json.Unmarshal(data, &p)
}

// System runs what Apply needs on the server; tests replace it.
type System interface {
	// Run runs a command, with env added to its environment.
	Run(ctx context.Context, env []string, name string, args ...string) error
	// Output runs a command and returns what it printed.
	Output(ctx context.Context, name string, args ...string) (string, error)
	// Version asks the slipd at url for its version.
	Version(ctx context.Context, url string) (string, error)
}

// How long Apply waits for slipd to answer, and how long it must then stay
// up without restarting. Tests shorten them.
var (
	StartTimeout = 3 * time.Minute
	SettleTime   = 20 * time.Second
	PollInterval = time.Second
)

// Apply replaces slipd as the plan says: it stops slipd, dumps its
// database, installs the new binary and starts it. If the new slipd does not
// answer with its version and stay up, Apply puts back the old binary and the
// dump and starts the old slipd. The status file follows each step.
func Apply(ctx context.Context, p Plan, sys System, log io.Writer) *Status {
	st, _ := ReadStatus(p.DataDir)
	if st == nil || st.ID != p.ID {
		st = &Status{ID: p.ID, From: p.From, To: p.To, StartedBy: p.StartedBy, StartedAt: p.StartedAt}
	}
	step := func(state, s string) {
		st.State, st.Step = state, s
		fmt.Fprintln(log, s)
		_ = WriteStatus(p.DataDir, st)
	}
	finish := func(state, msg string) *Status {
		st.Finish(state, msg, time.Now())
		fmt.Fprintf(log, "%s: %s\n", state, msg)
		_ = WriteStatus(p.DataDir, st)
		return st
	}
	dump := "slipd-" + safeName(p.From) + ".dump"
	dbEnv := []string{"DATABASE_URL=" + p.DatabaseURL, "DUMP=" + dump}
	docker := func(script string) error {
		return sys.Run(ctx, dbEnv, "docker", "run", "--rm", "--network", "host",
			"-e", "DATABASE_URL", "-e", "DUMP", "-v", Dir(p.DataDir)+":/upgrade", p.PostgresImage, "sh", "-c", script)
	}
	start := func() error {
		_ = sys.Run(ctx, nil, "systemctl", "reset-failed", p.Unit)
		return sys.Run(ctx, nil, "systemctl", "start", p.Unit)
	}

	step(StateUpgrading, "Stopping slipd "+p.From)
	if err := sys.Run(ctx, nil, "systemctl", "stop", p.Unit); err != nil {
		_ = start()
		return finish(StateRolledBack, "could not stop slipd: "+err.Error())
	}

	step(StateUpgrading, "Saving slipd's database")
	removeDumps(Dir(p.DataDir))
	if err := docker(`exec pg_dump --format=custom --file="/upgrade/$DUMP" --dbname="$DATABASE_URL"`); err != nil {
		if err := start(); err != nil {
			return finish(StateFailed, "could not save the database, and slipd did not start again: "+err.Error())
		}
		return finish(StateRolledBack, "could not save the database: "+err.Error())
	}

	step(StateUpgrading, "Installing slipd "+p.To)
	previous := p.Binary + ".previous"
	if err := copyFile(p.Binary, previous); err != nil {
		_ = start()
		return finish(StateRolledBack, "could not keep a copy of the running slipd: "+err.Error())
	}
	if err := copyFile(p.New, p.Binary); err != nil {
		_ = copyFile(previous, p.Binary)
		_ = start()
		return finish(StateRolledBack, "could not install the new slipd: "+err.Error())
	}

	step(StateUpgrading, "Starting slipd "+p.To)
	reason := ""
	if err := start(); err != nil {
		reason = "the new slipd did not start: " + err.Error()
	} else if err := healthy(ctx, p, sys, p.To); err != nil {
		reason = "the new slipd " + err.Error()
	}
	if reason == "" {
		st.State = StateServers
		st.Step = "Waiting for slipd " + p.To + " to upgrade the servers"
		fmt.Fprintln(log, "slipd "+p.To+" is running")
		_ = WriteStatus(p.DataDir, st)
		return st
	}

	st.Message = reason
	step(StateRollingBack, "Putting slipd "+p.From+" back: "+reason)
	_ = sys.Run(ctx, nil, "systemctl", "stop", p.Unit)
	if err := copyFile(previous, p.Binary); err != nil {
		return finish(StateFailed, reason+"; then the old slipd could not be put back ("+err.Error()+"). Its copy is "+previous)
	}
	step(StateRollingBack, "Restoring slipd's database")
	// Drop what the new version made, then load the dump of the old one.
	if err := docker(`psql --quiet -v ON_ERROR_STOP=1 --dbname="$DATABASE_URL" -c 'DROP SCHEMA public CASCADE; CREATE SCHEMA public;' &&
exec pg_restore --clean --if-exists --exit-on-error --single-transaction --no-owner --dbname="$DATABASE_URL" "/upgrade/$DUMP"`); err != nil {
		return finish(StateFailed, reason+"; then the database could not be restored ("+err.Error()+"). Its dump is "+filepath.Join(Dir(p.DataDir), dump))
	}
	step(StateRollingBack, "Starting slipd "+p.From)
	if err := start(); err != nil {
		return finish(StateFailed, reason+"; then the old slipd did not start: "+err.Error())
	}
	if err := healthy(ctx, p, sys, p.From); err != nil {
		return finish(StateFailed, reason+"; then the old slipd "+err.Error())
	}
	return finish(StateRolledBack, reason)
}

// healthy waits for slipd to answer with version, then checks it stays up
// without systemd restarting it.
func healthy(ctx context.Context, p Plan, sys System, version string) error {
	deadline := time.Now().Add(StartTimeout)
	last := ""
	for {
		v, err := sys.Version(ctx, p.VersionURL)
		if err == nil && v == version {
			break
		}
		if err != nil {
			last = err.Error()
		} else {
			last = "it answered as " + v
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("did not answer within %s (%s)", StartTimeout, last)
		}
		if err := sleep(ctx, PollInterval); err != nil {
			return err
		}
	}
	restarts, _ := sys.Output(ctx, "systemctl", "show", "--property=NRestarts", "--value", p.Unit)
	settle := time.Now().Add(SettleTime)
	for time.Now().Before(settle) {
		if err := sleep(ctx, PollInterval); err != nil {
			return err
		}
		if v, err := sys.Version(ctx, p.VersionURL); err != nil || v != version {
			return errors.New("stopped answering soon after it started")
		}
	}
	if now, _ := sys.Output(ctx, "systemctl", "show", "--property=NRestarts", "--value", p.Unit); now != restarts {
		return errors.New("restarted soon after it started")
	}
	return nil
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// removeDumps deletes the dumps of earlier upgrades: only the newest is kept.
func removeDumps(dir string) {
	matches, _ := filepath.Glob(filepath.Join(dir, "slipd-*.dump"))
	for _, m := range matches {
		_ = os.Remove(m)
	}
}

// copyFile copies src over dst in one step, executable.
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

// CopyFile copies src over dst in one step, executable.
func CopyFile(src, dst string) error { return copyFile(src, dst) }

func safeName(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' {
			return r
		}
		return '_'
	}, s)
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// HostSystem is the System of the server Apply runs on.
type HostSystem struct {
	Log io.Writer
}

func (h HostSystem) Run(ctx context.Context, env []string, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout, cmd.Stderr = h.Log, h.Log
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %s: %w", name, firstArg(args), err)
	}
	return nil
}

func (h HostSystem) Output(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).Output()
	return strings.TrimSpace(string(out)), err
}

func (h HostSystem) Version(ctx context.Context, url string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	client := http.DefaultClient
	if req.URL.Scheme == "https" && (req.URL.Hostname() == "127.0.0.1" || req.URL.Hostname() == "localhost" || req.URL.Hostname() == "::1") {
		// slipd's own certificate, on this server.
		client = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // loopback only
	}
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("it answered %s", res.Status)
	}
	var v struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<16)).Decode(&v); err != nil {
		return "", err
	}
	return v.Version, nil
}

func firstArg(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}
