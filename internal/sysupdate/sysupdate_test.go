package sysupdate

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
)

const simulation = `NOTE: This is only a simulation!
Reading package lists...
The following packages have been kept back:
  snapd
Inst base-files [12ubuntu4.3] (12ubuntu4.4 Ubuntu:22.04/jammy-updates [amd64])
Inst libssl3 [3.0.2-0ubuntu1.10] (3.0.2-0ubuntu1.18 Ubuntu:22.04/jammy-updates, Ubuntu:22.04/jammy-security [amd64])
Inst linux-image-5.15.0-127-generic (5.15.0-127.137 Ubuntu:22.04/jammy-updates, Ubuntu:22.04/jammy-security [amd64])
Inst linux-image-generic [5.15.0.126.124] (5.15.0.127.125 Ubuntu:22.04/jammy-updates, Ubuntu:22.04/jammy-security [amd64])
Inst docker-ce [5:27.3.1-1~ubuntu.22.04~jammy] (5:27.4.0-1~ubuntu.22.04~jammy Docker CE:jammy [amd64])
Inst libc6:i386 [2.35-0ubuntu3.8] (2.35-0ubuntu3.9 Ubuntu:22.04/jammy-updates [i386])
Inst --allow-downgrades [1] (2 Bad:1/x [amd64])
Conf base-files (12ubuntu4.4 Ubuntu:22.04/jammy-updates [amd64])
`

