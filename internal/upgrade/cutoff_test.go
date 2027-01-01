package upgrade

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// server stands in for a server that can lose power at any command: its
// programs, slipd's database and its Postgres containers.
type server struct {
	t *testing.T
	p Plan
	// db is the version of the slipd that changed the database last. Each start
	// of a slipd adds to writes. dumps are the saved ones.
	db     database
	dumps  map[string]database
	up     string // the version that runs
	broken string // a version that never answers

	containers map[string]container
	badImage   string // a Postgres that does not start

	commands int
	cutAt    int    // the power goes at this command; 0 never
	after    bool   // once it is done, rather than before
	state    string // what systemd says of the server
}

type database struct {
	schema string
	writes int
}

type container struct {
	image   string
	running bool
}

type powerCut struct{}

func (s *server) cut(after bool) {
	if s.commands == s.cutAt && after == s.after {
		panic(powerCut{})
	}
}

func (s *server) boot(version string) {
	s.t.Helper()
	if !s.containers[postgresContainer].running {
		return // it tries again until Postgres is there
	}
	if s.db.schema == "" {
		s.t.Errorf("slipd %s started on an empty database", version)
	}
	if version == s.p.From && s.db.schema == s.p.To {
		s.t.Errorf("slipd %s started on the database of %s", version, s.db.schema)
	}
	s.up, s.db = version, database{version, s.db.writes + 1}
}

func (s *server) installed() string {
	data, _ := os.ReadFile(s.p.Binary)
	return string(data)
}

func (s *server) Run(ctx context.Context, env []string, name string, args ...string) error {
	s.commands++
	s.cut(false)
	err := s.do(env, name, args)
	s.cut(true)
	return err
}

func (s *server) do(env []string, name string, args []string) error {
	switch call := name + " " + strings.Join(args, " "); {
	case strings.HasPrefix(call, "systemctl stop"):
		s.up = ""
	case strings.HasPrefix(call, "systemctl start"):
		if s.up == "" {
			s.boot(s.installed())
		}
	case strings.Contains(call, "pg_dump"):
		if s.up != "" {
			s.t.Error("the database is saved while slipd runs")
		}
		s.dumps[dumpOf(env)] = s.db
	case strings.Contains(call, "pg_restore"):
		if s.up != "" {
			s.t.Error("the database is put back while slipd runs")
		}
		d, ok := s.dumps[dumpOf(env)]
		if !ok {
			return errors.New("no such dump")
		}
		s.db = d
	case strings.HasPrefix(call, "docker stop"):
		c := s.containers[args[len(args)-1]]
		c.running = false
		s.containers[args[len(args)-1]] = c
	case strings.HasPrefix(call, "docker start"):
		s.containers[args[1]] = container{s.containers[args[1]].image, true}
	case strings.HasPrefix(call, "docker rename"):
		s.containers[args[2]] = s.containers[args[1]]
		delete(s.containers, args[1])
	case strings.HasPrefix(call, "docker rm"):
		delete(s.containers, args[len(args)-1])
	case strings.HasPrefix(call, "docker run -d"):
		s.containers[postgresContainer] = container{args[len(args)-1], true}
	}
	n := 0
	for _, c := range s.containers {
		if c.running {
			n++
		}
	}
	if n > 1 {
		s.t.Error("two Postgres run on the same files")
	}
	return nil
}

func dumpOf(env []string) string {
	for _, e := range env {
		if name, ok := strings.CutPrefix(e, "DUMP="); ok {
			return name
		}
	}
	return ""
}

func (s *server) Output(_ context.Context, name string, args ...string) (string, error) {
	s.commands++
	s.cut(false)
	switch call := name + " " + strings.Join(args, " "); {
	case strings.HasPrefix(call, "systemctl is-system-running"):
		return s.state, nil
	case strings.HasPrefix(call, "docker container inspect"):
		if _, ok := s.containers[args[len(args)-1]]; !ok {
			return "", errors.New("no such container")
		}
		return postgresAsMade, nil
	case strings.Contains(call, "postgres --version"):
		image := args[2]
		if args[0] == "exec" {
			image = s.containers[postgresContainer].image
		}
		return fmt.Sprintf("postgres (PostgreSQL) %s (Debian %[1]s-1.pgdg13+1)", strings.TrimPrefix(image, "postgres:")), nil
	case strings.Contains(call, "pg_isready"):
		if c := s.containers[postgresContainer]; !c.running || c.image == s.badImage {
			return "", errors.New("no response")
		}
	}
	return "0", nil
}

