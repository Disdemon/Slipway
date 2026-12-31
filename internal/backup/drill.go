package backup

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
	"github.com/Disdemon/Slipway/internal/docker"
	"github.com/Disdemon/Slipway/internal/reconcile"
)

// Restore drills, base backups and point-in-time restores. See
// docs/adr/0042-restore-drills-and-pitr.md.

// LabelDrill marks a drill's throwaway database with the workload it copies.
const LabelDrill = "slipway.drill"

// A drill's database gets at most a core and a GiB, so it does not starve
// the services beside it, and this long to start.
const (
	drillCPU    = 1_000_000_000
	drillMemory = 1 << 30
	drillStart  = 10 * time.Minute
)

// maxCount is the most rows a count reads from one table.
const maxCount = 1000001

// countSQL counts the tables and their rows, each to at most maxCount.
const countSQL = `SELECT count(*), coalesce(sum((xpath('/row/c/text()', query_to_xml(format(
  'SELECT count(*) AS c FROM (SELECT 1 FROM %I.%I LIMIT 1000001) t', n.nspname, c.relname), false, true, '')))[1]::text::bigint), 0)
FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind = 'r' AND n.nspname NOT IN ('pg_catalog', 'information_schema')
  AND n.nspname NOT LIKE 'pg\_toast%' AND n.nspname NOT LIKE 'pg\_temp%'`

// mysqlTables builds one query that counts every table's rows.
const mysqlTables = `SET SESSION group_concat_max_len = 16777216;
SELECT COUNT(*), IFNULL(GROUP_CONCAT(CONCAT('SELECT COUNT(*) AS c FROM (SELECT 1 FROM ', CHAR(96),
  REPLACE(table_name, CHAR(96), CONCAT(CHAR(96), CHAR(96))), CHAR(96), ' LIMIT 1000001) t') SEPARATOR ' UNION ALL '), '-')
FROM information_schema.tables WHERE table_schema = DATABASE() AND table_type = 'BASE TABLE'`

// mysqlCount runs mysqlTables, then the query it built.
func mysqlCount(client, bin, dbVar string) string {
	return client + `tab=$(printf '\t')
out=$(` + bin + ` --defaults-extra-file=/tmp/slipway.cnf -N -B -e "$SLIPWAY_SQL" "$` + dbVar + `") || { rm -f /tmp/slipway.cnf; exit 1; }
n=${out%%"$tab"*}; q=${out#*"$tab"}
if [ "$n" = 0 ]; then echo "0 0"; rm -f /tmp/slipway.cnf; exit 0; fi
r=$(` + bin + ` --defaults-extra-file=/tmp/slipway.cnf -N -B -e "SELECT COALESCE(SUM(c), 0) FROM ($q) x" "$` + dbVar + `"); s=$?
rm -f /tmp/slipway.cnf; [ $s = 0 ] && echo "$n $r"; exit $s`
}

// mongoAuthJS signs the shell in as the root user.
const mongoAuthJS = `db.getSiblingDB("admin").auth(process.env.MONGO_INITDB_ROOT_USERNAME, process.env.MONGO_INITDB_ROOT_PASSWORD);`

// mongoCountJS counts the collections and their documents, leaving out
// what a restore leaves out.
const mongoCountJS = mongoAuthJS + `
let o = 0, r = 0;
for (const d of db.adminCommand({listDatabases: 1, nameOnly: true}).databases) {
  if (["admin", "config", "local"].includes(d.name)) continue;
  const s = db.getSiblingDB(d.name);
  for (const c of s.getCollectionInfos({type: "collection"}, true)) {
    if (c.name.startsWith("system.")) continue;
    o++;
    r += s.getCollection(c.name).countDocuments({}, {limit: 1000001});
  }
}
print(o + " " + r);`

// drillEngine is how a drill runs one engine's throwaway database, and how
// any of its databases is counted.
type drillEngine struct {
	// cmd starts the throwaway database; nil runs the image's own.
	cmd []string
	// ready exits 0 once the database takes connections for good, not
	// while its image sets it up.
	ready []string
	// count prints "objects rows"; sql, if set, goes in SLIPWAY_SQL.
	count []string
	sql   string
	// check runs SLIPWAY_CHECK and prints what it returns.
	check []string
	// What its objects and rows are called.
	objects, rows string
}

