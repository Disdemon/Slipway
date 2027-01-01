package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
	"github.com/Disdemon/DokForge/internal/docker"
)

// shellDocker runs what is run in a container here, with stand-ins for the
// engines' tools. Each database is a folder in db, whose file t has how many
// tables and rows it holds, and who may use it.
type shellDocker struct {
	t       *testing.T
	dir     string
	created int
	// before is called before each command.
	before func(script string)
}

var standIns = map[string]string{
	"psql": `d= q= n=
while [ $# -gt 0 ]; do case $1 in -d) d=$2; shift ;; -c) q=$2; shift ;; -v) case $2 in n=*) n=${2#n=} ;; esac; shift ;; -F|-U) shift ;; esac; shift; done
case $d in "dbname='"*) d=${d#"dbname='"}; d=$(printf '%s' "${d%"'"}" | sed "s/\\\\\\(.\\)/\\1/g") ;; esac
[ -d "$S/db/$d" ] || { echo "no database $d" >&2; exit 2; }
[ -n "$q" ] || q=$(cat)
each() { for f in "$S/db/$POSTGRES_DB" "$S"/db/*; do f=${f##*/}
  if [ "$f" = "$POSTGRES_DB" ]; then [ -z "$seen" ] || continue; seen=1; fi
  case $f in template*) continue ;; postgres) case $q in *"datname <> 'postgres'"*) continue ;; esac ;; esac
  "$1" "$f"; done; }
hex() { k=db; [ -e "$S/db/$1/closed" ] && k=closed; printf '%s %s\n' "$k" "$(printf '%s' "$1" | od -An -tx1 | tr -d ' \n')"; }
conn() { [ -e "$S/db/$1/closed" ] || printf "dbname='%s'\n" "$(printf '%s' "$1" | sed "s/['\\\\]/\\\\&/g")"; }
plain() { [ -e "$S/db/$1/closed" ] || printf '%s\n' "$1"; }
case $q in
  *"'hex'"*) each hex ;;
  *"'dbname='"*) each conn ;;
  *relkind\ IN*) cat "$S/db/$d/holds" ;;
  *query_to_xml*) cut -d' ' -f1,2 "$S/db/$d/t" ;;
  *":'n'"*) if [ -d "$S/db/$n" ]; then echo 1; else echo 0; fi ;;
  "SELECT datname"*) each plain ;;
  *) echo "what is $q" >&2; exit 1 ;;
esac`,
	"pg_dump": `d= f=
while [ $# -gt 0 ]; do case $1 in -d) d=$2; shift ;; -U) shift ;; --file=*) f=${1#--file=} ;; esac; shift; done
case $d in "dbname='"*) d=${d#"dbname='"}; d=$(printf '%s' "${d%"'"}" | sed "s/\\\\\\(.\\)/\\1/g") ;; esac
[ -e "$S/db/$d/t" ] || { echo "pg_dump: error: no database $d" >&2; exit 1; }
if [ -n "$f" ]; then exec > "$f"; fi
printf 'PGDMP%s' "$(cat "$S/db/$d/t")"`,
	"pg_restore": `d= acl=1
while [ $# -gt 0 ]; do case $1 in -d) d=$2; shift ;; -U) shift ;; --no-acl) acl= ;; -*) ;; *) f=$1 ;; esac; shift; done
case $d in "dbname='"*) d=${d#"dbname='"}; d=$(printf '%s' "${d%"'"}" | sed "s/\\\\\\(.\\)/\\1/g") ;; esac
IFS= read -r x < "$f"; x=${x#PGDMP}
case $x in *broken*) echo "pg_restore: error: broken" >&2; exit 1 ;; esac
who=$(printf '%s' "$x" | cut -d' ' -f3)
if [ -n "$acl$who" ] && [ -n "$who" ] && [ -n "$acl" ] && [ ! -e "$S/role.$who" ]; then echo "pg_restore: error: ERROR:  role \"$who\" does not exist" >&2; exit 1; fi
printf '%s\n' "$x" > "$S/db/$d/t"`,
	"createdb": `for n; do :; done; mkdir "$S/db/$n"`,
	"dropdb":   `for n; do :; done; rm -r "$S/db/$n"`,
	"mysql": `q=; while [ $# -gt 0 ]; do case $1 in -e) q=$2; shift ;; esac; shift; done
[ -n "$q" ] || q=$(cat)
case $q in
  *HEX*) for f in "$S"/db/*; do printf 'db %s\n' "$(printf '%s' "${f##*/}" | od -An -tx1 | tr -d ' \n')"; done ;;
  "SELECT schema_name"*) for f in "$S"/db/*; do printf '%s\n' "${f##*/}"; done ;;
  *information_schema.tables*) for f in "$S"/db/*; do [ -s "$f/t" ] && printf 'count %s;\n' "${f##*/}"; done; true ;;
  *) printf '%s\n' "$q" | while read -r x n; do cat "$S/db/${n%;}/t"; done ;;
esac`,
	"mysqldump": `while [ "$1" != -- ]; do shift; done; shift; for n; do printf 'use %s: %s\n' "$n" "$(cat "$S/db/$n/t")"; done`,
}

