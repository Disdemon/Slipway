// Package sysupdate looks for updates of a node's operating system, installs
// them when an admin asks, and restarts the machine. It knows Debian and
// Ubuntu, where DokForge installs. See docs/adr/0075-server-updates.md.
package sysupdate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/fileutil"
)

const (
	// Interval is the time between looks for updates.
	Interval = 24 * time.Hour
	// FirstRun is how soon after the agent starts it may look, so that a
	// server that just started is left to its apps.
	FirstRun = 5 * time.Minute
	// CheckTimeout bounds one look, and InstallTimeout one installation.
	CheckTimeout   = 5 * time.Minute
	InstallTimeout = 2 * time.Hour

	// Unit is the systemd unit an installation runs in: apart from the
	// agent's, so that it goes on when the agent restarts.
	Unit = "dokforge-system-updates"

	stateFile  = "system.json"
	planFile   = "system-install.json"
	outputFile = "system-install.log"
	// keepOutput is how much of the end of the output is reported.
	keepOutput = 8 << 10
)

// Runner runs a program with extra environment and returns what it wrote.
type Runner func(ctx context.Context, env []string, name string, args ...string) (string, error)

// Exec is the Runner that runs programs.
func Exec(ctx context.Context, env []string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("%s: %w: %s", name, err, lastLines(stderr.String(), 3))
	}
	return stdout.String(), nil
}

// lastLines returns the last n lines of s that say something, on one.
func lastLines(s string, n int) string {
	var lines []string
	for l := range strings.Lines(s) {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	return strings.Join(lines[max(0, len(lines)-n):], "; ")
}

// Updater keeps a node's SystemStatus.
type Updater struct {
	// Dir is the agent's data directory.
	Dir string
	// Root is where the machine's files are; empty means /.
	Root string
	Run  Runner
	// Launch starts the installation planned in the file at path, apart from
	// this process. Running reports whether one runs.
	Launch  func(ctx context.Context, path string) error
	Running func(ctx context.Context) bool
	// Ready says why this process cannot install updates, or "".
	Ready    string
	OnStatus func(*agentv1.SystemStatus)
	Log      *slog.Logger
	Now      func() time.Time
	// Poll is how often a running installation is looked at.
	Poll time.Duration

	// busy lets one look or one start of an installation happen at a time.
	busy sync.Mutex
	mu   sync.Mutex
	st   *agentv1.SystemStatus
	// watching is set while a goroutine follows an installation.
	watching bool
	watcher  sync.WaitGroup // is done once it wrote its last status
}

func (u *Updater) now() time.Time {
	if u.Now != nil {
		return u.Now()
	}
	return time.Now()
}

func (u *Updater) path(p string) string { return filepath.Join(u.Root+"/", p) }

// Status returns a copy of the current status.
func (u *Updater) Status() *agentv1.SystemStatus {
	u.mu.Lock()
	defer u.mu.Unlock()
	return proto.Clone(u.st).(*agentv1.SystemStatus)
}

// Load reads what was known before the agent restarted, and the facts that
// need no look: the system's name, its kernel, and when it started.
func (u *Updater) Load(ctx context.Context) {
	st := &agentv1.SystemStatus{}
	if raw, err := os.ReadFile(filepath.Join(u.Dir, stateFile)); err == nil && protojson.Unmarshal(raw, st) != nil {
		st = &agentv1.SystemStatus{}
	}
	u.mu.Lock()
	u.st = st
	u.mu.Unlock()
	u.update(ctx, func(*agentv1.SystemStatus) {})
	if in := u.Status().GetInstall(); in != nil && in.GetFinishedAt() == nil {
		u.watch(ctx)
	}
}

// update changes the status, reads the quick facts again, and reports it.
func (u *Updater) update(ctx context.Context, change func(*agentv1.SystemStatus)) {
	name, support := u.system()
	kernel := u.kernel()
	automatic := support == "" && u.automatic(ctx)
	u.mu.Lock()
	change(u.st)
	u.st.Name, u.st.Unsupported, u.st.Kernel = name, support, kernel
	u.st.BootedAt = u.bootedAt()
	u.st.RestartRequired = u.restartRequired(kernel)
	u.st.Automatic = automatic
	_, err := os.Stat(u.path("etc/systemd/system/dokd.service"))
	u.st.ControlPlane = err == nil
	st := proto.Clone(u.st).(*agentv1.SystemStatus)
	u.mu.Unlock()
	if raw, err := protojson.Marshal(st); err == nil {
		if err := fileutil.WriteAtomic(filepath.Join(u.Dir, stateFile), raw, 0o600); err != nil {
			u.Log.Warn("keep the system's status", "err", err)
		}
	}
	if u.OnStatus != nil {
		u.OnStatus(st)
	}
}

// Loop looks for updates once a day until ctx is done. Call Load first.
func (u *Updater) Loop(ctx context.Context) {
	wait := FirstRun
	if at := u.Status().GetCheckedAt(); at != nil {
		wait = max(FirstRun, Interval-u.now().Sub(at.AsTime()))
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			if u.Status().GetUnsupported() == "" {
				if err := u.Check(ctx); err != nil {
					u.Log.Warn("look for system updates", "err", err)
				}
			}
			timer.Reset(Interval)
		}
	}
}