var drillEngines = map[string]drillEngine{
	"postgres": {
		ready:   []string{"sh", "-c", `PGPASSWORD="$POSTGRES_PASSWORD" exec psql -X -h 127.0.0.1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Atc 'SELECT 1' >/dev/null`},
		count:   []string{"sh", "-c", `PGPASSWORD="$POSTGRES_PASSWORD" exec psql -X -At -F ' ' -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -c "$SLIPWAY_SQL"`},
		sql:     countSQL,
		check:   []string{"sh", "-c", `PGPASSWORD="$POSTGRES_PASSWORD" exec psql -X -At -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -c "$SLIPWAY_CHECK"`},
		objects: "tables", rows: "rows",
	},
	"mysql": {
		ready:   []string{"sh", "-c", mysqlClient + `mysqladmin --defaults-extra-file=/tmp/slipway.cnf -h 127.0.0.1 --protocol=TCP ping >/dev/null 2>&1; s=$?; rm -f /tmp/slipway.cnf; exit $s`},
		count:   []string{"sh", "-c", mysqlCount(mysqlClient, "mysql", "MYSQL_DATABASE")},
		sql:     mysqlTables,
		check:   []string{"sh", "-c", mysqlClient + `mysql --defaults-extra-file=/tmp/slipway.cnf -N -B -e "$SLIPWAY_CHECK" "$MYSQL_DATABASE"; s=$?; rm -f /tmp/slipway.cnf; exit $s`},
		objects: "tables", rows: "rows",
	},
	"mariadb": {
		ready:   []string{"sh", "-c", mariadbClient + `mariadb-admin --defaults-extra-file=/tmp/slipway.cnf -h 127.0.0.1 --protocol=TCP ping >/dev/null 2>&1; s=$?; rm -f /tmp/slipway.cnf; exit $s`},
		count:   []string{"sh", "-c", mysqlCount(mariadbClient, "mariadb", "MARIADB_DATABASE")},
		sql:     mysqlTables,
		check:   []string{"sh", "-c", mariadbClient + `mariadb --defaults-extra-file=/tmp/slipway.cnf -N -B -e "$SLIPWAY_CHECK" "$MARIADB_DATABASE"; s=$?; rm -f /tmp/slipway.cnf; exit $s`},
		objects: "tables", rows: "rows",
	},
	// The copy runs the image's own command: one mongod, not a replica set,
	// which a dump restores into the same. While the image sets it up, a
	// mongod it forked answers; the one that stays is process 1.
	"mongodb": {
		ready: []string{"mongosh", "--quiet", "--host", "127.0.0.1", "--eval",
			mongoAuthJS + ` if (Number(db.serverStatus().pid) !== 1) quit(1);`},
		count: []string{"mongosh", "--quiet", "--host", "127.0.0.1", "--eval", mongoCountJS},
		check: []string{"mongosh", "--quiet", "--host", "127.0.0.1", "--eval",
			mongoAuthJS + ` db = db.getSiblingDB(process.env.MONGO_INITDB_DATABASE || "app"); print(String(eval(process.env.SLIPWAY_CHECK)));`},
		objects: "collections", rows: "documents",
	},
	// The copy loads dump.rdb, which the drill puts in /data before it
	// starts.
	"redis": {
		cmd:     []string{"sh", "-c", `exec docker-entrypoint.sh redis-server --appendonly no --requirepass "$REDIS_PASSWORD"`},
		ready:   []string{"sh", "-c", `REDISCLI_AUTH="$REDIS_PASSWORD" redis-cli ping 2>/dev/null | grep -q PONG`},
		count:   []string{"sh", "-c", `REDISCLI_AUTH="$REDIS_PASSWORD" redis-cli info keyspace | tr -d '\r' | awk -F'[:=,]' '/^db[0-9]+:/ {o++; r += $3} END {print o + 0, r + 0}'`},
		check:   []string{"sh", "-c", `set -f; REDISCLI_AUTH="$REDIS_PASSWORD" exec redis-cli $SLIPWAY_CHECK`},
		objects: "databases", rows: "keys",
	},
}

