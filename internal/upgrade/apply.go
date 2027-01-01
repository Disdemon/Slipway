package upgrade

import (
	"context"
	"crypto/sha256"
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
	"slices"
	"strings"
	"time"

	"github.com/Disdemon/Slipway/internal/cpbackup"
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

	// Step is how far the upgrade is. It is written down before each step, so
	// that one cut off by a reboot is taken up again.
	Step string `json:"step,omitempty"`
	// Reason is why the old slipd is being put back.
	Reason string `json:"reason,omitempty"`
	// Checks counts how often the new slipd was started to check it.
	Checks int `json:"checks,omitempty"`
	// Helper is the slipd that carries the plan out: a copy, as the installed
	// one is replaced and may not work.
	Helper string `json:"helper,omitempty"`
	// Postgres is the image the release runs Slipway's own Postgres from.
	Postgres string `json:"postgres,omitempty"`
	// Undo goes back to From, which ran before To, with the database From left.
	Undo bool `json:"undo,omitempty"`
}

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
	// systemd unit; nil means that unit.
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
	plan.Helper, plan.Postgres = plan.Binary+".previous", postgresOf(ctx, plan.New)
	// The status first: slipd takes a plan without one for a download that
	// was cut off.
	st.State, st.Step = StateUpgrading, "Starting the upgrade"
	save()
	if err := launch(ctx, plan, p.Launch); err != nil {
		return fail(fmt.Errorf("start the upgrade: %w", err))
	}
	return nil
}

// launch writes the plan down and has it carried out.
func launch(ctx context.Context, plan Plan, with func(context.Context, string) error) error {
	if with == nil {
		with = func(ctx context.Context, path string) error { return startUnit(ctx, plan, path) }
	}
	path := PlanPath(plan.DataDir)
	err := writeJSON(path, plan)
	if err == nil {
		err = with(ctx, path)
	}
	if err != nil {
		Forget(context.WithoutCancel(ctx), plan, HostSystem{Log: io.Discard})
	}
	return err
}

// versionOf asks a binary its version; tests replace it.
var versionOf = BinaryVersion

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

// How long Apply waits for slipd to answer, and how long it must then stay up
// without restarting. Changing the database does not count as waiting, but no
// single change may take longer than MigrateTimeout. Tests shorten them.
var (
	StartTimeout   = 3 * time.Minute
	MigrateTimeout = 30 * time.Minute
	SettleTime     = 20 * time.Second
	PollInterval   = time.Second
)

// maxChecks is how often a new slipd is started to check it. A server that
// goes down during each check may do so because of it.
const maxChecks = 3

// The steps of a plan, in order. The plan on disk names the one under way.
// Any of them can be cut off anywhere, by a reboot or a power cut, and is then
// done again from its start, so each must bear that.
const (
	// stepSave stops slipd and saves its database. Nothing has changed yet.
	stepSave = ""
	// stepPostgres moves Slipway's own Postgres to a newer minor version.
	stepPostgres = "postgres"
	// stepInstall puts the new slipd in place. It has not run yet.
	stepInstall = "install"
	// stepCheck starts the new slipd, which changes the database, and watches it.
	stepCheck = "check"
	// stepUndo puts the saved database and the old slipd back.
	stepUndo = "undo"
	// stepUndone starts the old slipd. The database must not be put back again:
	// slipd may have changed it since.
	stepUndone = "undone"
)

// applier carries out a plan.
type applier struct {
	p   Plan
	sys System
	log io.Writer
	st  *Status
}

// Apply replaces slipd as the plan says: it stops slipd, dumps its database,
// installs the new binary and starts it. If the new slipd does not answer with
// its version and stay up, Apply puts back the dump and the old binary and
// starts the old slipd. The status file follows each step.
//
// A plan that was cut off goes on where it was. If Apply itself is cut off,
// it returns a status that is still active, and leaves the plan for the next.
//
// When the server comes up, slipd starts by itself before or while Apply goes
// on. So at any moment the slipd that is installed must fit its database.
func Apply(ctx context.Context, p Plan, sys System, log io.Writer) *Status {
	return (&applier{p: p, sys: sys, log: log}).run(ctx)
}