// aptEnv keeps apt and what it calls from asking anything, and its messages
// in the language they are read in. needrestart, which restarts what still
// runs old code, must not do so to Docker, and with it every app.
var aptEnv = []string{"DEBIAN_FRONTEND=noninteractive", "LC_ALL=C.UTF-8", "NEEDRESTART_SUSPEND=1"}

// errBusy says that an installation is under way.
var errBusy = errors.New("updates are being installed on this server; wait for them to finish")

func (u *Updater) installing() bool {
	in := u.Status().GetInstall()
	return in != nil && in.GetFinishedAt() == nil
}

// Check looks for updates now.
func (u *Updater) Check(ctx context.Context) error {
	u.busy.Lock()
	defer u.busy.Unlock()
	return u.look(ctx, true)
}

// look finds the updates there are, after asking the archives for news if
// refresh is set.
func (u *Updater) look(ctx context.Context, refresh bool) error {
	if _, why := u.system(); why != "" {
		return errors.New(why)
	}
	if u.installing() {
		return errBusy
	}
	ctx, cancel := context.WithTimeout(ctx, CheckTimeout)
	defer cancel()
	var err error
	if refresh {
		_, err = u.Run(ctx, aptEnv, "apt-get", "-q", "-o", "Acquire::Retries=2", "update")
	}
	var ups []*agentv1.SystemUpdate
	if err == nil {
		// upgrade never removes a package; with new packages it also takes
		// kernels, which come as new ones.
		var out string
		if out, err = u.Run(ctx, aptEnv, "apt-get", "-s", "-o", "Debug::NoLocking=true", "--with-new-pkgs", "upgrade"); err == nil {
			ups = parseSimulation(out)
		}
	}
	u.update(ctx, func(st *agentv1.SystemStatus) {
		st.CheckedAt = timestamppb.New(u.now())
		st.CheckError = ""
		if err != nil {
			// What was found before is still likely true.
			st.CheckError = err.Error()
			return
		}
		st.Updates = ups
	})
	return err
}

// Plan is an installation, as the file its own process reads says it, and
// how it went once that has finished.
type Plan struct {
	Packages []string `json:"packages"`
	// Docker says that Docker itself may be updated.
	Docker     bool      `json:"docker"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at,omitzero"`
	Error      string    `json:"error,omitempty"`
}

// Install starts installing updates and returns once that runs.
func (u *Updater) Install(ctx context.Context, securityOnly, docker bool) error {
	u.busy.Lock()
	defer u.busy.Unlock()
	if _, why := u.system(); why != "" {
		return errors.New(why)
	}
	if u.Ready != "" {
		return errors.New(u.Ready)
	}
	if u.installing() || u.Running(ctx) {
		return errBusy
	}
	names := pick(u.Status().GetUpdates(), securityOnly, docker)
	if len(names) == 0 {
		return errors.New("there is nothing to install; look for updates again")
	}
	at := u.now()
	path := filepath.Join(u.Dir, planFile)
	raw, err := json.Marshal(Plan{Packages: names, Docker: docker, StartedAt: at})
	if err != nil {
		return err
	}
	if err := fileutil.WriteAtomic(path, raw, 0o600); err != nil {
		return err
	}
	_ = os.Remove(filepath.Join(u.Dir, outputFile))
	if err := u.Launch(ctx, path); err != nil {
		return fmt.Errorf("could not start the installation: %w", err)
	}
	u.update(ctx, func(st *agentv1.SystemStatus) {
		st.Install = &agentv1.SystemInstall{StartedAt: timestamppb.New(at), Count: uint32(len(names)), SecurityOnly: securityOnly, Docker: docker}
	})
	u.watch(ctx)
	return nil
}