func (s *server) Version(context.Context, string) (string, error) {
	if s.up == "" || s.up == s.broken {
		return "", errors.New("connection refused")
	}
	return s.up, nil
}

// powered runs fn and reports whether the power stayed on.
func powered(fn func()) (on bool) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(powerCut); !ok {
				panic(r)
			}
			on = false
		}
	}()
	fn()
	return true
}

// comeUp is what systemd does when the server comes up: it starts slipd, and
// the upgrade's unit if there is a plan.
func (s *server) comeUp() {
	s.up, s.state = "", "running"
	s.boot(s.installed())
	if plan, err := ReadPlan(PlanPath(s.p.DataDir)); err == nil {
		Apply(context.Background(), plan, s, io.Discard)
	}
}

func newServer(t *testing.T) *server {
	p, _ := plan(t)
	p.Postgres = "postgres:17.9"
	if err := writeJSON(PlanPath(p.DataDir), p); err != nil {
		t.Fatal(err)
	}
	s := &server{t: t, p: p, db: database{"v1.0.0", 1}, up: "v1.0.0", dumps: map[string]database{}, state: "running",
		containers: map[string]container{postgresContainer: {"postgres:17.6", true}}}
	return s
}

func quick(t *testing.T) {
	shorten(t)
	StartTimeout, SettleTime, PollInterval = 4*time.Millisecond, 2*time.Millisecond, time.Millisecond
	env := filepath.Join(t.TempDir(), "postgres.env")
	if err := os.WriteFile(env, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	postgresEnvFile = env
	t.Cleanup(func() { postgresEnvFile = postgresEnv })
}

// Wherever the power goes, and again while the server mends that, one slipd
// runs in the end, on a database that fits it, with nothing lost.
func TestApplyPowerCut(t *testing.T) {
	quick(t)
	for _, broken := range []string{"", "v1.1.0"} {
		want, state := "v1.1.0", StateServers
		if broken != "" {
			want, state = "v1.0.0", StateRolledBack
		}
		cuts := 0
		for first := 1; ; first++ {
			reached := false
			for _, after := range []bool{false, true} {
				for _, second := range []int{0, 3, 9} {
					s := newServer(t)
					s.broken, s.cutAt, s.after = broken, first, after
					if powered(func() { Apply(context.Background(), s.p, s, io.Discard) }) {
						continue
					}
					reached = true
					cuts++
					if s.cutAt = 0; second > 0 {
						s.commands, s.cutAt = 0, second
					}
					if !powered(s.comeUp) {
						s.cutAt = 0
						s.comeUp()
					}
					at := fmt.Sprintf("broken %q, power cut at %d and %d (after %v)", broken, first, second, after)
					st, err := ReadStatus(s.p.DataDir)
					if err != nil || st.State != state {
						t.Fatalf("%s: status %+v, %v", at, st, err)
					}
					if s.up != want || s.installed() != want || s.db.schema != want {
						t.Errorf("%s: %q runs, %q is installed, the database is of %q", at, s.up, s.installed(), s.db.schema)
					}
					if s.db.writes < 2 {
						t.Errorf("%s: the database lost what was in it", at)
					}
					if c := s.containers[postgresContainer]; !c.running || len(s.containers) != 1 {
						t.Errorf("%s: containers %+v", at, s.containers)
					}
					if _, err := os.Stat(PlanPath(s.p.DataDir)); err == nil {
						t.Errorf("%s: the plan was kept", at)
					}
				}
			}
			if !reached {
				break
			}
		}
		if cuts < 60 {
			t.Errorf("only %d cuts were tried", cuts)
		}
	}
}

// What the old slipd did after it was put back must stay when the server goes
// down once more.
func TestUndoneOnce(t *testing.T) {
	quick(t)
	s := newServer(t)
	s.p.Step, s.p.Reason = stepUndone, "the new slipd did not answer"
	if err := writeJSON(PlanPath(s.p.DataDir), s.p); err != nil {
		t.Fatal(err)
	}
	s.dumps[dumpName("v1.0.0")] = database{"v1.0.0", 1}
	s.db.writes = 7
	s.comeUp()
	if s.db.writes < 8 || s.up != "v1.0.0" {
		t.Errorf("database %+v, running %q", s.db, s.up)
	}
}

// Docker may still hold the name of the container that was cut off.
func TestApplyNameTaken(t *testing.T) {
	quick(t)
	for taken, want := range map[int]string{3: StateServers, 1000: StateRolledBack} {
		s := &nameTaken{server: newServer(t), times: taken}
		st := Apply(context.Background(), s.p, s, io.Discard)
		if st.State != want || s.up == "" {
			t.Errorf("taken %d times: status %+v, running %q", taken, st, s.up)
		}
	}
}

type nameTaken struct {
	*server
	times int
}

type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("exit status %d", int(e)) }
func (e exitCode) ExitCode() int { return int(e) }

