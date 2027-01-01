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

// signature stands in for a Sigstore bundle: it names the tag and what it
// signs. internal/signing has the tests of real ones.
func signature(tag string, data []byte) []byte { return []byte(tag + " " + sum(data)) }

func fakeVerify(_ context.Context, data, bundle []byte, version string) (string, error) {
	tag, signed, ok := strings.Cut(string(bundle), " ")
	if !ok || signed != sum(data) {
		return "", errors.New("not a signature of this")
	}
	if version != "" && version != tag {
		return "", fmt.Errorf("signed for %s, not %s", tag, version)
	}
	return tag, nil
}

// release writes a release's files, SHA256SUMS and the signatures of the tag
// into a folder.
func release(t *testing.T, tag string, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	var sums strings.Builder
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name+signatureSuffix), signature(tag, []byte(body)), 0o644); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&sums, "%s  %s\n", sum([]byte(body)), name)
	}
	fmt.Fprintf(&sums, "%s  ../escape\n", sum(nil))
	if err := os.WriteFile(filepath.Join(dir, SumsFile), []byte(sums.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, SumsSignature), signature(tag, []byte(sums.String())), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestFetch(t *testing.T) {
	ctx := context.Background()
	src := release(t, "v2.0.0", map[string]string{"slipd-linux-amd64": "slipd 2", "slip-agent-linux-amd64": "agent 2"})

	// From a folder: the required file, and the optional ones the release
	// has.
	into := filepath.Join(t.TempDir(), "v2.0.0")
	folder := Source{Dir: src, Verify: fakeVerify}
	b, err := folder.Fetch(ctx, "v2.0.0", into, []string{"slipd-linux-amd64"}, []string{"slip-agent-linux-amd64", "slip-agent-linux-arm64"})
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
	if _, err := folder.Fetch(ctx, "v2.0.0", t.TempDir(), []string{"slipd-linux-arm64"}, nil); err == nil {
		t.Error("a missing file was accepted")
	}
	if err := os.WriteFile(filepath.Join(src, "slipd-linux-amd64"), []byte("tampered"), 0o755); err != nil {
		t.Fatal(err)
	}
	bad := t.TempDir()
	if _, err := folder.Fetch(ctx, "v2.0.0", bad, []string{"slipd-linux-amd64"}, nil); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Errorf("tampered: %v", err)
	}
	if _, err := os.Stat(filepath.Join(bad, "slipd-linux-amd64")); !errors.Is(err, os.ErrNotExist) {
		t.Error("the tampered file was kept")
	}

	// From GitHub: the latest release, then its files.
	gh := release(t, "v3.0.0", map[string]string{"slipd-linux-amd64": "slipd 3"})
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
	s := Source{API: srv.URL, Web: srv.URL, Repo: "o/r", Verify: fakeVerify}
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

func TestReleaseNotes(t *testing.T) {
	notes := "\r\nThis release closes **two** gaps, see [Security](https://x.example/a) and `slip`.\r\n\r\n### Before you upgrade\r\n\r\nRead this.\r\n\r\n### Security\r\n\r\n- One.\r\n"
	if got := summary(notes); got != "This release closes two gaps, see Security and slip." {
		t.Errorf("summary = %q", got)
	}
	if !fixesSecurity(notes) || !fixesSecurity("### Security") {
		t.Error("a Security section was missed")
	}
	for _, s := range []string{"", "### New\n\n- A Security page.", "### Security page\n", "Read ### Security", "#### Security"} {
		if fixesSecurity(s) {
			t.Errorf("%q fixes a security problem", s)
		}
	}
	for _, s := range []string{"", "\n\n", "### New\n\nText", "- One thing", "<img src=x>"} {
		if got := summary(s); got != "" {
			t.Errorf("summary of %q = %q", s, got)
		}
	}
	if got := []rune(summary(strings.Repeat("é", 2000))); len(got) != 600 {
		t.Errorf("a long summary has %d letters", len(got))
	}

	// One that was skipped counts, one that runs, a draft or a try-out does not.
	list := `[{"tag_name":"v2.2.0","body":"All new."},{"tag_name":"v2.1.0","body":"%s"},
		{"tag_name":"v2.3.0","draft":true,"body":"### Security"},{"tag_name":"v2.3.0-rc.1","prerelease":true,"body":"### Security"},
		{"tag_name":"v2.0.0","body":"### Security"}]`
	for body, want := range map[string]bool{"### Security": true, "Nothing": false} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintf(w, list, body) }))
		got, err := Source{API: srv.URL, Repo: "o/r"}.SecuritySince(context.Background(), "v2.0.0")
		srv.Close()
		if err != nil || got != want {
			t.Errorf("security since v2.0.0 with %q = %v, %v", body, got, err)
		}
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

