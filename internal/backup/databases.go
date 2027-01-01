package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
)

// A backup holds every database on the server, not only the app's. A MySQL or
// MariaDB dump names them all itself. Of a PostgreSQL server with one database
// the backup is that one's dump, and of one with several a tar archive with a
// dump for each. See docs/adr/0127-backups-of-every-database.md.

// pgHolds counts what people keep in a PostgreSQL database. Every server has a
// database postgres, which mostly holds nothing.
const pgHolds = `SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relkind IN ('r', 'p', 'v', 'm', 'S', 'f')
  AND n.nspname <> 'information_schema' AND n.nspname !~ '^pg_'
  AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e')`

// pgDatabases defines dbs, which prints $1 of each database that is someone's,
// the app's first. Templates are no one's, and nor is an empty postgres.
const pgDatabases = `export PGPASSWORD="$POSTGRES_PASSWORD"
ask() { psql -X -At -F ' ' -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$1" -c "$2" < /dev/null; }
dbs() {
  skip=
  if [ "$POSTGRES_DB" != postgres ] && [ "$(ask postgres "` + pgHolds + `" 2>/dev/null)" = 0 ]; then skip="AND datname <> 'postgres'"; fi
  ask "$POSTGRES_DB" "SELECT $1 FROM pg_database WHERE (datname = current_database() OR NOT datistemplate) $skip $2 ORDER BY datname <> current_database(), datname"
}
`

// pgConn is a database as psql's -d takes it, whatever is in its name.
const pgConn = `'dbname=''' || replace(replace(datname, chr(92), chr(92) || chr(92)), '''', chr(92) || '''') || ''''`

// mysqlOwn keeps MySQL's and MariaDB's own databases out.
func mysqlOwn(column string) string {
	return column + ` NOT IN ('mysql', 'information_schema', 'performance_schema', 'sys') AND ` + column + ` NOT LIKE '#mysql50#%'`
}

var mysqlSchemata = `FROM information_schema.schemata WHERE ` + mysqlOwn("schema_name") + ` ORDER BY schema_name`

// listCommands print the databases on a server, each as what it is and its
// name in hexadecimal: names may hold anything.
var listCommands = map[string][]string{
	"postgres": {"sh", "-c", pgDatabases + `dbs "CASE WHEN datallowconn THEN 'db' ELSE 'closed' END, encode(convert_to(datname::text, getdatabaseencoding()::name), 'hex')"`, "databases"},
	"mysql": {"sh", "-c", mysqlClient + `mysql --defaults-extra-file=/tmp/slipway.cnf -N -B -e "SELECT CONCAT('db ', HEX(schema_name)) ` + mysqlSchemata +
		`"; s=$?; rm -f /tmp/slipway.cnf; exit $s`, "databases"},
	"mariadb": {"sh", "-c", mariadbClient + `mariadb --defaults-extra-file=/tmp/slipway.cnf -N -B -e "SELECT CONCAT('db ', HEX(schema_name)) ` + mysqlSchemata +
		`"; s=$?; rm -f /tmp/slipway.cnf; exit $s`, "databases"},
}

// mysqlDump dumps the databases it is given, or all when it is given none.
func mysqlDump(client, dump, query string) string {
	return client + `if [ $# = 0 ]; then
  all=$(` + query + ` --defaults-extra-file=/tmp/slipway.cnf --default-character-set=utf8mb4 -N -B -r -e "SELECT schema_name ` + mysqlSchemata + `") || { rm -f /tmp/slipway.cnf; exit 1; }
  set -f; IFS='
'; set -- $all
fi
` + dump + ` --defaults-extra-file=/tmp/slipway.cnf --single-transaction --routines --triggers --events --databases -- "$@"; s=$?; rm -f /tmp/slipway.cnf; exit $s`
}

// pgDumpOne dumps the database that $1 connects to.
const pgDumpOne = `export PGPASSWORD="$POSTGRES_PASSWORD"; exec pg_dump -U "$POSTGRES_USER" -d "$1" --format=custom`