func TestParseSimulation(t *testing.T) {
	ups := parseSimulation(simulation)
	var got []string
	for _, u := range ups {
		s := u.GetName() + " " + u.GetFrom() + ">" + u.GetTo()
		if u.GetSecurity() {
			s += " security"
		}
		if u.GetDocker() {
			s += " docker"
		}
		got = append(got, s)
	}
	want := []string{
		"libssl3 3.0.2-0ubuntu1.10>3.0.2-0ubuntu1.18 security",
		"linux-image-generic 5.15.0.126.124>5.15.0.127.125 security",
		"base-files 12ubuntu4.3>12ubuntu4.4",
		"docker-ce 5:27.3.1-1~ubuntu.22.04~jammy>5:27.4.0-1~ubuntu.22.04~jammy docker",
		"libc6:i386 2.35-0ubuntu3.8>2.35-0ubuntu3.9",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	debian := parseSimulation("Inst openssl [3.0.15-1~deb12u1] (3.0.16-1~deb12u1 Debian-Security:12/stable-security [amd64])\n")
	if len(debian) != 1 || !debian[0].GetSecurity() {
		t.Fatalf("Debian's security archive was not recognised: %v", debian)
	}
	if got := pick(ups, true, false); !slices.Equal(got, []string{"libssl3", "linux-image-generic"}) {
		t.Errorf("security only: %v", got)
	}
	if got := pick(ups, false, false); slices.Contains(got, "docker-ce") || len(got) != 4 {
		t.Errorf("all but Docker: %v", got)
	}
	if got := pick(ups, false, true); len(got) != 5 {
		t.Errorf("all: %v", got)
	}
}

// machine is an Updater of a made-up server.
func machine(t *testing.T, osRelease string) (*Updater, *[]string) {
	t.Helper()
	root := t.TempDir()
	for p, text := range map[string]string{
		"etc/os-release":             osRelease,
		"proc/sys/kernel/osrelease":  "5.15.0-126-generic\n",
		"proc/stat":                  "cpu 1 2 3\nbtime 1766000000\n",
		"usr/bin/unattended-upgrade": "",
	} {
		p = filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	calls := &[]string{}
	u := &Updater{Dir: t.TempDir(), Root: root, Log: slog.New(slog.DiscardHandler), Poll: time.Millisecond,
		Running: func(context.Context) bool { return false },
		Run: func(_ context.Context, _ []string, name string, args ...string) (string, error) {
			*calls = append(*calls, name+" "+strings.Join(args, " "))
			switch {
			case name == "apt-config":
				return "APT::Periodic::Unattended-Upgrade \"1\";\n", nil
			case slices.Contains(args, "-s"):
				return simulation, nil
			}
			return "", nil
		},
	}
	return u, calls
}

const ubuntu = "PRETTY_NAME=\"Ubuntu 22.04.5 LTS\"\nID=ubuntu\nID_LIKE=debian\n"

func TestCheck(t *testing.T) {
	ctx := context.Background()
	u, _ := machine(t, ubuntu)
	u.Load(ctx)
	st := u.Status()
	if st.GetName() != "Ubuntu 22.04.5 LTS" || st.GetKernel() != "5.15.0-126-generic" || st.GetBootedAt().GetSeconds() != 1766000000 ||
		!st.GetAutomatic() || st.GetUnsupported() != "" || st.GetRestartRequired() || st.GetControlPlane() {
		t.Fatalf("facts: %v", st)
	}
	if err := u.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if st = u.Status(); len(st.GetUpdates()) != 5 || st.GetCheckedAt() == nil {
		t.Fatalf("after a look: %v", st)
	}

	// What it found stays when the archives cannot be reached, and across a
	// restart of the agent.
	run := u.Run
	u.Run = func(ctx context.Context, env []string, name string, args ...string) (string, error) {
		if slices.Contains(args, "update") {
			return "", errors.New("could not resolve archive.ubuntu.com")
		}
		return run(ctx, env, name, args...)
	}
	if err := u.Check(ctx); err == nil {
		t.Fatal("a failed look must say so")
	}
	if err := os.MkdirAll(filepath.Join(u.Root, "run"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(u.Root, "run", "reboot-required"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	u.Load(ctx)
	if st = u.Status(); len(st.GetUpdates()) != 5 || !strings.Contains(st.GetCheckError(), "archive.ubuntu.com") || !st.GetRestartRequired() {
		t.Fatalf("after a failed look and a restart: %v", st)
	}
}

func TestOtherSystems(t *testing.T) {
	ctx := context.Background()
	u, calls := machine(t, "PRETTY_NAME=\"Fedora Linux 43\"\nID=fedora\n")
	u.Load(ctx)
	if st := u.Status(); st.GetName() != "Fedora Linux 43" || st.GetUnsupported() == "" {
		t.Fatalf("status: %v", st)
	}
	if u.Check(ctx) == nil || u.Install(ctx, false, false) == nil {
		t.Fatal("it must refuse a system it does not know")
	}
	if len(*calls) != 0 {
		t.Fatalf("it ran %v", *calls)
	}
}

// wait waits for the installation to finish and be reported.
func wait(t *testing.T, u *Updater) *agentv1.SystemInstall {
	t.Helper()
	for range 2000 {
		if in := u.Status().GetInstall(); in.GetFinishedAt() != nil {
			u.watcher.Wait() // it still writes to the test's directory
			return in
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the installation never finished")
	return nil
}

func TestInstall(t *testing.T) {
	ctx := context.Background()
	u, _ := machine(t, ubuntu)
	u.Load(ctx)
	if u.Install(ctx, false, false) == nil {
		t.Fatal("nothing was found yet, so there is nothing to install")
	}
	if err := u.Check(ctx); err != nil {
		t.Fatal(err)
	}

	var running atomic.Bool
	u.Running = func(context.Context) bool { return running.Load() }
	var path string
	u.Launch = func(_ context.Context, p string) error {
		path = p
		running.Store(true)
		return nil
	}
	if err := u.Install(ctx, true, false); err != nil {
		t.Fatal(err)
	}
	if in := u.Status().GetInstall(); in.GetCount() != 2 || !in.GetSecurityOnly() || in.GetFinishedAt() != nil {
		t.Fatalf("while it runs: %v", in)
	}
	for name, err := range map[string]error{"another": u.Install(ctx, false, false), "a look": u.Check(ctx), "a restart": u.Restart(ctx)} {
		if !errors.Is(err, errBusy) {
			t.Errorf("%s while it runs: %v", name, err)
		}
	}

	var ran []string
	err := Apply(ctx, path, func(_ context.Context, _ []string, out io.Writer, name string, args ...string) error {
		ran = append(ran, name+" "+strings.Join(args, " "))
		_, _ = io.WriteString(out, "Setting up libssl3\n")
		return nil
	}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	running.Store(false)
	if len(ran) != 3 || !strings.HasPrefix(ran[0], "dpkg ") || !strings.HasPrefix(ran[1], "apt-get -s ") ||
		!strings.HasSuffix(ran[2], "--no-remove --only-upgrade install -- libssl3 linux-image-generic") {
		t.Fatalf("it ran %q", ran)
	}
	if in := wait(t, u); in.GetError() != "" || !strings.Contains(in.GetOutput(), "Setting up libssl3") {
		t.Fatalf("afterwards: %v", in)
	}
}

func TestInstallFails(t *testing.T) {
	ctx := context.Background()
	plan := func(t *testing.T, text string) string {
		p := filepath.Join(t.TempDir(), planFile)
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	never := func(context.Context, []string, io.Writer, string, ...string) error {
		t.Error("it ran something")
		return nil
	}
	if err := Apply(ctx, plan(t, `{"packages":["curl","-o=Dpkg::Pre-Invoke::=x"]}`), never, time.Now); err == nil {
		t.Error("an option is not a package")
	}
	// Docker is not updated along with something else unless that was agreed.
	p := plan(t, `{"packages":["docker-ce-rootless-extras"]}`)
	err := Apply(ctx, p, func(_ context.Context, _ []string, out io.Writer, name string, args ...string) error {
		if slices.Contains(args, "-s") {
			_, _ = io.WriteString(out, simulation)
		} else if name == "apt-get" {
			t.Error("it installed them")
		}
		return nil
	}, time.Now)
	if err == nil || !strings.Contains(err.Error(), "docker-ce") {
		t.Errorf("a dependency on Docker: %v", err)
	}
	if got, err := readPlan(p); err != nil || got.Error == "" || got.FinishedAt.IsZero() {
		t.Errorf("the plan does not say it failed: %+v %v", got, err)
	}

	// The server restarted in the middle of it.
	u, _ := machine(t, ubuntu)
	u.Launch = func(context.Context, string) error { return nil }
	u.Load(ctx)
	if err := u.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if err := u.Install(ctx, false, false); err != nil {
		t.Fatal(err)
	}
	if in := wait(t, u); !strings.Contains(in.GetError(), "interrupted") {
		t.Errorf("interrupted: %v", in)
	}
}