func (f *fakeSystem) Output(_ context.Context, name string, args ...string) (string, error) {
	if name == "docker" && args[0] == "container" {
		return "", errors.New("no such container")
	}
	return "0", nil
}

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
	if err := copyFile(bin, bin+".previous"); err != nil {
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
	if got, want := steps(sys.calls), "systemctl stop slipd, dump, systemctl stop slipd, systemctl start slipd"; got != want {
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
	if got, want := steps(sys.calls), "systemctl stop slipd, dump, systemctl stop slipd, systemctl start slipd, systemctl stop slipd, restore, systemctl start slipd"; got != want {
		t.Errorf("steps = %s, want %s", got, want)
	}
	if data, _ := os.ReadFile(p.Binary); string(data) != "v1.0.0" {
		t.Errorf("after the rollback slipd is %q", data)
	}
	if sys.running != "v1.0.0" {
		t.Errorf("running %q", sys.running)
	}
	if _, err := os.Stat(PlanPath(p.DataDir)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the plan, with the database's password, was kept: %v", err)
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
	// the message says where the dump is. The slipd that fits the database as
	// it is stays.
	p, sys = plan(t)
	sys.broken = "v1.1.0"
	calls := 0
	restoreFails := &failingRestore{fakeSystem: sys, calls: &calls}
	st = Apply(ctx, p, restoreFails, io.Discard)
	if st.State != StateFailed || !strings.Contains(st.Message, "slipd-v1.0.0.dump") || !strings.Contains(st.Message, "upgrade undo") {
		t.Fatalf("status = %+v", st)
	}
	if data, _ := os.ReadFile(p.Binary); string(data) != "v1.1.0" || sys.running != "v1.1.0" {
		t.Errorf("slipd is %q, running %q, on the database of v1.1.0", data, sys.running)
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
	src := release(t, "v2", map[string]string{slipd: "slipd v2", "slip-agent-linux-amd64": "agent v2"})
	folder := Source{Dir: src, Verify: fakeVerify}
	versionOf = func(_ context.Context, path string) (string, error) {
		data, err := os.ReadFile(path)
		return strings.TrimPrefix(string(data), "slipd "), err
	}
	t.Cleanup(func() { versionOf = BinaryVersion })
	realPostgres := postgresOf
	postgresOf = func(context.Context, string) string { return "postgres:17.99-trixie" }
	t.Cleanup(func() { postgresOf = realPostgres })
	data := t.TempDir()
	var launched string
	st := &Status{ID: "u1", From: "v1", StartedBy: "me", StartedAt: time.Now()}
	err := Start(ctx, Prepare{
		Source: folder,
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
		p.New != filepath.Join(ReleaseDir(data, "v2"), slipd) || p.Postgres != "postgres:17.99-trixie" {
		t.Errorf("plan = %+v, %v", p, err)
	}
	if fi, err := os.Stat(launched); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Errorf("plan file: %v %v", fi, err)
	}

	// The same version, and a binary that says it is another, are refused
	// before anything stops.
	st = &Status{ID: "u2", From: "v2"}
	if err := Start(ctx, Prepare{Source: folder, Plan: Plan{DataDir: data}, From: "v2",
		Launch: func(context.Context, string) error { t.Error("launched"); return nil }}, st); err == nil || st.State != StateFailed {
		t.Errorf("same version: %v %+v", err, st)
	}
	st = &Status{ID: "u3", From: "v1"}
	if err := Start(ctx, Prepare{Source: folder, Version: "v3", Plan: Plan{DataDir: t.TempDir()}, From: "v1",
		Launch: func(context.Context, string) error { t.Error("launched"); return nil }}, st); err == nil || !strings.Contains(err.Error(), "not v3") {
		t.Errorf("wrong version: %v", err)
	}
	liar := release(t, "v4", map[string]string{slipd: "slipd v5"})
	if err := Start(ctx, Prepare{Source: Source{Dir: liar, Verify: fakeVerify}, Plan: Plan{DataDir: t.TempDir()}, From: "v1",
		Launch: func(context.Context, string) error { t.Error("launched"); return nil }}, &Status{}); err == nil || !strings.Contains(err.Error(), "not v4") {
		t.Errorf("a binary of another version than its signature: %v", err)
	}

	// A failed backup of the control plane stops it too.
	st = &Status{ID: "u4", From: "v1"}
	backedUp := false
	if err := Start(ctx, Prepare{Source: folder, Plan: Plan{DataDir: t.TempDir()}, From: "v1",
		Backup: func(context.Context) error { backedUp = true; return errors.New("bucket gone") },
		Launch: func(context.Context, string) error { t.Error("launched"); return nil }}, st); err == nil ||
		!backedUp || st.State != StateFailed || st.Message != "bucket gone" {
		t.Errorf("failed backup: %v %+v", err, st)
	}
}

// Nothing is kept, and nothing is run, from a release whose signature is
// missing, is of other files or is of another version.
func TestSignatures(t *testing.T) {
	ctx := context.Background()
	slipd := "slipd-linux-" + runtime.GOARCH
	files := map[string]string{slipd: "slipd v2"}
	ran := 0
	versionOf = func(context.Context, string) (string, error) { ran++; return "v2.0.0", nil }
	t.Cleanup(func() { versionOf = BinaryVersion })

	unsigned := release(t, "v2.0.0", files)
	if err := os.Remove(filepath.Join(unsigned, SumsSignature)); err != nil {
		t.Fatal(err)
	}
	forged := release(t, "v2.0.0", files)
	if err := os.WriteFile(filepath.Join(forged, SumsSignature), signature("v2.0.0", []byte("other sums")), 0o644); err != nil {
		t.Fatal(err)
	}
	older := release(t, "v1.0.0", files)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dir := map[string]string{"v2.0.0": unsigned, "v2.0.1": forged, "v2.0.2": older}[filepath.Base(filepath.Dir(r.URL.Path))]
		if dir == "" {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, filepath.Join(dir, filepath.Base(r.URL.Path)))
	}))
	defer srv.Close()
	web := Source{Web: srv.URL, Repo: "o/r", Verify: fakeVerify}

	for _, tc := range []struct {
		name    string
		source  Source
		version string
		want    string
	}{
		{"a download without a signature", web, "v2.0.0", "no usable signature"},
		// --unsigned is for folders: it does not let a download through.
		{"a download without a signature, unsigned allowed", Source{Web: srv.URL, Repo: "o/r", Verify: fakeVerify, Unsigned: true}, "v2.0.0", "no usable signature"},
		{"a signature of something else", web, "v2.0.1", "does not check out"},
		{"an older release served as this one", web, "v2.0.2", "signed for v1.0.0"},
		{"a folder without a signature", Source{Dir: unsigned, Verify: fakeVerify}, "v2.0.0", "--unsigned"},
		{"a folder with a bad signature, unsigned allowed", Source{Dir: forged, Verify: fakeVerify, Unsigned: true}, "v2.0.0", "does not check out"},
		{"nothing to check with", Source{Dir: older}, "v1.0.0", "cannot check"},
	} {
		into := t.TempDir()
		if _, err := tc.source.Fetch(ctx, tc.version, into, []string{slipd}, nil); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
		if left, _ := os.ReadDir(into); len(left) != 0 {
			t.Errorf("%s: kept %v", tc.name, left)
		}
	}

	// Without a version the folder is not run to ask it until it is checked.
	for _, dir := range []string{unsigned, forged} {
		if err := Start(ctx, Prepare{Source: Source{Dir: dir, Verify: fakeVerify}, Plan: Plan{DataDir: t.TempDir()}, From: "v1.0.0",
			Launch: func(context.Context, string) error { t.Error("launched"); return nil }}, &Status{}); err == nil {
			t.Errorf("%s was upgraded to", dir)
		}
	}
	if ran != 0 {
		t.Errorf("an unchecked binary was run %d times", ran)
	}

	// An unsigned folder that was asked for still works.
	b, err := (Source{Dir: unsigned, Unsigned: true}).Fetch(ctx, "v2.0.0", t.TempDir(), []string{slipd}, nil)
	if err != nil || len(b.Files) != 1 {
		t.Errorf("unsigned: %+v, %v", b, err)
	}
}

// A signed release that is older than the running one is only installed when
// asked for, and without a version the latest release is the target.
func TestStartVersions(t *testing.T) {
	ctx := context.Background()
	slipd := "slipd-linux-" + runtime.GOARCH
	older := release(t, "v1.0.0", map[string]string{slipd: "slipd v1.0.0"})
	versionOf = func(_ context.Context, path string) (string, error) {
		data, err := os.ReadFile(path)
		return strings.TrimPrefix(string(data), "slipd "), err
	}
	t.Cleanup(func() { versionOf = BinaryVersion })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/o/r/releases/latest" {
			fmt.Fprint(w, `{"tag_name":"v1.0.0"}`)
			return
		}
		http.ServeFile(w, r, filepath.Join(older, filepath.Base(r.URL.Path)))
	}))
	defer srv.Close()
	web := Source{API: srv.URL, Web: srv.URL, Repo: "o/r", Verify: fakeVerify}

	start := func(source Source, version, from string, downgrade bool) (*Status, bool, error) {
		launched := false
		st := &Status{ID: "u", From: from}
		err := Start(ctx, Prepare{Source: source, Version: version, From: from, AllowDowngrade: downgrade,
			Plan:   Plan{DataDir: t.TempDir()},
			Launch: func(context.Context, string) error { launched = true; return nil }}, st)
		return st, launched, err
	}
	for name, source := range map[string]Source{"a folder": {Dir: older, Verify: fakeVerify}, "a download": web} {
		for _, version := range []string{"", "v1.0.0"} {
			_, launched, err := start(source, version, "v2.0.0", false)
			if launched || err == nil || !strings.Contains(err.Error(), "--allow-downgrade") {
				t.Errorf("%s, version %q: went back without being asked: %v", name, version, err)
			}
			if st, launched, err := start(source, version, "v2.0.0", true); err != nil || !launched || st.To != "v1.0.0" {
				t.Errorf("%s, version %q: a downgrade asked for: %+v %v", name, version, st, err)
			}
		}
	}
	// Without a version, a download is the latest release.
	if st, launched, err := start(web, "", "v0.9.0", false); err != nil || !launched || st.To != "v1.0.0" {
		t.Errorf("latest: %+v %v", st, err)
	}
	// A slipd built from source has no version to be older than.
	if _, launched, err := start(web, "v1.0.0", "dev", false); err != nil || !launched {
		t.Errorf("from dev: %v", err)
	}
}