// count counts a running database's objects and rows.
func (r *Runner) count(ctx context.Context, id, engineName string) (*agentv1.BackupCounts, error) {
	e, ok := drillEngines[engineName]
	if !ok {
		return nil, fmt.Errorf("cannot count a %s database", engineName)
	}
	var env []string
	if e.sql != "" {
		env = []string{"SLIPWAY_SQL=" + e.sql}
	}
	var out bytes.Buffer
	stderr := &tail{max: 2 << 10}
	code, err := r.Docker.Exec(ctx, id, e.count, env, &out, stderr)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("counting exited with %d: %s", code, stderr.text())
	}
	return parseCounts(out.String())
}

// CountCommand is what counts a running database's objects and rows, run in
// its container, and what goes to its standard input.
func CountCommand(engineName string) (command []string, input string, ok bool) {
	e, ok := drillEngines[engineName]
	if !ok || e.sql == "" {
		return e.count, "", ok
	}
	// A terminal session takes no variables, so the query comes this way.
	return []string{"sh", "-c", "SLIPWAY_SQL=$(cat); export SLIPWAY_SQL; " + e.count[2]}, e.sql, true
}

// SameCounts compares what a copy has with what it was made from. Exact is for
// one nobody wrote to meanwhile; else the rows may be a little apart.
func SameCounts(engineName string, from, to *agentv1.BackupCounts, exact bool) error {
	e := drillEngines[engineName]
	if exact && (from.GetObjects() != to.GetObjects() || from.GetRows() != to.GetRows()) {
		return fmt.Errorf("the copy has %d %s with %d %s, and the database %d with %d",
			to.GetObjects(), e.objects, to.GetRows(), e.rows, from.GetObjects(), from.GetRows())
	}
	return verdict(engineName, from, to)
}

// ParseCounts reads what CountCommand printed.
func ParseCounts(s string) (*agentv1.BackupCounts, error) { return parseCounts(s) }

// parseCounts reads the last line a count printed: "objects rows".
func parseCounts(s string) (*agentv1.BackupCounts, error) {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	f := strings.Fields(lines[len(lines)-1])
	if len(f) != 2 {
		return nil, fmt.Errorf("counting printed %q", strings.TrimSpace(s))
	}
	objects, err1 := strconv.ParseUint(f[0], 10, 64)
	rows, err2 := strconv.ParseUint(f[1], 10, 64)
	if err1 != nil || err2 != nil {
		return nil, fmt.Errorf("counting printed %q", strings.TrimSpace(s))
	}
	return &agentv1.BackupCounts{Objects: objects, Rows: rows}, nil
}

// verdict compares what a drill's copy holds with what its backup counted.
// The backup counted right after its dump, so writes meanwhile move the
// rows a little: they may be 10% apart, but a copy must not be empty when
// the backup was not, and must have the same tables.
func verdict(engineName string, expect, got *agentv1.BackupCounts) error {
	if expect == nil {
		return nil
	}
	e := drillEngines[engineName]
	switch {
	case got.GetObjects() != expect.GetObjects():
		return fmt.Errorf("the backup had %d %s, the restored copy has %d", expect.GetObjects(), e.objects, got.GetObjects())
	case expect.GetRows() > 0 && got.GetRows() == 0:
		return fmt.Errorf("the restored copy has no %s; the backup had %d", e.rows, expect.GetRows())
	}
	want, have := int64(expect.GetRows()), int64(got.GetRows())
	diff := have - want
	if diff < 0 {
		diff = -diff
	}
	if diff > want/10+10 {
		return fmt.Errorf("the restored copy has %d %s, the backup had %d: more than 10%% apart", have, e.rows, want)
	}
	return nil
}

// passes reports whether a check's output means it passed: true, or a
// number above 0, on its first line.
func passes(out string) bool {
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	line = strings.ToLower(strings.TrimSpace(line))
	switch line {
	case "t", "true":
		return true
	}
	n, err := strconv.ParseFloat(line, 64)
	return err == nil && n > 0
}