func (a *applier) run(ctx context.Context) *Status {
	a.st, _ = ReadStatus(a.p.DataDir)
	if a.st == nil || a.st.ID != a.p.ID {
		a.st = &Status{ID: a.p.ID, From: a.p.From, To: a.p.To, StartedBy: a.p.StartedBy, StartedAt: a.p.StartedAt, State: StateUpgrading}
	}
	if s := a.st.State; s != StateDownloading && s != StateUpgrading && s != StateRollingBack {
		// It was over, and cut off while it tidied up.
		Forget(ctx, a.p, a.sys)
		return a.st
	}
	for {
		var over bool
		switch a.p.Step {
		case stepSave:
			over = a.save(ctx)
		case stepPostgres:
			over = a.postgres(ctx)
		case stepInstall:
			over = a.install(ctx)
		case stepCheck:
			over = a.check(ctx)
		case stepUndo:
			over = a.undo(ctx)
		case stepUndone:
			over = a.undone(ctx)
		default:
			a.finish(ctx, StateFailed, "the plan of the upgrade has a step this slipd does not know: "+a.p.Step)
			over = true
		}
		if over {
			return a.st
		}
	}
}

// Each step below returns true when the upgrade is over, or is cut off and
// goes on later.

func (a *applier) save(ctx context.Context) bool {
	if _, err := os.Stat(a.previous()); err != nil {
		a.finish(ctx, StateRolledBack, "could not keep a copy of the running slipd: "+err.Error())
		return true
	}
	// What has to be downloaded is, while slipd still runs.
	if err := a.haveImages(ctx); err != nil {
		if a.cutOff(ctx) {
			return true
		}
		a.finish(ctx, StateRolledBack, err.Error())
		return true
	}
	running, next := a.p.From, stepPostgres
	if a.p.Undo {
		running, next = a.p.To, stepUndo
	}
	a.say("Stopping slipd " + running)
	err := a.stop(ctx)
	if err != nil {
		err = fmt.Errorf("could not stop slipd: %w", err)
	}
	if err == nil {
		a.say("Saving slipd's database")
		if derr := a.database(ctx, dumpName(running), saveScript); derr != nil {
			err = fmt.Errorf("could not save the database: %w", derr)
		}
	}
	if err == nil {
		err = a.next(next)
	}
	if err == nil {
		return false
	}
	if a.cutOff(ctx) {
		return true
	}
	if serr := a.start(ctx); serr != nil {
		a.finish(ctx, StateFailed, err.Error()+"; then slipd did not start again: "+serr.Error())
		return true
	}
	state := StateRolledBack
	if a.p.Undo {
		state = StateFailed
	}
	a.finish(ctx, state, err.Error())
	return true
}

func (a *applier) install(ctx context.Context) bool {
	a.say("Installing slipd " + a.p.To)
	err := a.stop(ctx) // it runs if the server was restarted
	if err == nil {
		err = copyFile(a.p.New, a.p.Binary)
	}
	if err == nil {
		err = a.next(stepCheck)
	}
	if err == nil {
		return false
	}
	if a.cutOff(ctx) {
		return true
	}
	err = fmt.Errorf("could not install the new slipd: %w", err)
	if !same(a.previous(), a.p.Binary) {
		// It is in place, and has run if the server was restarted.
		a.p.Reason = err.Error()
		_ = a.next(stepUndo)
		return false
	}
	_ = a.start(ctx)
	a.finish(ctx, StateRolledBack, err.Error())
	return true
}

func (a *applier) check(ctx context.Context) bool {
	a.p.Checks++
	err := a.next(stepCheck)
	switch {
	case err != nil:
	case a.p.Checks > maxChecks:
		err = fmt.Errorf("was cut off %d times while it was checked", maxChecks)
	default:
		a.say("Starting slipd " + a.p.To)
		if err = a.start(ctx); err != nil {
			err = fmt.Errorf("did not start: %w", err)
		} else {
			err = a.healthy(ctx, a.p.To)
		}
	}
	if err == nil {
		a.st.State, a.st.Step = StateServers, "Waiting for slipd "+a.p.To+" to upgrade the servers"
		fmt.Fprintln(a.log, "slipd "+a.p.To+" is running")
		a.write()
		keepDumps(Dir(a.p.DataDir))
		Forget(ctx, a.p, a.sys)
		return true
	}
	// A server that shuts down stops slipd first, which looks like a fault.
	if a.cutOff(ctx) {
		return true
	}
	a.p.Reason = "the new slipd " + err.Error()
	_ = a.next(stepUndo)
	return false
}

