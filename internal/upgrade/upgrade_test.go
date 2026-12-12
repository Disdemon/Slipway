package upgrade

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestVersions(t *testing.T) {
	for _, v := range []string{"v1.2.3", "v0.0.1", "v10.20.30-rc.1"} {
		if !ValidVersion(v) {
			t.Errorf("%s is not valid", v)
		}
	}
	for _, v := range []string{"dev", "1.2.3", "v1.2", "v1.2.3 ", "v1.2.3/../x"} {
		if ValidVersion(v) {
			t.Errorf("%q is valid", v)
		}
	}
	newer := [][2]string{{"v1.2.4", "v1.2.3"}, {"v1.10.0", "v1.9.9"}, {"v2.0.0", "v1.99.99"}, {"v1.2.3", "v1.2.3-rc.1"}, {"v1.2.3-rc.2", "v1.2.3-rc.1"}}
	for _, p := range newer {
		if !Newer(p[0], p[1]) || Newer(p[1], p[0]) {
			t.Errorf("%s should be newer than %s", p[0], p[1])
		}
	}
	for _, p := range [][2]string{{"v1.2.3", "v1.2.3"}, {"v9.0.0", "dev"}, {"dev", "v1.0.0"}} {
		if Newer(p[0], p[1]) {
			t.Errorf("%s is newer than %s", p[0], p[1])
		}
	}
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// release writes a release's files and SHA256SUMS into a folder.
func release(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	var sums strings.Builder
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&sums, "%s  %s\n", sum([]byte(body)), name)
	}
	fmt.Fprintf(&sums, "%s  ../escape\n", sum(nil))
	if err := os.WriteFile(filepath.Join(dir, SumsFile), []byte(sums.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestFetch(t *testing.T) {
	ctx := context.Background()
	src := release(t, map[string]string{"slipd-linux-amd64": "slipd 2", "slip-agent-linux-amd64": "agent 2"})

	// From a folder: the required file, and the optional ones the release
	// has.
	into := filepath.Join(t.TempDir(), "v2.0.0")
	b, err := Source{Dir: src}.Fetch(ctx, "v2.0.0", into, []string{"slipd-linux-amd64"}, []string{"slip-agent-linux-amd64", "slip-agent-linux-arm64"})
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Files) != 2 {
		t.Fatalf("files = %v", b.Files)
	}
	if f, ok := b.Agent("amd64"); !ok || f.SHA256 != sum([]byte("agent 2")) || f.Size != 7 {
		t.Errorf("agent = %+v %v", f, ok)
	}
	if _, ok := b.Agent("arm64"); ok {
		t.Error("an arm64 agent appeared")
	}
	again, err := Open(into, "v2.0.0")
	if err != nil || len(again.Files) != 2 {
		t.Fatalf("open = %v, %v", again, err)
	}
	// A file changed after it was fetched is refused when opened.
	if err := os.WriteFile(filepath.Join(into, "slip-agent-linux-amd64"), []byte("evil"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(into, "v2.0.0"); err == nil {
		t.Error("a changed file was accepted")
	}

	// A release without a required file, or with a file that does not
	// match, is refused, and the bad file is not kept.
	if _, err := (Source{Dir: src}).Fetch(ctx, "v2.0.0", t.TempDir(), []string{"slipd-linux-arm64"}, nil); err == nil {
		t.Error("a missing file was accepted")
	}
	if err := os.WriteFile(filepath.Join(src, "slipd-linux-amd64"), []byte("tampered"), 0o755); err != nil {
		t.Fatal(err)
	}
	bad := t.TempDir()
	if _, err := (Source{Dir: src}).Fetch(ctx, "v2.0.0", bad, []string{"slipd-linux-amd64"}, nil); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Errorf("tampered: %v", err)
	}
	if _, err := os.Stat(filepath.Join(bad, "slipd-linux-amd64")); !errors.Is(err, os.ErrNotExist) {
		t.Error("the tampered file was kept")
	}

	// From GitHub: the latest release, then its files.
	gh := release(t, map[string]string{"slipd-linux-amd64": "slipd 3"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/o/r/releases/latest":
			fmt.Fprint(w, `{"tag_name":"v3.0.0","html_url":"https://github.com/o/r/releases/tag/v3.0.0","published_at":"2026-12-01T00:00:00Z"}`)
		case strings.HasPrefix(r.URL.Path, "/o/r/releases/download/v3.0.0/"):
			http.ServeFile(w, r, filepath.Join(gh, filepath.Base(r.URL.Path)))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s := Source{API: srv.URL, Web: srv.URL, Repo: "o/r"}
	rel, err := s.Latest(ctx)
	if err != nil || rel.Version != "v3.0.0" || rel.Published.IsZero() {
		t.Fatalf("latest = %+v, %v", rel, err)
	}
	if b, err := s.Fetch(ctx, "v3.0.0", t.TempDir(), []string{"slipd-linux-amd64"}, nil); err != nil || len(b.Files) != 1 {
		t.Fatalf("fetch = %+v, %v", b, err)
	}
	if _, err := s.Fetch(ctx, "v4.0.0", t.TempDir(), []string{"slipd-linux-amd64"}, nil); err == nil || !strings.Contains(err.Error(), "published") {
		t.Errorf("missing release: %v", err)
	}
	if _, err := s.Fetch(ctx, "../v3", t.TempDir(), nil, nil); err == nil {
		t.Error("a bad version was fetched")
	}
	if _, err := (Source{API: srv.URL, Repo: "o/none"}).Latest(ctx); err == nil {
		t.Error("a repository without releases had one")
	}
}

// fakeSystem records what Apply runs and answers as a slipd would.
type fakeSystem struct {
	calls []string
	// running is the version that answers once slipd is started; "" when
	// stopped.
	running string
	binary  string // path of the installed slipd
	failRun string // a command (name and first arg) that fails
	// broken makes the new version never answer.
	broken string
}

func (f *fakeSystem) Run(_ context.Context, env []string, name string, args ...string) error {
	call := name + " " + strings.Join(args, " ")
	if name == "docker" {
		call = "docker " + args[len(args)-1]
		for _, e := range env {
			if strings.HasPrefix(e, "DATABASE_URL=") && e != "DATABASE_URL=postgres://db" {
				return fmt.Errorf("env %s", e)
			}
		}
		if slices.Contains(args, "postgres://db") {
			return errors.New("the database URL is on the command line")
		}
	}
	f.calls = append(f.calls, call)
	if f.failRun != "" && strings.HasPrefix(call, f.failRun) {
		return errors.New("failed")
	}
	if name == "systemctl" && len(args) > 0 {
		switch args[0] {
		case "stop":
			f.running = ""
		case "start":
			data, _ := os.ReadFile(f.binary)
			f.running = string(data)
		}
	}
	return nil
}

func (f *fakeSystem) Output(context.Context, string, ...string) (string, error) { return "0", nil }

func (f *fakeSystem) Version(context.Context, string) (string, error) {
	if f.running == "" || f.running == f.broken {
		return "", errors.New("connection refused")
	}
	return f.running, nil
}

func plan(t *testing.T) (Plan, *fakeSystem) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "slipd")
	newBin := filepath.Join(dir, "slipd-new")
	if err := os.WriteFile(bin, []byte("v1.0.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newBin, []byte("v1.1.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := Plan{ID: "u1", From: "v1.0.0", To: "v1.1.0", StartedBy: "owner@example.test", StartedAt: time.Now(), DataDir: filepath.Join(dir, "data"),
		Binary: bin, New: newBin, Unit: "slipd", VersionURL: "http://127.0.0.1:7070/api/v1/version",
		DatabaseURL: "postgres://db", PostgresImage: "postgres:17"}
	return p, &fakeSystem{running: "v1.0.0", binary: bin}
}

func shorten(t *testing.T) {
	StartTimeout, SettleTime, PollInterval = 50*time.Millisecond, 20*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { StartTimeout, SettleTime, PollInterval = 3*time.Minute, 20*time.Second, time.Second })
}

func steps(calls []string) string {
	var out []string
	for _, c := range calls {
		switch {
		case strings.HasPrefix(c, "systemctl reset-failed"):
		case strings.HasPrefix(c, "docker ") && strings.Contains(c, "pg_dump"):
			out = append(out, "dump")
		case strings.HasPrefix(c, "docker ") && strings.Contains(c, "pg_restore"):
			out = append(out, "restore")
		default:
			out = append(out, c)
		}
	}
	return strings.Join(out, ", ")
}

func TestApply(t *testing.T) {
	shorten(t)
	ctx := context.Background()

	// A healthy new slipd stays; the servers are next.
	p, sys := plan(t)
	st := Apply(ctx, p, sys, io.Discard)
	if st.State != StateServers || st.Message != "" {
		t.Fatalf("status = %+v", st)
	}
	if got, want := steps(sys.calls), "systemctl stop slipd, dump, systemctl start slipd"; got != want {
		t.Errorf("steps = %s, want %s", got, want)
	}
	if data, _ := os.ReadFile(p.Binary); string(data) != "v1.1.0" {
		t.Errorf("installed %q", data)
	}
	if data, _ := os.ReadFile(p.Binary + ".previous"); string(data) != "v1.0.0" {
		t.Errorf("kept %q", data)
	}
	if saved, err := ReadStatus(p.DataDir); err != nil || saved.State != StateServers || saved.To != "v1.1.0" || saved.StartedBy != "owner@example.test" {
		t.Errorf("saved = %+v, %v", saved, err)
	}

	// A new slipd that never answers: the old binary and the dump go back.
	p, sys = plan(t)
	sys.broken = "v1.1.0"
	st = Apply(ctx, p, sys, io.Discard)
	if st.State != StateRolledBack || !strings.Contains(st.Message, "did not answer") || st.FinishedAt == nil {
		t.Fatalf("status = %+v", st)
	}
	if got, want := steps(sys.calls), "systemctl stop slipd, dump, systemctl start slipd, systemctl stop slipd, restore, systemctl start slipd"; got != want {
		t.Errorf("steps = %s, want %s", got, want)
	}
	if data, _ := os.ReadFile(p.Binary); string(data) != "v1.0.0" {
		t.Errorf("after the rollback slipd is %q", data)
	}
	if sys.running != "v1.0.0" {
		t.Errorf("running %q", sys.running)
	}

	// The database cannot be saved: nothing changes and slipd starts again.
	p, sys = plan(t)
	sys.failRun = "docker"
	st = Apply(ctx, p, sys, io.Discard)
	if st.State != StateRolledBack || !strings.Contains(st.Message, "save the database") {
		t.Fatalf("status = %+v", st)
	}
	if data, _ := os.ReadFile(p.Binary); string(data) != "v1.0.0" || sys.running != "v1.0.0" {
		t.Errorf("slipd is %q, running %q", data, sys.running)
	}

	// The rollback cannot restore the database: someone must step in, and
	// the message says where the dump is.
	p, sys = plan(t)
	sys.broken = "v1.1.0"
	calls := 0
	restoreFails := &failingRestore{fakeSystem: sys, calls: &calls}
	st = Apply(ctx, p, restoreFails, io.Discard)
	if st.State != StateFailed || !strings.Contains(st.Message, "slipd-v1.0.0.dump") {
		t.Fatalf("status = %+v", st)
	}
}

// failingRestore fails the restore of the database.
type failingRestore struct {
	*fakeSystem
	calls *int
}

func (f *failingRestore) Run(ctx context.Context, env []string, name string, args ...string) error {
	if name == "docker" && strings.Contains(args[len(args)-1], "pg_restore") {
		return errors.New("restore failed")
	}
	return f.fakeSystem.Run(ctx, env, name, args...)
}

func TestStart(t *testing.T) {
	ctx := context.Background()
	slipd := "slipd-linux-" + runtime.GOARCH
	src := release(t, map[string]string{slipd: "slipd v2", "slip-agent-linux-amd64": "agent v2"})
	versionOf = func(_ context.Context, path string) (string, error) {
		data, err := os.ReadFile(path)
		return strings.TrimPrefix(string(data), "slipd "), err
	}
	t.Cleanup(func() { versionOf = BinaryVersion })
	data := t.TempDir()
	var launched string
	st := &Status{ID: "u1", From: "v1", StartedBy: "me", StartedAt: time.Now()}
	err := Start(ctx, Prepare{
		Source: Source{Dir: src},
		Plan:   Plan{DataDir: data, Binary: "/usr/local/bin/slipd", DatabaseURL: "postgres://db"},
		From:   "v1",
		Launch: func(_ context.Context, path string) error { launched = path; return nil },
	}, st)
	if err != nil {
		t.Fatal(err)
	}
	if st.To != "v2" || st.State != StateUpgrading {
		t.Errorf("status = %+v", st)
	}
	p, err := ReadPlan(launched)
	if err != nil || p.From != "v1" || p.To != "v2" || p.ID != "u1" || p.DatabaseURL != "postgres://db" ||
		p.New != filepath.Join(ReleaseDir(data, "v2"), slipd) {
		t.Errorf("plan = %+v, %v", p, err)
	}
	if fi, err := os.Stat(launched); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Errorf("plan file: %v %v", fi, err)
	}

	// The same version, and a binary that says it is another, are refused
	// before anything stops.
	st = &Status{ID: "u2", From: "v2"}
	if err := Start(ctx, Prepare{Source: Source{Dir: src}, Plan: Plan{DataDir: data}, From: "v2",
		Launch: func(context.Context, string) error { t.Error("launched"); return nil }}, st); err == nil || st.State != StateFailed {
		t.Errorf("same version: %v %+v", err, st)
	}
	st = &Status{ID: "u3", From: "v1"}
	if err := Start(ctx, Prepare{Source: Source{Dir: src}, Version: "v3", Plan: Plan{DataDir: t.TempDir()}, From: "v1",
		Launch: func(context.Context, string) error { t.Error("launched"); return nil }}, st); err == nil || !strings.Contains(err.Error(), "not v3") {
		t.Errorf("wrong version: %v", err)
	}

	// A failed backup of the control plane stops it too.
	st = &Status{ID: "u4", From: "v1"}
	backedUp := false
	if err := Start(ctx, Prepare{Source: Source{Dir: src}, Plan: Plan{DataDir: t.TempDir()}, From: "v1",
		Backup: func(context.Context) error { backedUp = true; return errors.New("bucket gone") },
		Launch: func(context.Context, string) error { t.Error("launched"); return nil }}, st); err == nil ||
		!backedUp || st.State != StateFailed || st.Message != "bucket gone" {
		t.Errorf("failed backup: %v %+v", err, st)
	}
}

func TestPruneReleases(t *testing.T) {
	data := t.TempDir()
	for _, v := range []string{"v1", "v2", "v3"} {
		if err := os.MkdirAll(ReleaseDir(data, v), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := PruneReleases(data, "v2", "v3"); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(filepath.Join(data, "releases"))
	if len(entries) != 2 || entries[0].Name() != "v2" {
		t.Errorf("kept %v", entries)
	}
}