// watch follows the installation until it has finished. It outlives the
// request that started it.
func (u *Updater) watch(ctx context.Context) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.watching {
		return
	}
	u.watching = true
	poll := u.Poll
	if poll == 0 {
		poll = 3 * time.Second
	}
	u.watcher.Go(func() {
		ctx := context.WithoutCancel(ctx)
		for !u.settle(ctx) {
			time.Sleep(poll)
		}
	})
}

// settle reports how far the installation is, and whether it has finished.
func (u *Updater) settle(ctx context.Context) bool {
	// Whether it runs comes first: it writes its result before it ends.
	running := u.Running(ctx)
	p, err := readPlan(filepath.Join(u.Dir, planFile))
	out := tail(filepath.Join(u.Dir, outputFile), keepOutput)
	done := err == nil && !p.FinishedAt.IsZero()
	if !done && running {
		if u.Status().GetInstall().GetOutput() != out {
			u.update(ctx, func(st *agentv1.SystemStatus) { st.Install.Output = out })
		}
		return false
	}
	if !done {
		p.FinishedAt, p.Error = u.now(), "it was interrupted, for example by a restart; install the updates again"
	}
	u.mu.Lock()
	u.watching = false
	u.mu.Unlock()
	u.update(ctx, func(st *agentv1.SystemStatus) {
		st.Install.Output, st.Install.Error, st.Install.FinishedAt = out, p.Error, timestamppb.New(p.FinishedAt)
	})
	u.busy.Lock()
	defer u.busy.Unlock()
	if err := u.look(ctx, false); err != nil {
		u.Log.Warn("look for system updates after installing", "err", err)
	}
	return true
}

func readPlan(path string) (Plan, error) {
	var p Plan
	raw, err := os.ReadFile(path)
	if err != nil {
		return p, err
	}
	return p, json.Unmarshal(raw, &p)
}

// tail returns the last n bytes of a file, from the start of a line.
func tail(path string, n int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if fi, err := f.Stat(); err == nil && fi.Size() > n {
		_, _ = f.Seek(-n, io.SeekEnd)
		raw, _ := io.ReadAll(io.LimitReader(f, n))
		_, rest, _ := bytes.Cut(raw, []byte("\n"))
		return strings.ToValidUTF8(string(rest), "")
	}
	raw, _ := io.ReadAll(io.LimitReader(f, n))
	return strings.ToValidUTF8(string(raw), "")
}