func TestCheckFolder(t *testing.T) {
	ctx := context.Background()
	files := map[string]string{"slipd-linux-amd64": "slipd", "install.sh": "sh"}
	// release() lists "../escape" too, which parseSums leaves out.
	dir := release(t, "v1.0.0", files)
	var out strings.Builder
	if err := CheckFolder(ctx, dir, fakeVerify, "v1.0.0", true, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "signed by the release workflow for v1.0.0") || !strings.Contains(out.String(), "ok  install.sh") {
		t.Errorf("out = %s", out.String())
	}
	if err := CheckFolder(ctx, dir, fakeVerify, "v1.0.1", false, io.Discard); err == nil {
		t.Error("accepted as another version")
	}

	change := func(name string, body []byte) {
		t.Helper()
		dir = release(t, "v1.0.0", files)
		path := filepath.Join(dir, name)
		if body == nil {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(path, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	check := func(name string, complete bool, want string) {
		t.Helper()
		err := CheckFolder(ctx, dir, fakeVerify, "", complete, io.Discard)
		switch {
		case want == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%s: %v, want %q", name, err, want)
		}
	}
	change("install.sh", []byte("evil"))
	check("a changed file", false, "checksum")
	// Someone who fetched only some of the files can still check them.
	change("install.sh", nil)
	check("one file missing", false, "")
	check("one file missing, complete", true, "missing")
	change("install.sh"+signatureSuffix, nil)
	check("no signature of its own", false, "")
	check("no signature of its own, complete", true, "no signature")
	change("install.sh"+signatureSuffix, signature("v0.9.0", []byte("sh")))
	check("its own signature is another release's", false, "install.sh")
	change("extra", []byte("x"))
	check("a file nothing lists, complete", true, "not listed")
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