func newShellDocker(t *testing.T, dbs map[string]string) *shellDocker {
	t.Helper()
	shells(t)
	d := &shellDocker{t: t, dir: t.TempDir()}
	for _, sub := range []string{"bin", "db", "tmp"} {
		if err := os.Mkdir(filepath.Join(d.dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, script := range standIns {
		d.put("bin/"+name, "#!/bin/sh\n"+script+"\n")
	}
	for name, holds := range dbs {
		d.make(name, holds)
	}
	return d
}

func (d *shellDocker) put(name, content string) {
	d.t.Helper()
	if err := os.WriteFile(filepath.Join(d.dir, name), []byte(content), 0o755); err != nil {
		d.t.Fatal(err)
	}
}

func (d *shellDocker) make(name, holds string) {
	d.t.Helper()
	if err := os.MkdirAll(filepath.Join(d.dir, "db", name), 0o755); err != nil {
		d.t.Fatal(err)
	}
	d.put("db/"+name+"/t", holds+"\n")
}

// holds is what every database holds.
func (d *shellDocker) holds() map[string]string {
	d.t.Helper()
	list, err := os.ReadDir(filepath.Join(d.dir, "db"))
	if err != nil {
		d.t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range list {
		b, _ := os.ReadFile(filepath.Join(d.dir, "db", e.Name(), "t"))
		out[e.Name()] = strings.TrimSpace(string(b))
	}
	return out
}

func (d *shellDocker) wipe() {
	d.t.Helper()
	if err := os.RemoveAll(filepath.Join(d.dir, "db")); err != nil {
		d.t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(d.dir, "db"), 0o755); err != nil {
		d.t.Fatal(err)
	}
}

func (d *shellDocker) Exec(_ context.Context, _ string, cmd, env []string, stdout, stderr io.Writer) (int, error) {
	cmd = slices.Clone(cmd)
	cmd[2] = strings.ReplaceAll(cmd[2], "/tmp/", `$S/tmp/`)
	if d.before != nil {
		d.before(strings.Join(cmd, " "))
	}
	// In a file: what passes arguments on Windows takes quotes out of them.
	script := `S=$(pwd); export S TMPDIR="$S/tmp" PATH="$S/bin:$PATH"; exec`
	for _, a := range cmd {
		script += " '" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	d.put("run", script+"\n")
	c := exec.Command("sh", "run")
	c.Dir = d.dir
	c.Env = append(append(os.Environ(), "POSTGRES_DB=app", "POSTGRES_USER=app", "POSTGRES_PASSWORD=x", "MSYS_NO_PATHCONV=1"), env...)
	c.Stdout, c.Stderr = stdout, stderr
	err := c.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), nil
	}
	return 0, err
}

func (d *shellDocker) CopyFile(_ context.Context, _, _, name string, size int64, r io.Reader) error {
	b, err := io.ReadAll(io.LimitReader(r, size))
	if err != nil || int64(len(b)) != size {
		return errors.New("size")
	}
	return os.WriteFile(filepath.Join(d.dir, "tmp", name), b, 0o600)
}

func (d *shellDocker) ListContainers(_ context.Context, labels map[string]string) ([]docker.Container, error) {
	if labels["dokforge.workload"] == "" {
		return nil, nil
	}
	return []docker.Container{{ID: "c1", State: "running"}}, nil
}
func (d *shellDocker) StopContainer(context.Context, string, time.Duration) error { return nil }
func (d *shellDocker) StartContainer(context.Context, string) error               { return nil }

// takes runs a backup of everything and returns what it says and its object.
func (d *shellDocker) backup(engine string) (*agentv1.BackupStatus, []byte) {
	d.t.Helper()
	url, got := store(d.t, nil)
	r := drillRunner(d.t, nil, url, &agentv1.Backup{Workload: "shop-db", Number: 1, Engine: engine, Kind: agentv1.BackupKind_BACKUP_KIND_BACKUP})
	r.Docker = d
	r.Pass(context.Background())
	if left, _ := filepath.Glob(filepath.Join(r.TempDir, "*")); len(left) > 0 {
		d.t.Errorf("left behind: %v", left)
	}
	object, _ := got.Load("/obj")
	raw, _ := object.([]byte)
	return r.Statuses()[0], raw
}

func (d *shellDocker) restore(engine string, object []byte) *agentv1.BackupStatus {
	d.t.Helper()
	url, _ := store(d.t, map[string][]byte{"/obj": object})
	r := drillRunner(d.t, nil, url, &agentv1.Backup{Workload: "shop-db", Number: 2, Engine: engine, Kind: agentv1.BackupKind_BACKUP_KIND_RESTORE})
	r.Docker = d
	r.Pass(context.Background())
	if left, _ := filepath.Glob(filepath.Join(d.dir, "tmp", "*")); len(left) > 0 {
		d.t.Errorf("left in the container: %v", left)
	}
	return r.Statuses()[0]
}

func unzip(t *testing.T, b []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func succeeded(st *agentv1.BackupStatus) bool {
	return st.GetState() == agentv1.BackupState_BACKUP_STATE_SUCCEEDED
}

func equal(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestPostgresOfOneDatabase(t *testing.T) {
	d := newShellDocker(t, map[string]string{"app": "3 120", "postgres": "0 0", "template_gis": "9 9"})
	d.put("db/postgres/holds", "0\n")
	st, object := d.backup("postgres")
	// As it always was: that one's dump, whatever empty ones are beside it.
	if !succeeded(st) || string(unzip(t, object)) != "PGDMP3 120" || !slices.Equal(st.GetDatabases(), []string{"app"}) ||
		st.GetCounts().GetObjects() != 3 || st.GetCounts().GetRows() != 120 || st.GetMessage() != "" {
		t.Fatalf("%v %q", st, unzip(t, object))
	}
	d.make("app", "0 0")
	if st := d.restore("postgres", object); !succeeded(st) || d.holds()["app"] != "3 120" {
		t.Fatalf("%v %v", st, d.holds())
	}
}

func TestPostgresOfSeveralDatabases(t *testing.T) {
	all := map[string]string{"app": "3 120", "stats-2": "2 40", "it's here": "1 7", "postgres": "1 1"}
	d := newShellDocker(t, all)
	d.put("db/postgres/holds", "1\n")
	d.make("shut", "5 5")
	d.put("db/shut/closed", "")
	st, object := d.backup("postgres")
	if !succeeded(st) || !slices.Equal(st.GetDatabases(), []string{"app", "it's here", "postgres", "stats-2"}) ||
		st.GetCounts().GetObjects() != 7 || st.GetCounts().GetRows() != 168 || !strings.Contains(st.GetMessage(), "let nobody in: shut.") {
		t.Fatalf("%v", st)
	}
	// It can be opened by hand: a tar with a dump for each.
	var names []string
	tr := tar.NewReader(bytes.NewReader(unzip(t, object)))
	for h, err := tr.Next(); err == nil; h, err = tr.Next() {
		names = append(names, h.Name)
	}
	if !slices.Equal(names, []string{"app.dump", "it%27s%20here.dump", "postgres.dump", "stats-2.dump"}) {
		t.Fatalf("archive %q", names)
	}
	// On an empty server all of them come back, and one made since stays.
	d.wipe()
	d.make("app", "0 0")
	d.make("later", "8 8")
	st = d.restore("postgres", object)
	all["later"] = "8 8"
	if !succeeded(st) || !equal(d.holds(), all) {
		t.Fatalf("%v %v", st, d.holds())
	}
}

func TestPostgresRestoreWithoutARole(t *testing.T) {
	d := newShellDocker(t, map[string]string{"app": "3 120", "stats": "2 40 anna"})
	st, object := d.backup("postgres")
	if !succeeded(st) {
		t.Fatal(st)
	}
	// While the user is there, what it may do comes back.
	d.put("role.anna", "")
	if st := d.restore("postgres", object); !succeeded(st) || st.GetMessage() != "" {
		t.Fatalf("with the role: %v", st)
	}
	if err := os.Remove(filepath.Join(d.dir, "role.anna")); err != nil {
		t.Fatal(err)
	}
	d.make("stats", "0 0")
	if st := d.restore("postgres", object); !succeeded(st) || !strings.Contains(st.GetMessage(), "Give them their rights again") || d.holds()["stats"] != "2 40 anna" {
		t.Fatalf("without the role: %v %v", st, d.holds())
	}
}

func TestPostgresRestoreThatPartlyFails(t *testing.T) {
	d := newShellDocker(t, map[string]string{"app": "3 120", "bad": "broken", "stats": "2 40"})
	d.put("db/bad/t", "broken\n")
	url, got := store(t, nil)
	r := drillRunner(t, nil, url, &agentv1.Backup{Workload: "shop-db", Number: 1, Engine: "postgres", Kind: agentv1.BackupKind_BACKUP_KIND_BACKUP})
	r.Docker = d
	r.Pass(context.Background())
	object, _ := got.Load("/obj")
	d.wipe()
	d.make("app", "0 0")
	st := d.restore("postgres", object.([]byte))
	if st.GetState() != agentv1.BackupState_BACKUP_STATE_FAILED || !strings.Contains(st.GetMessage(), "the database bad: pg_restore exited with 1") ||
		!strings.Contains(st.GetMessage(), "these were restored: app, stats") {
		t.Fatalf("%v", st)
	}
	// The one that was made for it goes again; the others are there.
	if want := map[string]string{"app": "3 120", "stats": "2 40"}; !equal(d.holds(), want) {
		t.Fatalf("%v", d.holds())
	}
}

func TestBackupWhileADatabaseGoes(t *testing.T) {
	d := newShellDocker(t, map[string]string{"app": "3 120", "shadow": "1 1", "stats": "2 40"})
	d.before = func(script string) {
		if strings.Contains(script, "dbname='shadow'") {
			_ = os.RemoveAll(filepath.Join(d.dir, "db", "shadow"))
		}
	}
	st, object := d.backup("postgres")
	if !succeeded(st) || !slices.Equal(st.GetDatabases(), []string{"app", "stats"}) || len(unzip(t, object)) == 0 {
		t.Fatalf("%v", st)
	}
	// One that is there and cannot be read fails the backup.
	d.before = nil
	d.make("stats", "")
	if err := os.Remove(filepath.Join(d.dir, "db", "stats", "t")); err != nil {
		t.Fatal(err)
	}
	if st, object := d.backup("postgres"); succeeded(st) || object != nil || !strings.Contains(st.GetMessage(), "the database stats: pg_dump exited with 1") {
		t.Fatalf("%v", st)
	}
}

func TestMySQLDumpsEveryDatabase(t *testing.T) {
	d := newShellDocker(t, map[string]string{"app": "120", "two words": "40", "stats-2": "2"})
	st, object := d.backup("mysql")
	if want := "use app: 120\nuse stats-2: 2\nuse two words: 40\n"; !succeeded(st) || string(unzip(t, object)) != want ||
		!slices.Equal(st.GetDatabases(), []string{"app", "stats-2", "two words"}) {
		t.Fatalf("%v %q", st, unzip(t, object))
	}
	// The stand-in for a count knows no spaces.
	d = newShellDocker(t, map[string]string{"app": "120", "stats-2": "2"})
	if st, _ := d.backup("mysql"); st.GetCounts().GetObjects() != 2 || st.GetCounts().GetRows() != 122 {
		t.Fatalf("counts %v", st)
	}
	// Without DokForge the script finds them itself.
	cmds, _ := EngineCommands("mysql")
	var out bytes.Buffer
	if code, err := d.Exec(context.Background(), "", cmds.Dump, nil, &out, os.Stderr); err != nil || code != 0 || out.String() != "use app: 120\nuse stats-2: 2\n" {
		t.Fatalf("%d %v %q", code, err, &out)
	}
}

// TestPostgresWithoutDokForge has the scripts of dok eject make a backup, and
// restore that and one of DokForge's.
func TestPostgresWithoutDokForge(t *testing.T) {
	all := map[string]string{"app": "3 120", "stats-2": "2 40"}
	d := newShellDocker(t, all)
	cmds, _ := EngineCommands("postgres")
	ctx := context.Background()
	restore := func(dump []byte) {
		t.Helper()
		d.wipe()
		d.make("app", "0 0")
		if err := d.CopyFile(ctx, "", "", cmds.RestoreFile, int64(len(dump)), bytes.NewReader(dump)); err != nil {
			t.Fatal(err)
		}
		if code, err := d.Exec(ctx, "", cmds.Restore, nil, os.Stderr, os.Stderr); err != nil || code != 0 {
			t.Fatalf("restore: %d %v", code, err)
		}
	}
	_, dokforges := d.backup("postgres")
	var own bytes.Buffer
	if code, err := d.Exec(ctx, "", cmds.Dump, nil, &own, os.Stderr); err != nil || code != 0 {
		t.Fatalf("dump: %d %v", code, err)
	}
	for _, dump := range [][]byte{own.Bytes(), unzip(t, dokforges)} {
		restore(dump)
		if !equal(d.holds(), all) {
			t.Fatalf("%v", d.holds())
		}
	}
	restore([]byte("PGDMP4 4"))
	if !equal(d.holds(), map[string]string{"app": "4 4"}) {
		t.Fatalf("one dump: %v", d.holds())
	}
}

func TestDatabaseScriptsParse(t *testing.T) {
	for _, sh := range shells(t) {
		for engine, e := range engines {
			own, _ := EngineCommands(engine)
			for _, c := range [][]string{e.dump, e.restore, own.Dump, own.Restore, listCommands[engine], drillEngines[engine].count} {
				if len(c) != 3 && len(c) != 4 || c[0] != "sh" {
					continue
				}
				if out, err := exec.Command(sh, "-n", "-c", c[2]).CombinedOutput(); err != nil {
					t.Errorf("%s in %s: %v: %s\n%s", engine, sh, err, out, c[2])
				}
			}
		}
	}
}

func TestConnTo(t *testing.T) {
	if got := connTo(`a'b\c d=e`); got != `dbname='a\'b\\c d=e'` {
		t.Fatal(got)
	}
}