func (a *applier) undo(ctx context.Context) bool {
	a.st.State, a.st.Message = StateRollingBack, a.p.Reason
	a.say("Putting slipd " + a.p.From + " back: " + a.p.Reason)
	_ = a.stop(ctx)
	// The database goes first, in one piece. If that fails, or the server goes
	// down here, the slipd that is installed fits the database: the new one can
	// change an older database again, but the old one refuses a newer one.
	a.say("Restoring slipd's database")
	dump := dumpName(a.p.From)
	var err error
	for range 3 {
		if err = a.database(ctx, dump, restoreScript); err == nil || sleep(ctx, 5*PollInterval) != nil {
			break
		}
	}
	if err != nil {
		if a.cutOff(ctx) {
			return true
		}
		_ = a.start(ctx)
		a.finish(ctx, StateFailed, a.p.Reason+"; then the database could not be restored ("+err.Error()+"), so slipd "+a.p.To+
			" stays. The dump is "+filepath.Join(Dir(a.p.DataDir), dump)+". To try again: sudo slipd upgrade undo")
		return true
	}
	if err := putBack(a.previous(), a.p.Binary); err != nil {
		a.finish(ctx, StateFailed, a.p.Reason+"; then the old slipd could not be put back ("+err.Error()+"). Its copy is "+a.previous())
		return true
	}
	_ = a.next(stepUndone)
	return false
}

func (a *applier) undone(ctx context.Context) bool {
	a.st.State, a.st.Message = StateRollingBack, a.p.Reason
	a.say("Starting slipd " + a.p.From)
	err := a.start(ctx)
	if err != nil {
		err = fmt.Errorf("did not start: %w", err)
	} else {
		err = a.healthy(ctx, a.p.From)
	}
	if err != nil {
		if a.cutOff(ctx) {
			return true
		}
		a.finish(ctx, StateFailed, a.p.Reason+"; then the old slipd "+err.Error())
		return true
	}
	a.finish(ctx, StateRolledBack, a.p.Reason)
	return true
}

// previous is the copy of the slipd to go back to.
func (a *applier) previous() string { return a.p.Binary + ".previous" }

// next writes down the step that comes now.
func (a *applier) next(step string) error {
	a.p.Step = step
	if err := writeJSON(PlanPath(a.p.DataDir), a.p); err != nil {
		return fmt.Errorf("write down how far the upgrade is: %w", err)
	}
	return nil
}

func (a *applier) say(step string) {
	a.st.Step = step
	if a.st.State == StateDownloading {
		a.st.State = StateUpgrading
	}
	fmt.Fprintln(a.log, step)
	a.write()
}

func (a *applier) write() { _ = WriteStatus(a.p.DataDir, a.st) }

func (a *applier) finish(ctx context.Context, state, msg string) {
	a.st.Finish(state, msg, time.Now())
	fmt.Fprintf(a.log, "%s: %s\n", state, msg)
	a.write()
	Forget(ctx, a.p, a.sys)
}

// cutOff reports whether the upgrade is being stopped from outside, such as by
// a reboot: then what fails says nothing about the release.
func (a *applier) cutOff(ctx context.Context) bool {
	if ctx.Err() == nil {
		// It says so with an error too, when a unit has failed.
		if s, _ := a.sys.Output(ctx, "systemctl", "is-system-running"); s != "stopping" {
			return false
		}
	}
	fmt.Fprintln(a.log, "The upgrade is cut off here. It goes on when the server is back.")
	return true
}

func (a *applier) stop(ctx context.Context) error {
	return a.sys.Run(ctx, nil, "systemctl", "stop", a.p.Unit)
}

func (a *applier) start(ctx context.Context) error {
	_ = a.sys.Run(ctx, nil, "systemctl", "reset-failed", a.p.Unit)
	return a.sys.Run(ctx, nil, "systemctl", "start", a.p.Unit)
}

// helperContainer is the container that saves and restores the database.
const helperContainer = "slipway-upgrade"

// Postgres may still be starting, when the server just came up.
const awaitDatabase = `i=0; until pg_isready -q -t 5 -d "$DATABASE_URL"; do i=$((i+1)); [ "$i" -lt 120 ] || exit 1; sleep 1; done; `

// pg_dump writes the file to the disk before it ends, so a dump with its full
// name is a whole one.
const saveScript = awaitDatabase + `rm -f /upgrade/*.partial &&
pg_dump --format=custom --file="/upgrade/$DUMP.partial" --dbname="$DATABASE_URL" &&
mv -f "/upgrade/$DUMP.partial" "/upgrade/$DUMP"`

// restoreScript swaps the database for the dump in one transaction: there is
// never an empty one, which slipd would take for a new install. COMMIT is only
// said after the whole dump was read, and /tmp/whole tells the two apart.
//
// Servers refuse a generation older than the one they have, and the new slipd
// may have given them newer ones: see cpbackup.GenerationJump.
var restoreScript = awaitDatabase + fmt.Sprintf(`{
echo "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = current_database() AND usename = current_user AND pid <> pg_backend_pid();"
echo "BEGIN; DROP SCHEMA public CASCADE; CREATE SCHEMA public;"
pg_restore --no-owner --file=- "/upgrade/$DUMP" &&
echo "UPDATE public.nodes SET generation = generation + %d; COMMIT;" && touch /tmp/whole
} | psql --quiet --no-psqlrc -v ON_ERROR_STOP=1 --dbname="$DATABASE_URL" >/dev/null && test -e /tmp/whole`, cpbackup.GenerationJump)