// pgRestore loads the dump at $f into the app's database, or into the one named
// $1 that $2 connects to, which it makes if it is not there. Everything then
// belongs to the database's own user, as after a copy from another server. What
// other users may do comes back too, unless one of them is not there any more:
// then none of it does, and it says so.
const pgRestore = `export PGPASSWORD="$POSTGRES_PASSWORD"; f=/tmp/slipway-restore.dump
one() {
  d=$POSTGRES_DB made=
  if [ -n "$1" ]; then
    d=$2
    has=$(echo "SELECT count(*) FROM pg_database WHERE datname = :'n'" | psql -X -At -v ON_ERROR_STOP=1 -v n="$1" -U "$POSTGRES_USER" -d "$POSTGRES_DB") || return 1
    if [ "$has" = 0 ]; then createdb -U "$POSTGRES_USER" --maintenance-db="$POSTGRES_DB" -T template0 -- "$1" || return 1; made=1; fi
  fi
  load; s=$?
  if [ $s != 0 ] && grep -q 'role ".*" does not exist' $f.said; then load --no-acl; s=$?; if [ $s = 0 ]; then echo "slipway-restore: rights"; fi; fi
  if [ $s != 0 ] && [ -n "$made" ]; then dropdb -U "$POSTGRES_USER" --maintenance-db="$POSTGRES_DB" -- "$1"; fi
  cat $f.said >&2; return $s
}
load() { pg_restore -U "$POSTGRES_USER" -d "$d" --clean --if-exists --no-owner "$@" --single-transaction $f 2> $f.said; }
trap 'rm -f $f $f.said' EXIT
`

// pgDumpAll and pgRestoreAll do what the agent does, for scripts that run
// without it: the dumps are in the container's own files meanwhile.
const (
	pgDumpAll = pgDatabases + `set -f; all=$(dbs datname "AND datallowconn") || exit 1
IFS='
'; set -- $all; unset IFS
if [ $# = 1 ]; then exec pg_dump -U "$POSTGRES_USER" -d "$POSTGRES_DB" --format=custom; fi
t=$(mktemp -d) || exit 1; trap 'rm -rf "$t"' EXIT
for n; do pg_dump -U "$POSTGRES_USER" -d "$n" --format=custom --file="$t/$n.dump" || exit 1; done
tar -cf - -C "$t" .`
	pgRestoreAll = pgRestore + `if [ "$(head -c 5 $f | tr -d '\0')" = PGDMP ]; then one; exit; fi
t=$(mktemp -d) || exit 1; trap 'rm -rf "$t" $f $f.said' EXIT
tar -xf $f -C "$t" || exit 1
bad=0
for x in "$t"/*.dump; do n=${x##*/}; n=${n%.dump}; mv "$x" $f; one "$n" "$n" || { echo "$n was not restored" >&2; bad=1; }; done
exit $bad`
)

// databases lists the databases to back up, the app's first, and those that
// let nobody in, which cannot be.
func (r *Runner) databases(ctx context.Context, id, engineName string) (open, closed []string, err error) {
	var out bytes.Buffer
	stderr := &tail{max: 2 << 10}
	code, err := r.Docker.Exec(ctx, id, listCommands[engineName], nil, &out, stderr)
	if err != nil {
		return nil, nil, err
	}
	if code != 0 {
		return nil, nil, fmt.Errorf("listing the databases exited with %d: %s", code, stderr.text())
	}
	for line := range strings.Lines(out.String()) {
		kind, name, _ := strings.Cut(strings.TrimSpace(line), " ")
		raw, err := hex.DecodeString(name)
		switch {
		case err != nil || len(raw) == 0 || kind != "db" && kind != "closed":
			return nil, nil, fmt.Errorf("listing the databases printed %q", strings.TrimSpace(line))
		case kind == "db":
			open = append(open, string(raw))
		default:
			closed = append(closed, string(raw))
		}
	}
	if len(open) == 0 {
		return nil, nil, errors.New("there is no database on it")
	}
	return open, closed, nil
}

// dump writes a backup of everything on a database server to f, gzipped. It
// returns the databases in it, where the engine has several, and what someone
// should know of it.
func (r *Runner) dump(ctx context.Context, id, engineName string, f *os.File) (names []string, note string, err error) {
	if listCommands[engineName] == nil {
		return nil, "", r.zip(f, func(w io.Writer) error { return r.dumpOne(ctx, id, engineName, engines[engineName].dump, w) })
	}
	names, closed, err := r.databases(ctx, id, engineName)
	if err != nil {
		return nil, "", err
	}
	for {
		err := r.zip(f, func(w io.Writer) error { return r.dumpNamed(ctx, id, engineName, names, w) })
		if err == nil {
			break
		}
		// One that was deleted meanwhile, as tools do with databases they
		// test in, is no reason to have no backup.
		now, _, lerr := r.databases(ctx, id, engineName)
		gone := func(n string) bool { return !slices.Contains(now, n) }
		if lerr != nil || !slices.ContainsFunc(names, gone) {
			return nil, "", err
		}
		names = slices.DeleteFunc(names, gone)
		if len(names) == 0 {
			return nil, "", err
		}
	}
	if len(closed) > 0 {
		note = "Not in this backup, as they let nobody in: " + strings.Join(closed, ", ") + "."
	}
	return names, note, nil
}

// zip empties f and fills it with what write writes, gzipped.
func (r *Runner) zip(f *os.File, write func(io.Writer) error) error {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err := f.Truncate(0); err != nil {
		return err
	}
	zw := gzip.NewWriter(f)
	if err := write(zw); err != nil {
		return err
	}
	return zw.Close()
}