// DrillDocker is what drills and point-in-time restores need from Docker.
// *docker.Client implements it.
type DrillDocker interface {
	VolumeDocker
	RemoveContainerVolumes(ctx context.Context, id string) error
}

func (r *Runner) drillDocker() (DrillDocker, error) {
	d, ok := r.Docker.(DrillDocker)
	if !ok {
		return nil, errors.New("this agent cannot run restore drills")
	}
	return d, nil
}

// secret is a password for a drill's throwaway database: 32 letters and
// digits.
func secret() string {
	const chars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	out := make([]byte, 0, 32)
	var b [64]byte
	for len(out) < 32 {
		_, _ = rand.Read(b[:])
		for _, c := range b {
			// 248 is the largest multiple of 62 below 256: no bias.
			if c < 248 && len(out) < 32 {
				out = append(out, chars[int(c)%len(chars)])
			}
		}
	}
	return string(out)
}

// pull makes sure the node has an image.
func pull(ctx context.Context, d VolumeDocker, image string) error {
	ok, err := d.ImageExists(ctx, image)
	if err != nil {
		return err
	}
	if !ok {
		if err := d.PullImage(ctx, image); err != nil {
			return fmt.Errorf("pull %s: %w", image, err)
		}
	}
	return nil
}

// gunzipped downloads a job's gzipped object and unzips it to a temporary
// file, which the caller removes.
func (r *Runner) gunzipped(ctx context.Context, job *agentv1.Backup) (*os.File, int64, error) {
	gz, err := os.CreateTemp(r.TempDir, "slipway-drill-*.gz")
	if err != nil {
		return nil, 0, err
	}
	defer os.Remove(gz.Name())
	defer gz.Close()
	if err := r.download(ctx, job, gz); err != nil {
		return nil, 0, err
	}
	if _, err := gz.Seek(0, io.SeekStart); err != nil {
		return nil, 0, err
	}
	zr, err := gzip.NewReader(gz)
	if err != nil {
		return nil, 0, fmt.Errorf("the backup is not gzipped: %w", err)
	}
	f, err := os.CreateTemp(r.TempDir, "slipway-drill-*")
	if err != nil {
		return nil, 0, err
	}
	size, err := io.Copy(f, zr)
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		f.Close()
		os.Remove(f.Name())
		return nil, 0, err
	}
	return f, size, nil
}