func (s *nameTaken) Run(ctx context.Context, env []string, name string, args ...string) error {
	if s.times > 0 && strings.Contains(strings.Join(args, " "), "--name "+helperContainer) {
		s.times--
		return fmt.Errorf("docker run: %w", exitCode(125))
	}
	return s.server.Run(ctx, env, name, args...)
}

// A server that shuts down stops slipd first. That is no reason to go back.
func TestApplyShutdown(t *testing.T) {
	quick(t)
	for name, shutdown := range map[string]func(*server, context.CancelFunc){
		"slipd stops first":     func(s *server, _ context.CancelFunc) { s.state = "stopping" },
		"the helper is stopped": func(_ *server, cancel context.CancelFunc) { cancel() },
	} {
		s := newServer(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		sys := &stopping{server: s, stop: func() { shutdown(s, cancel); s.up = "" }}
		st := Apply(ctx, s.p, sys, io.Discard)
		if st.State != StateUpgrading || s.db.schema != "v1.1.0" {
			t.Fatalf("%s: status %+v, database %+v", name, st, s.db)
		}
		s.comeUp()
		if st, _ := ReadStatus(s.p.DataDir); st.State != StateServers || s.up != "v1.1.0" {
			t.Errorf("%s: after the restart %+v, running %q", name, st, s.up)
		}
	}
}

// stopping is a server that goes down once the new slipd has answered.
type stopping struct {
	*server
	stop  func()
	asked int
}

func (s *stopping) Version(ctx context.Context, url string) (string, error) {
	if s.asked++; s.asked == 2 {
		s.stop()
	}
	return s.server.Version(ctx, url)
}

// A new slipd that takes the server down each time it starts is not tried for
// ever.
func TestApplyGivesUp(t *testing.T) {
	quick(t)
	s := newServer(t)
	s.p.Step, s.p.Checks = stepCheck, maxChecks
	s.dumps[dumpName("v1.0.0")] = s.db
	s.db.schema = "v1.1.0"
	if err := os.WriteFile(s.p.Binary, []byte("v1.1.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	s.up = ""
	st := Apply(context.Background(), s.p, s, io.Discard)
	if st.State != StateRolledBack || !strings.Contains(st.Message, "cut off 3 times") || s.up != "v1.0.0" {
		t.Errorf("status %+v, running %q", st, s.up)
	}
}

// A new slipd that cannot be put in place leaves the old one, and the database
// that one left, also if the new one had run before the server went down.
func TestApplyCannotInstall(t *testing.T) {
	quick(t)
	for _, ran := range []bool{false, true} {
		s := newServer(t)
		s.p.Step = stepInstall
		s.dumps[dumpName("v1.0.0")] = s.db
		if ran {
			if err := copyFile(s.p.New, s.p.Binary); err != nil {
				t.Fatal(err)
			}
			s.boot("v1.1.0")
		}
		if err := os.Remove(s.p.New); err != nil {
			t.Fatal(err)
		}
		st := Apply(context.Background(), s.p, s, io.Discard)
		if st.State != StateRolledBack || !strings.Contains(st.Message, "could not install") || s.up != "v1.0.0" || s.db.schema != "v1.0.0" {
			t.Errorf("ran %v: status %+v, running %q on %+v", ran, st, s.up, s.db)
		}
	}
}

// slow is a server whose new slipd changes its database before it answers.
type slow struct {
	*server
	// takes is how long, from when it is first asked.
	takes time.Duration
	asked time.Time
}

func (s *slow) Version(ctx context.Context, url string) (string, error) {
	if s.up == "v1.1.0" {
		if s.asked.IsZero() {
			s.asked = time.Now()
		}
		if time.Since(s.asked) < s.takes {
			return "", errors.New("connection refused")
		}
	}
	return s.server.Version(ctx, url)
}

// A change of the database that takes long is waited for, a slipd that hangs
// is not, and neither is a change that never ends.
func TestApplyLongMigration(t *testing.T) {
	quick(t)
	migrationBeat = time.Millisecond
	StartTimeout = 100 * time.Millisecond // a beat may be missed on a busy computer
	t.Cleanup(func() { migrationBeat, MigrateTimeout = 5*time.Second, 30*time.Minute })
	for _, tc := range []struct {
		name     string
		notes    bool
		takes    time.Duration
		longest  time.Duration
		want     string
		contains string
	}{
		{"it says so", true, 400 * time.Millisecond, time.Minute, StateServers, ""},
		{"it says nothing", false, time.Hour, time.Minute, StateRolledBack, "did not answer"},
		{"it never ends", true, time.Hour, 20 * time.Millisecond, StateRolledBack, "0080_big"},
	} {
		MigrateTimeout = tc.longest
		s := newServer(t)
		done := func() {}
		if tc.notes {
			var at func(string)
			at, done = NoteMigrations(s.p.DataDir)
			at("0080_big")
		}
		st := Apply(context.Background(), s.p, &slow{server: s, takes: tc.takes}, io.Discard)
		done()
		if st.State != tc.want || !strings.Contains(st.Message, tc.contains) {
			t.Errorf("%s: %+v", tc.name, st)
		}
		if _, err := os.Stat(filepath.Join(Dir(s.p.DataDir), migrationFile)); err == nil {
			t.Errorf("%s: the note stayed", tc.name)
		}
	}
	// A slipd that was killed leaves its note, which says nothing any more.
	data := t.TempDir()
	if err := writeJSON(filepath.Join(Dir(data), migrationFile), migration{Name: "x", At: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if m := migrating(data); m != "" {
		t.Errorf("still at %q", m)
	}
}

func TestPostgresMoves(t *testing.T) {
	quick(t)
	run := func(change func(*server)) *server {
		s := newServer(t)
		change(s)
		if st := Apply(context.Background(), s.p, s, io.Discard); st.State != StateServers {
			t.Errorf("status %+v", st)
		}
		if len(s.containers) != 1 || !s.containers[postgresContainer].running {
			t.Errorf("containers %+v", s.containers)
		}
		return s
	}
	for want, change := range map[string]func(*server){
		"postgres:17.9": func(*server) {},
		// Not to an older one, not to another major version, and back from one
		// that does not start.
		"postgres:17.12": func(s *server) { s.containers[postgresContainer] = container{"postgres:17.12", true} },
		"postgres:16.9":  func(s *server) { s.containers[postgresContainer] = container{"postgres:16.9", true} },
		"postgres:17.6":  func(s *server) { s.badImage = "postgres:17.9" },
	} {
		if got := run(change).containers[postgresContainer].image; got != want {
			t.Errorf("Postgres runs from %s, want %s", got, want)
		}
	}

	same := "postgres (PostgreSQL) 17.6 (Debian 17.6-1.pgdg13+1)"
	for gets, want := range map[string]string{
		"postgres (PostgreSQL) 17.12 (Debian 17.12-1.pgdg13+1)": "",
		same: "-",
		"postgres (PostgreSQL) 17.12 (Debian 17.12-1.pgdg12+1)": "on Debian",
		"postgres (PostgreSQL) 18.1 (Debian 18.1-1.pgdg13+1)":   "on Debian",
		"postgres (PostgreSQL) 17.12":                           "cannot tell",
	} {
		if got := samePostgres(same, gets); (want == "" || want == "-") && got != want || !strings.Contains(got, want) {
			t.Errorf("%s: %q, want %q", gets, got, want)
		}
	}
}

// The installer starts new servers from the same Postgres, in the same way.
func TestPostgresAsInstalled(t *testing.T) {
	data, err := os.ReadFile("../../deploy/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`PG_IMAGE="` + PostgresImage + `"`, `PG_CONTAINER="` + postgresContainer + `"`, `PG_PORT="5439"`, `ETC="/etc/slipway"`,
		`--env-file "$ETC/postgres.env"`, `-v slipway-postgres:/var/lib/postgresql/data`, `-p "127.0.0.1:$PG_PORT:5432"`,
		`--log-driver json-file --log-opt max-size=10m --log-opt max-file=3 --oom-score-adj -500`,
	} {
		if !strings.Contains(string(data), want) {
			t.Errorf("install.sh has no %s", want)
		}
	}
}

func TestUndo(t *testing.T) {
	quick(t)
	ctx := context.Background()
	versionOf = func(_ context.Context, path string) (string, error) {
		data, err := os.ReadFile(path)
		return string(data), err
	}
	t.Cleanup(func() { versionOf = BinaryVersion })
	s := newServer(t)
	if _, err := CanUndo(ctx, s.p); err == nil || !strings.Contains(err.Error(), "already back") {
		t.Errorf("before any upgrade: %v", err)
	}
	if st := Apply(ctx, s.p, s, io.Discard); st.State != StateServers {
		t.Fatalf("status %+v", st)
	}
	if _, err := CanUndo(ctx, s.p); err == nil || !strings.Contains(err.Error(), "was not kept") {
		t.Errorf("without the dump: %v", err)
	}
	// The fake keeps its dumps in memory.
	if err := os.WriteFile(filepath.Join(Dir(s.p.DataDir), dumpName("v1.0.0")), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s.p.Postgres = ""
	st, err := Undo(ctx, s.p, "root", func(context.Context, string) error { return nil })
	if err != nil || st.From != "v1.0.0" || st.To != "v1.1.0" || st.State != StateRollingBack {
		t.Fatalf("undo = %+v, %v", st, err)
	}
	if _, err := Undo(ctx, s.p, "root", nil); err == nil || !strings.Contains(err.Error(), "under way") {
		t.Errorf("a second one meanwhile: %v", err)
	}
	p, err := ReadPlan(PlanPath(s.p.DataDir))
	if err != nil || p.Helper == p.Binary+".previous" {
		t.Fatalf("plan %+v, %v", p, err)
	}
	before := s.db
	if st = Apply(ctx, p, s, io.Discard); st.State != StateRolledBack || !strings.Contains(st.Message, "undone by root") {
		t.Errorf("status %+v", st)
	}
	if s.up != "v1.0.0" || s.installed() != "v1.0.0" || s.db.schema != "v1.0.0" {
		t.Errorf("%q runs, %q is installed, database %+v", s.up, s.installed(), s.db)
	}
	if s.dumps[dumpName("v1.1.0")] != before {
		t.Errorf("what v1.1.0 had was not saved: %+v", s.dumps)
	}
}

func TestKeepDumps(t *testing.T) {
	dir := t.TempDir()
	for i, name := range []string{"slipd-v1.dump", "slipd-v3.dump", "slipd-v2.dump", "slipd-v4.dump.partial"} {
		path := filepath.Join(dir, name)
		at := time.Now().Add(time.Duration(i-10) * time.Hour)
		if err := errors.Join(os.WriteFile(path, nil, 0o600), os.Chtimes(path, at, at)); err != nil {
			t.Fatal(err)
		}
	}
	keepDumps(dir)
	left, _ := filepath.Glob(filepath.Join(dir, "*"))
	if len(left) != 3 || filepath.Base(left[0]) != "slipd-v2.dump" || filepath.Base(left[1]) != "slipd-v3.dump" {
		t.Errorf("left %v", left)
	}
}

func TestApplyUnit(t *testing.T) {
	got := applyUnit(Plan{To: "v2.0.0", Unit: "slipd", Helper: "/usr/local/bin/slipd.previous"}, "/srv/100% mine/plan.json")
	for _, want := range []string{
		"ConditionPathExists=/srv/100%% mine/plan.json\n",
		`ExecStart="/usr/local/bin/slipd.previous" upgrade apply --plan "/srv/100%% mine/plan.json"` + "\n",
		"Restart=on-failure\n", "WantedBy=multi-user.target\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
}

// The script puts the dump back in one transaction, which ends only after the
// whole of it was read.
func TestRestoreScript(t *testing.T) {
	order := []string{"pg_isready", "BEGIN; DROP SCHEMA public", "pg_restore", " &&\n", "generation + 1000000", "COMMIT", "touch /tmp/whole", "| psql", "ON_ERROR_STOP=1", "&& test -e /tmp/whole"}
	at := 0
	for _, want := range order {
		i := strings.Index(restoreScript[at:], want)
		if i < 0 {
			t.Fatalf("%q is missing, or not in its place, in\n%s", want, restoreScript)
		}
		at += i
	}
	if strings.Count(restoreScript, "COMMIT") != 1 {
		t.Errorf("commits more than once:\n%s", restoreScript)
	}
}