func (r *Runner) dumpOne(ctx context.Context, id, engineName string, command []string, w io.Writer) error {
	stderr := &tail{max: 2 << 10}
	code, err := r.Docker.Exec(ctx, id, command, nil, w, stderr)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("%s exited with %d: %s", engines[engineName].dumpName, code, stderr.text())
	}
	return nil
}

func (r *Runner) dumpNamed(ctx context.Context, id, engineName string, names []string, w io.Writer) error {
	command := engines[engineName].dump
	if engineName != "postgres" {
		return r.dumpOne(ctx, id, engineName, append(append(slices.Clone(command), "dump"), names...), w)
	}
	if len(names) == 1 {
		return r.dumpOne(ctx, id, engineName, command, w)
	}
	tw := tar.NewWriter(w)
	for _, name := range names {
		if err := r.packDump(ctx, id, name, tw); err != nil {
			return fmt.Errorf("the database %s: %w", name, err)
		}
	}
	return tw.Close()
}

// packDump puts one database's dump in the archive, by way of a file: the
// archive says how large it is before it comes.
func (r *Runner) packDump(ctx context.Context, id, name string, tw *tar.Writer) error {
	f, err := os.CreateTemp(r.TempDir, "slipway-dump-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := r.dumpOne(ctx, id, "postgres", []string{"sh", "-c", pgDumpOne, "dump", connTo(name)}, f); err != nil {
		return err
	}
	size, err := f.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Name: url.PathEscape(name) + ".dump", Mode: 0o600, Size: size, ModTime: time.Now()}); err != nil {
		return err
	}
	_, err = io.Copy(tw, f)
	return err
}

// connTo is a database as -d of PostgreSQL's tools takes it, which reads some
// names as more than a name.
func connTo(name string) string {
	return "dbname='" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(name) + "'"
}

// isArchive reports whether an unzipped PostgreSQL backup is an archive of
// several dumps, rather than one.
func isArchive(f io.ReaderAt) bool {
	var magic [5]byte
	_, err := f.ReadAt(magic[:], 257)
	return err == nil && string(magic[:]) == "ustar"
}

// load puts an unzipped backup into the running database in a container. Each
// database in it that works is loaded, also when another does not. It returns
// what someone should know of it.
func (r *Runner) load(ctx context.Context, id string, engineName string, f *os.File, size int64) (string, error) {
	if engineName != "postgres" || !isArchive(f) {
		note, err := r.loadOne(ctx, id, engineName, nil, f, size)
		return note, err
	}
	tr := tar.NewReader(f)
	var done, failed, notes []string
	var errs []error
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("read the backup: %w", err))
			break
		}
		file, ok := strings.CutSuffix(strings.TrimPrefix(h.Name, "./"), ".dump")
		name, uerr := url.PathUnescape(file)
		if !ok || uerr != nil || name == "" {
			continue
		}
		note, err := r.loadOne(ctx, id, engineName, []string{"restore", name, connTo(name)}, tr, h.Size)
		if err != nil {
			failed, errs = append(failed, name), append(errs, fmt.Errorf("the database %s: %w", name, err))
			if ctx.Err() != nil {
				break
			}
			continue
		}
		done = append(done, name)
		if note != "" && !slices.Contains(notes, note) {
			notes = append(notes, note)
		}
	}
	err := errors.Join(errs...)
	switch {
	case err == nil && len(done) == 0:
		return "", errors.New("the backup has no databases in it")
	case err != nil && len(done) > 0:
		err = fmt.Errorf("%w (these were restored: %s)", err, strings.Join(done, ", "))
	}
	return strings.Join(notes, " "), err
}

func (r *Runner) loadOne(ctx context.Context, id, engineName string, args []string, dump io.Reader, size int64) (string, error) {
	e := engines[engineName]
	if err := r.Docker.CopyFile(ctx, id, e.restoreDir, e.restoreFile, size, dump); err != nil {
		return "", fmt.Errorf("copy the dump into the container: %w", err)
	}
	out, stderr := &tail{max: 2 << 10}, &tail{max: 2 << 10}
	code, err := r.Docker.Exec(ctx, id, append(slices.Clone(e.restore), args...), nil, out, stderr)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("%s exited with %d: %s", e.restoreName, code, stderr.text())
	}
	if strings.Contains(out.text(), "slipway-restore: rights") {
		return "Some of the users in the backup are not there any more, so what other users may do did not come back. Give them their rights again if an app needs them.", nil
	}
	return "", nil
}

// reported is how a backup's databases are told to slipd.
func reported(names []string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = strings.ToValidUTF8(n, "?")
	}
	return out
}