// drill restores a backup into a throwaway copy of the database, with no
// network and passwords of its own, counts what it holds and runs the
// database's check, then removes the copy.
func (r *Runner) drill(ctx context.Context, job *agentv1.Backup) (*agentv1.BackupCounts, error) {
	e, ok := engines[job.GetEngine()]
	de, ok2 := drillEngines[job.GetEngine()]
	if !ok || !ok2 {
		return nil, fmt.Errorf("unknown engine %q", job.GetEngine())
	}
	if job.GetImage() == "" {
		return nil, errors.New("the drill names no image")
	}
	d, err := r.drillDocker()
	if err != nil {
		return nil, err
	}
	f, size, err := r.gunzipped(ctx, job)
	if err != nil {
		return nil, err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := pull(ctx, d, job.GetImage()); err != nil {
		return nil, err
	}

	// One left by an agent that stopped mid-drill goes first.
	label := map[string]string{LabelDrill: job.GetWorkload()}
	left, err := r.Docker.ListContainers(ctx, label)
	if err != nil {
		return nil, err
	}
	for _, c := range left {
		if err := d.RemoveContainerVolumes(ctx, c.ID); err != nil {
			return nil, fmt.Errorf("remove an old drill: %w", err)
		}
	}
	var env []string
	for k, v := range job.GetEnv() {
		env = append(env, k+"="+v)
	}
	for _, k := range job.GetSecretEnv() {
		env = append(env, k+"="+secret())
	}
	cfg := docker.ContainerConfig{
		Image:  job.GetImage(),
		Cmd:    de.cmd,
		Env:    env,
		Labels: map[string]string{reconcile.LabelManaged: "true", LabelDrill: job.GetWorkload()},
		HostConfig: docker.HostConfig{
			NetworkMode: "none",
			Memory:      drillMemory,
			NanoCPUs:    drillCPU,
		},
	}
	id, err := d.CreateContainer(ctx, fmt.Sprintf("slipway-drill-%s-%d", job.GetWorkload(), job.GetNumber()), cfg)
	if err != nil {
		return nil, fmt.Errorf("create the drill's database: %w", err)
	}
	defer func() {
		rmCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := d.RemoveContainerVolumes(rmCtx, id); err != nil {
			r.Log.Warn("remove the drill's database", "container", id, "err", err)
		}
	}()
	if e.restore == nil {
		// Redis loads the file when it starts.
		if err := r.Docker.CopyFile(ctx, id, "/data", "dump.rdb", size, f); err != nil {
			return nil, fmt.Errorf("copy the backup into the drill's database: %w", err)
		}
	}
	if err := r.Docker.StartContainer(ctx, id); err != nil {
		return nil, fmt.Errorf("start the drill's database: %w", err)
	}
	if err := r.waitReady(ctx, d, id, de.ready); err != nil {
		return nil, err
	}
	if e.restore != nil {
		if err := r.Docker.CopyFile(ctx, id, e.restoreDir, e.restoreFile, size, f); err != nil {
			return nil, fmt.Errorf("copy the backup into the drill's database: %w", err)
		}
		stderr := &tail{max: 2 << 10}
		code, err := r.Docker.Exec(ctx, id, e.restore, nil, io.Discard, stderr)
		if err != nil {
			return nil, err
		}
		if code != 0 {
			return nil, fmt.Errorf("the restore failed: %s exited with %d: %s", e.restoreName, code, stderr.text())
		}
	}
	counts, err := r.count(ctx, id, job.GetEngine())
	if err != nil {
		return nil, fmt.Errorf("count the restored copy: %w", err)
	}
	if err := verdict(job.GetEngine(), job.GetExpect(), counts); err != nil {
		return counts, err
	}
	if check := job.GetCheck(); check != "" {
		var out bytes.Buffer
		stderr := &tail{max: 2 << 10}
		code, err := r.Docker.Exec(ctx, id, de.check, []string{"SLIPWAY_CHECK=" + check}, &out, stderr)
		if err != nil {
			return counts, err
		}
		if code != 0 {
			return counts, fmt.Errorf("the check failed: %s", stderr.text())
		}
		if !passes(out.String()) {
			got := strings.TrimSpace(out.String())
			if got == "" {
				got = "nothing"
			}
			if len(got) > 200 {
				got = got[:200] + "…"
			}
			return counts, fmt.Errorf("the check returned %s, not true or a number above 0", got)
		}
	}
	return counts, nil
}

// waitReady runs ready until it passes, the container stops, or drillStart
// passes.
func (r *Runner) waitReady(ctx context.Context, d VolumeDocker, id string, ready []string) error {
	ctx, cancel := context.WithTimeout(ctx, drillStart)
	defer cancel()
	for {
		code, err := r.Docker.Exec(ctx, id, ready, nil, io.Discard, io.Discard)
		if err == nil && code == 0 {
			return nil
		}
		if err != nil && ctx.Err() == nil {
			// Exec fails once the container has stopped.
			logs, _ := d.Logs(context.Background(), id, docker.LogOptions{Tail: 20})
			return fmt.Errorf("the drill's database stopped: %s", lastLines(logs))
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				logs, _ := d.Logs(context.Background(), id, docker.LogOptions{Tail: 20})
				return fmt.Errorf("the drill's database did not start within %s: %s", drillStart, lastLines(logs))
			}
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// Base backups: pg_basebackup's tar of the data directory, without the log,
// which the spool ships. It needs archiving on, which turning point-in-time
// recovery on restarts Postgres with.
const (
	archiveCheck = `PGPASSWORD="$POSTGRES_PASSWORD" exec psql -X -At -U "$POSTGRES_USER" -d "$POSTGRES_DB" -c 'SHOW archive_mode'`
	baseBackup   = `PGPASSWORD="$POSTGRES_PASSWORD" exec pg_basebackup -h /var/run/postgresql -U "$POSTGRES_USER" -D - -Ft -X none --checkpoint=fast`
	// archiveWait is how long a base backup waits for archiving to be on.
	archiveWait = 5 * time.Minute
)

// startRe finds the first segment in a backup_label.
var startRe = regexp.MustCompile(`START WAL LOCATION: [0-9A-F]+/[0-9A-F]+ \(file ([0-9A-F]{24})\)`)

// labelStart reads a base backup's tar for its backup_label, and returns
// the first segment it names. It reads r to the end.
func labelStart(r io.Reader) string {
	defer io.Copy(io.Discard, r) //nolint:errcheck // drained so the writer never blocks
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err != nil {
			return ""
		}
		if h.Name != "backup_label" {
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(tr, 64<<10))
		if m := startRe.FindSubmatch(b); m != nil {
			return string(m[1])
		}
		return ""
	}
}

// base uploads a base backup of a Postgres database, and returns its size
// and the first log segment it needs.
func (r *Runner) base(ctx context.Context, job *agentv1.Backup) (int64, string, error) {
	if job.GetEngine() != "postgres" {
		return 0, "", fmt.Errorf("a %s database has no base backups", job.GetEngine())
	}
	// Wait for archiving: the database restarts with it when it is turned
	// on, perhaps after this job arrives.
	deadline := time.Now().Add(archiveWait)
	var id string
	for {
		var err error
		if id, err = r.container(ctx, job.GetWorkload()); err == nil {
			var out bytes.Buffer
			code, err := r.Docker.Exec(ctx, id, []string{"sh", "-c", archiveCheck}, nil, &out, io.Discard)
			if err == nil && code == 0 && strings.TrimSpace(out.String()) == "on" {
				break
			}
		}
		if time.Now().After(deadline) {
			return 0, "", errors.New("Postgres is not archiving its log yet; it restarts with archiving on first")
		}
		select {
		case <-ctx.Done():
			return 0, "", ctx.Err()
		case <-time.After(10 * time.Second):
		}
	}
	f, err := os.CreateTemp(r.TempDir, "slipway-base-*")
	if err != nil {
		return 0, "", err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	zw := gzip.NewWriter(f)
	pr, pw := io.Pipe()
	start := make(chan string, 1)
	go func() { start <- labelStart(pr) }()
	stderr := &tail{max: 2 << 10}
	code, err := r.Docker.Exec(ctx, id, []string{"sh", "-c", baseBackup}, nil, io.MultiWriter(zw, pw), stderr)
	pw.Close()
	walStart := <-start
	if err != nil {
		return 0, "", err
	}
	if code != 0 {
		return 0, "", fmt.Errorf("pg_basebackup exited with %d: %s", code, stderr.text())
	}
	if err := zw.Close(); err != nil {
		return 0, "", err
	}
	size, err := f.Seek(0, io.SeekCurrent)
	if err != nil {
		return 0, "", err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 0, "", err
	}
	return size, walStart, r.upload(ctx, job, f, size)
}

// pitrFill fills a new database's empty data volume from a base backup and
// the log segments to replay, and sets Postgres to recover to the job's
// time and then take writes. Postgres replays the log when it first starts.
const pitrFill = `set -e
data=/volumes/data/$1
wal="$data/slipway-restore-wal"
find /volumes/data -mindepth 1 -maxdepth 1 -exec rm -rf {} +
mkdir -p "$data"
tar -xzf /tmp/slipway-base.tar.gz -C "$data"
rm -f /tmp/slipway-base.tar.gz
mkdir -p "$data/pg_wal" "$wal"
for f in /tmp/*; do
  case "${f##*/}" in [0-9A-F]*) mv "$f" "$wal/" ;; esac
done
in="$2/$1"; in="${in%/}/slipway-restore-wal"
touch "$data/recovery.signal"
{
  echo "restore_command = 'cp $in/%f %p'"
  echo "recovery_end_command = 'rm -rf $in'"
  if [ -n "$3" ]; then echo "recovery_target_time = '$3'"; fi
  echo "recovery_target_action = 'promote'"
} >> "$data/postgresql.auto.conf"`

// pitr fills a new database's volume for a point-in-time restore.
func (r *Runner) pitr(ctx context.Context, job *agentv1.Backup) error {
	if job.GetEngine() != "postgres" {
		return fmt.Errorf("point-in-time restores are for Postgres, not %s", job.GetEngine())
	}
	if err := checkVolumes(job); err != nil {
		return err
	}
	if r.Files == nil {
		return errors.New("this agent cannot restore to a time")
	}
	d, err := r.drillDocker()
	if err != nil {
		return err
	}
	baseURL, wal, err := r.Files(ctx, job.GetWorkload(), job.GetNumber())
	if err != nil {
		return fmt.Errorf("get the base backup and log: %w", err)
	}
	f, err := os.CreateTemp(r.TempDir, "slipway-pitr-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := r.get(ctx, baseURL, f); err != nil {
		return fmt.Errorf("download the base backup: %w", err)
	}
	size, err := f.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}

	release, err := r.hold(ctx, job, fmt.Sprintf("its data is being restored by #%d", job.GetNumber()))
	if err != nil {
		return err
	}
	defer release()
	target := ""
	if t := job.GetTargetTime(); t != nil {
		target = t.AsTime().UTC().Format("2006-01-02 15:04:05+00")
	}
	id, err := r.helper(ctx, d, job, "pitr", false, []string{"sh", "-c", pitrFill, "fill", job.GetDataDir(), job.GetMountPath(), target})
	if err != nil {
		return fmt.Errorf("create the helper container: %w", err)
	}
	defer r.removeHelper(d, id)
	if err := r.Docker.CopyFile(ctx, id, "/tmp", "slipway-base.tar.gz", size, f); err != nil {
		return fmt.Errorf("copy the base backup into the helper container: %w", err)
	}
	for _, w := range wal {
		if err := r.copySegment(ctx, id, w); err != nil {
			return err
		}
	}
	if err := r.Docker.StartContainer(ctx, id); err != nil {
		return fmt.Errorf("start the helper container: %w", err)
	}
	code, err := d.WaitContainer(ctx, id)
	if err != nil {
		return err
	}
	if code != 0 {
		logs, _ := d.Logs(ctx, id, docker.LogOptions{Tail: 20})
		return fmt.Errorf("filling the volume exited with %d: %s", code, lastLines(logs))
	}
	r.Log.Info("restored database's volume filled", "workload", job.GetWorkload(), "segments", len(wal), "target", target)
	return nil
}

// copySegment downloads one gzipped log segment and copies it, unzipped,
// into the helper container's /tmp.
func (r *Runner) copySegment(ctx context.Context, id string, w *agentv1.WALFile) error {
	if !segmentName.MatchString(w.GetName()) {
		return fmt.Errorf("%q is not a log segment", w.GetName())
	}
	gz, err := os.CreateTemp(r.TempDir, "slipway-wal-*.gz")
	if err != nil {
		return err
	}
	defer os.Remove(gz.Name())
	defer gz.Close()
	if err := r.get(ctx, w.GetUrl(), gz); err != nil {
		return fmt.Errorf("download segment %s: %w", w.GetName(), err)
	}
	if _, err := gz.Seek(0, io.SeekStart); err != nil {
		return err
	}
	zr, err := gzip.NewReader(bufio.NewReader(gz))
	if err != nil {
		return fmt.Errorf("segment %s is not gzipped: %w", w.GetName(), err)
	}
	raw, err := io.ReadAll(io.LimitReader(zr, 1<<30))
	if err != nil {
		return fmt.Errorf("unzip segment %s: %w", w.GetName(), err)
	}
	if err := r.Docker.CopyFile(ctx, id, "/tmp", w.GetName(), int64(len(raw)), bytes.NewReader(raw)); err != nil {
		return fmt.Errorf("copy segment %s into the helper container: %w", w.GetName(), err)
	}
	return nil
}