// dumpName is the file slipd's database is saved to before a slipd is replaced.
func dumpName(version string) string { return "slipd-" + safeName(version) + ".dump" }

// database runs a script with Postgres' tools next to slipd's database.
func (a *applier) database(ctx context.Context, dump, script string) error {
	for try := 1; ; try++ {
		// One that was cut off may still be at it.
		_, _ = a.sys.Output(ctx, "docker", "rm", "-f", helperContainer)
		err := a.sys.Run(ctx, []string{"DATABASE_URL=" + a.p.DatabaseURL, "DUMP=" + dump},
			"docker", "run", "--rm", "--name", helperContainer, "--network", "host",
			"-e", "DATABASE_URL", "-e", "DUMP", "-v", Dir(a.p.DataDir)+":/upgrade", a.p.PostgresImage, "sh", "-c", script)
		// 125 is Docker's own: the script never ran. Docker can take a moment to
		// let go of the name of the one that was cut off.
		var exit interface{ ExitCode() int }
		if !errors.As(err, &exit) || exit.ExitCode() != 125 || try == 10 || sleep(ctx, PollInterval) != nil {
			return err
		}
	}
}

// healthy waits for slipd to answer with version, then checks it stays up
// without systemd restarting it.
func (a *applier) healthy(ctx context.Context, version string) error {
	var waited time.Duration
	changes := map[string]time.Time{} // of the database, and when each was first seen
	last, before := "", time.Now()
	for {
		v, err := a.sys.Version(ctx, a.p.VersionURL)
		if err == nil && v == version {
			break
		}
		if err != nil {
			last = err.Error()
		} else {
			last = "it answered as " + v
		}
		now := time.Now()
		if name := migrating(a.p.DataDir); name != "" {
			since, seen := changes[name]
			if !seen {
				since, changes[name] = now, now
				a.say("slipd " + version + " is changing its database (" + name + ")")
			}
			if now.Sub(since) > MigrateTimeout {
				return fmt.Errorf("did not finish a change of its database within %s (%s)", MigrateTimeout, name)
			}
		} else if waited += now.Sub(before); waited > StartTimeout {
			return fmt.Errorf("did not answer within %s (%s)", StartTimeout, last)
		}
		before = now
		if err := sleep(ctx, PollInterval); err != nil {
			return err
		}
	}
	restarts, _ := a.sys.Output(ctx, "systemctl", "show", "--property=NRestarts", "--value", a.p.Unit)
	settle := time.Now().Add(SettleTime)
	for time.Now().Before(settle) {
		if err := sleep(ctx, PollInterval); err != nil {
			return err
		}
		if v, err := a.sys.Version(ctx, a.p.VersionURL); err != nil || v != version {
			return errors.New("stopped answering soon after it started")
		}
	}
	if now, _ := a.sys.Output(ctx, "systemctl", "show", "--property=NRestarts", "--value", a.p.Unit); now != restarts {
		return errors.New("restarted soon after it started")
	}
	return nil
}

// putBack copies src over dst, or moves it there if the disk is too full for a
// second copy.
func putBack(src, dst string) error {
	err := copyFile(src, dst)
	if err != nil && os.Rename(src, dst) == nil {
		return nil
	}
	return err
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

// keepDumps deletes all but the newest two dumps: the one of this upgrade,
// which slipd upgrade undo goes back to, and the one before.
func keepDumps(dir string) {
	matches, _ := filepath.Glob(filepath.Join(dir, "slipd-*.dump"))
	made := map[string]time.Time{}
	for _, m := range matches {
		if fi, err := os.Stat(m); err == nil {
			made[m] = fi.ModTime()
		}
	}
	slices.SortFunc(matches, func(a, b string) int { return made[b].Compare(made[a]) })
	for _, m := range matches[min(2, len(matches)):] {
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
	if err == nil {
		// Or a power cut could leave an empty program under the right name.
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, dst)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	syncDir(filepath.Dir(dst))
	return nil
}

// same reports whether two files have the same content.
func same(a, b string) bool {
	sumOf := func(path string) string {
		f, err := os.Open(path)
		if err != nil {
			return path
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return path
		}
		return string(h.Sum(nil))
	}
	return sumOf(a) == sumOf(b)
}

// syncDir writes a folder's list of files to the disk, where the system can.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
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