// Apply installs what the plan at path says and writes how it went into it.
// It is what Launch's process runs.
func Apply(ctx context.Context, path string, run func(ctx context.Context, env []string, out io.Writer, name string, args ...string) error, now func() time.Time) error {
	p, err := readPlan(path)
	if err != nil {
		return err
	}
	out, err := os.OpenFile(filepath.Join(filepath.Dir(path), outputFile), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	ctx, cancel := context.WithTimeout(ctx, InstallTimeout)
	defer cancel()
	err = install(ctx, p, out, run)
	if err != nil {
		p.Error = err.Error()
	}
	p.FinishedAt = now()
	raw, merr := json.Marshal(p)
	if merr != nil {
		return merr
	}
	return errors.Join(err, fileutil.WriteAtomic(path, raw, 0o600))
}

func install(ctx context.Context, p Plan, out io.Writer, run func(context.Context, []string, io.Writer, string, ...string) error) error {
	if len(p.Packages) == 0 {
		return errors.New("nothing to install")
	}
	for _, n := range p.Packages {
		if !packageName.MatchString(n) {
			return fmt.Errorf("%q is not a package name", n)
		}
	}
	// One that was interrupted leaves packages half installed, and apt then
	// refuses to do anything.
	if err := run(ctx, aptEnv, out, "dpkg", "--force-confdef", "--force-confold", "--configure", "-a"); err != nil {
		return fmt.Errorf("finish an earlier installation: %w", err)
	}
	args := append([]string{"-y", "-q",
		// The system's own daily updates may hold the lock for a while.
		"-o", "DPkg::Lock::Timeout=600",
		// A settings file someone changed stays as it is.
		"-o", "Dpkg::Options::=--force-confdef", "-o", "Dpkg::Options::=--force-confold",
		// Rather fail than remove a package.
		"--no-remove", "--only-upgrade", "install", "--"}, p.Packages...)
	if !p.Docker {
		// Another package may ask for a newer Docker, which nobody agreed to.
		var plan bytes.Buffer
		if err := run(ctx, aptEnv, &plan, "apt-get", append([]string{"-s"}, args...)...); err != nil {
			_, _ = out.Write(plan.Bytes())
			return fmt.Errorf("the package manager cannot install these updates; see its output: %w", err)
		}
		for l := range strings.Lines(plan.String()) {
			if m := instLine.FindStringSubmatch(l); m != nil && isDocker(m[1]) {
				return fmt.Errorf("these updates also need a newer %s, which restarts every app; install Docker's updates with them", m[1])
			}
		}
	}
	if err := run(ctx, aptEnv, out, "apt-get", args...); err != nil {
		return fmt.Errorf("the package manager failed; see its output: %w", err)
	}
	return nil
}

// Restart restarts the machine shortly, so that the answer still gets out.
func (u *Updater) Restart(ctx context.Context) error {
	u.busy.Lock()
	defer u.busy.Unlock()
	if u.Ready != "" {
		return errors.New(u.Ready)
	}
	if u.installing() || u.Running(ctx) {
		return errBusy
	}
	if _, err := u.Run(ctx, nil, "systemd-run", "--on-active=3", "--collect", "--description=DokForge: restart the server", "systemctl", "reboot"); err != nil {
		return fmt.Errorf("could not restart the server: %w", err)
	}
	return nil
}

// system returns what the system calls itself, and why its updates cannot be
// installed, or "".
func (u *Updater) system() (name, unsupported string) {
	raw, err := os.ReadFile(u.path("etc/os-release"))
	if err != nil {
		return "", "DokForge can install updates on Debian and Ubuntu only"
	}
	f := map[string]string{}
	for l := range strings.Lines(string(raw)) {
		k, v, _ := strings.Cut(strings.TrimSpace(l), "=")
		f[k] = strings.Trim(v, `"'`)
	}
	name = f["PRETTY_NAME"]
	for _, id := range append(strings.Fields(f["ID_LIKE"]), f["ID"]) {
		if id == "debian" || id == "ubuntu" {
			return name, ""
		}
	}
	return name, "DokForge can install updates on Debian and Ubuntu only"
}

func (u *Updater) kernel() string {
	raw, _ := os.ReadFile(u.path("proc/sys/kernel/osrelease"))
	return strings.TrimSpace(string(raw))
}

func (u *Updater) bootedAt() *timestamppb.Timestamp {
	raw, _ := os.ReadFile(u.path("proc/stat"))
	for l := range strings.Lines(string(raw)) {
		if v, ok := strings.CutPrefix(l, "btime "); ok {
			if s, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
				return &timestamppb.Timestamp{Seconds: s}
			}
		}
	}
	return nil
}

// restartRequired reports whether the system asks for a restart, or a newer
// kernel is installed than the one that runs: not every system asks.
func (u *Updater) restartRequired(kernel string) bool {
	for _, p := range []string{"run/reboot-required", "var/run/reboot-required"} {
		if _, err := os.Stat(u.path(p)); err == nil {
			return true
		}
	}
	for _, p := range []string{"boot/vmlinuz", "vmlinuz"} {
		if to, err := os.Readlink(u.path(p)); err == nil {
			v, ok := strings.CutPrefix(filepath.Base(to), "vmlinuz-")
			return ok && kernel != "" && v != kernel
		}
	}
	return false
}

// automatic reports whether the system installs security updates by itself.
func (u *Updater) automatic(ctx context.Context) bool {
	if _, err := os.Stat(u.path("usr/bin/unattended-upgrade")); err != nil {
		return false
	}
	out, err := u.Run(ctx, aptEnv, "apt-config", "dump", "APT::Periodic::Unattended-Upgrade")
	return err == nil && strings.Contains(out, `"`) && !strings.Contains(out, `"0"`) && !strings.Contains(out, `""`)
}
