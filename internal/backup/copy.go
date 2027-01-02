package backup

import (
	"errors"
	"fmt"
	"strings"
)

// Copying a database from another server: the engine's own tools, in the new
// database's container, read the old one and replace what is here. See
// docs/adr/0104-moving-in.md.

// Source is the database to copy. Empty credentials are the ones the new
// database has: a database moved in keeps those of the old one.
type Source struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	Database string `json:"database,omitempty"`
}

// How a copy command ends besides 0.
const (
	// CopyUnread is that the old database could not be read, so nothing
	// here changed.
	CopyUnread = 3
	// CopyUnwritten is that what was read could not be loaded.
	CopyUnwritten = 4
	// CopyNoRoom is that the disk has no room for it, so nothing here changed.
	CopyNoRoom = 5
	// CopyIncomplete is that the main database is here, and another one of the
	// old server is not.
	CopyIncomplete = 6
	// CopyBusy is that an earlier copy still runs in the database's container.
	CopyBusy = 7
)

// keepFree is shell that sets keep to what stays free on a disk of $all KB: 2 GB,
// or 5% of it if that is more.
const keepFree = `keep=$((all / 20)); if [ $keep -lt 2097152 ]; then keep=2097152; fi`

// copyStart takes the source from standard input, which no list of processes
// shows, and sees to it that one copy runs at a time: an earlier one goes on
// when DokForge restarts. What the script says to CopySaid begins with
// "dokforge-copy: ".
const copyStart = `umask 077; t=${TMPDIR:-/tmp}; lock=$t/dokforge-copy.lock
IFS= read -r H; IFS= read -r P; IFS= read -r U; IFS= read -r W; IFS= read -r D
q() { printf '%s' "$1" | sed 's/[\\"]/\\&/g'; }
say() { printf 'dokforge-copy: %s\n' "$*"; }
if ! (set -C; echo $$ > "$lock") 2>/dev/null; then
  p=$(cat "$lock" 2>/dev/null)
  if [ -n "$p" ] && [ "$p" != $$ ] && tr '\0' ' ' 2>/dev/null < "/proc/$p/cmdline" | grep -q dokforge-copy; then exit 7; fi
  echo $$ > "$lock"
fi 2>/dev/null
d=
clean() { rm -rf "$t"/dokforge-copy.d.* "$t/dokforge-copy" "$t/dokforge-copy.from" "$t/dokforge-copy.to" "$lock"; }
trap clean EXIT; trap 'exit 1' HUP TERM INT
rm -rf "$t"/dokforge-copy.d.*
d=$(mktemp -d "$t/dokforge-copy.d.XXXXXX") || exit 3
room() {
  df -Pk "$t" "$data" 2>/dev/null | {
    read -r x; free=; all=0
    while read -r x size x avail x; do
      if [ -z "$free" ] || [ "$avail" -lt "$free" ]; then free=$avail all=$size; fi
    done
    [ -n "$free" ] || exit 0
    need=$(($1 / 1024)); ` + keepFree + `
    if [ $((need + keep)) -gt "$free" ]; then say room "$need" "$free" "$keep"; exit 1; fi
  }
}
# loading runs a load, and beside it what ends whatever holds it up, for as
# long as this script runs.
loading() {
  n1=$1; shift
  while sleep 2 && kill -0 $$; do unblock "$n1"; done >/dev/null 2>&1 &
  w=$!; "$@"; r=$?
  kill $w 2>/dev/null; wait $w 2>/dev/null
  return $r
}
join() { o=; while IFS= read -r l; do if [ -n "$l" ]; then o="$o${o:+, }$l"; fi; done; printf '%s' "$o"; }
left=; names=; failed=; copied=; there=; templates=
# sort_out puts the databases in $all, each after db, or odd for one that
# cannot be copied, where they belong.
sort_out() {
  while read -r kind n; do
    case $kind in
      db) if [ "$n" = "$m" ]; then there=1; else names="$names $n"; fi ;;
      template) templates="$templates${templates:+, }$n" ;;
      odd) if [ "$n" = "$m" ]; then there=1; else left="$left${left:+, }$n"; fi ;;
    esac
  done <<END
$all
END
  if [ -n "$D" ]; then
    others=$(printf '%s\n' $names "$left" | join)
    if [ -n "$others" ]; then say others "$others"; fi
    names= left=
  fi
}
# finish says what came along besides the main database and what did not.
finish() {
  if [ -n "$copied" ]; then say copied "$(printf '%s\n' $copied | join)"; fi
  if [ -n "$templates" ]; then say templates "$templates"; fi
  if [ -n "$left" ]; then say left "$left"; fi
  if [ -n "$failed" ]; then say failed "$(printf '%s\n' $failed | join)"; fi
  if [ -n "$left$failed" ]; then exit 6; fi
  exit 0
}
`

// copyPostgres copies every database but the engine's own. Each is loaded in
// one transaction: it is there completely or as it was.
//
// An app that has a transaction open here would hold the load up for as long as
// it is, and with it everything else that asks the database. pg_restore takes
// no limit for that: it sets its own. So a session that keeps it waiting for
// five seconds is ended, and the app signs in again.
const copyPostgres = copyStart + `
export PGCONNECT_TIMEOUT=20
data=${PGDATA:-/var/lib/postgresql}; m=${D:-$POSTGRES_DB}
old() { c=$1; shift; PGPASSWORD="${W:-$POSTGRES_PASSWORD}" "$c" -w -h "$H" -p "$P" -U "${U:-$POSTGRES_USER}" "$@"; }
new() { c=$1; shift; PGPASSWORD="$POSTGRES_PASSWORD" "$c" -w -U "$POSTGRES_USER" "$@"; }
ask() { old psql -X -q -At -d "$1" -c "$2"; }
all=$(ask "$m" "SELECT CASE WHEN datistemplate THEN 'template ' WHEN datallowconn AND datname ~ '^[A-Za-z0-9_][A-Za-z0-9_.-]*\$' THEN 'db ' ELSE 'odd ' END || translate(datname, chr(10) || chr(13), '  ')
  FROM pg_database WHERE datname NOT IN ('template0', 'template1') ORDER BY datname") || exit 3
if [ "$m" != postgres ] && [ "$(ask postgres "` + pgHolds + `" 2>/dev/null)" = 0 ]; then
  all=$(printf '%s\n' "$all" | grep -vx 'db postgres')
fi
sort_out
size() { ask "$1" 'SELECT pg_database_size(current_database())'; }
need=$(size "$m") || exit 3
for n in $names; do s=$(size "$n" 2>/dev/null) || s=0; need=$((need + ${s:-0})); done
room $((need * 2)) || exit 5
dump() { old pg_dump -d "$1" --format=custom --no-owner --no-acl --lock-wait-timeout=120s --file="$d/$2"; }
unblock() { new psql -X -q -At -d "$1" -c "SELECT pg_terminate_backend(b) FROM pg_stat_activity a, unnest(pg_blocking_pids(a.pid)) b
  WHERE a.datname = current_database() AND a.application_name = 'pg_restore' AND a.wait_event_type = 'Lock' AND now() - a.query_start > interval '5 seconds'"; }
load() {
  tries=0
  while :; do
    if loading "$1" new pg_restore -d "$1" --clean --if-exists --no-owner --no-acl --no-tablespaces --single-transaction "$d/$2" 2> "$d/said"; then return 0; fi
    cat "$d/said" >&2; tries=$((tries + 1))
    # It and an app waited for each other, and Postgres chose to end it.
    if [ $tries -ge 3 ] || ! grep -q 'deadlock detected' "$d/said"; then return 1; fi
  done
}
dump "$m" main || exit 3
for n in $names; do if ! dump "$n" "db.$n"; then failed="$failed $n"; rm -f "$d/db.$n"; fi; done
room "$need" || exit 5
load "$POSTGRES_DB" main || exit 4
rm -f "$d/main"
new psql -X -q -d "$POSTGRES_DB" -c ANALYZE >/dev/null 2>&1
for n in $names; do
  [ -f "$d/db.$n" ] || continue
  made=
  if [ "$(new psql -X -q -At -d "$POSTGRES_DB" -c "SELECT count(*) FROM pg_database WHERE datname = '$n'")" = 0 ]; then
    made=1; new createdb --maintenance-db="$POSTGRES_DB" -T template0 "$n" || { failed="$failed $n"; continue; }
  fi
  if load "$n" "db.$n"; then
    copied="$copied $n"; new psql -X -q -d "$n" -c ANALYZE >/dev/null 2>&1
  else
    failed="$failed $n"; if [ -n "$made" ]; then new dropdb --maintenance-db="$POSTGRES_DB" "$n"; fi
  fi
  rm -f "$d/db.$n"
done
users=$(ask "$m" "SELECT translate(rolname, chr(10) || chr(13), '  ') FROM pg_roles WHERE rolname !~ '^pg_' AND rolname <> current_user ORDER BY rolname" 2>/dev/null) || say blind
if [ -n "$users" ]; then say users "$(printf '%s\n' "$users" | join)"; fi
set=$(ask "$m" "SELECT DISTINCT split_part(c, '=', 1) FROM pg_db_role_setting, unnest(setconfig) c ORDER BY 1" 2>/dev/null)
if [ -n "$set" ]; then say settings "$(printf '%s\n' "$set" | join)"; fi
finish
`

// copySQL is the same for MySQL and MariaDB. Neither loads a database at once:
// one that was made for the copy goes again when loading it fails. Both wait a
// day or a year for a table that an app uses in an open transaction. What the
// copy itself does comes through the socket, from localhost.
func copySQL(dump, client, env, options string) string {
	return copyStart + fmt.Sprintf(`
data=/var/lib/mysql; m=${D:-$%[3]s_DATABASE}
if [ -z "$U$W" ]; then U=root; W=$%[3]s_ROOT_PASSWORD; fi
conf() { printf '[client]\nuser="%%s"\npassword="%%s"\nloose-skip-ssl-verify-server-cert\n' "$(q "$1")" "$(q "$2")"; }
conf "$U" "$W" > $d/from; conf root "$%[3]s_ROOT_PASSWORD" > $d/to
old() { c=$1; shift; "$c" --defaults-extra-file=$d/from --host="$H" --port="$P" --protocol=tcp "$@"; }
new() { %[2]s --defaults-extra-file=$d/to "$@"; }
ask() { old %[2]s -N -B "$@"; }
unblock() { new -N -B -e "SELECT CONCAT('KILL ', id, ';') FROM information_schema.processlist WHERE db = '$1' AND host <> 'localhost' AND
  (SELECT COUNT(*) FROM information_schema.processlist w WHERE w.db = '$1' AND w.host = 'localhost' AND w.state LIKE 'Waiting for%%lock' AND w.time >= 5) > 0" | new -f; }
all=$(ask -e "SELECT CONCAT(IF(schema_name REGEXP '^[A-Za-z0-9_][A-Za-z0-9_.-]*\$', 'db ', 'odd '), schema_name) FROM information_schema.schemata
  WHERE schema_name NOT IN ('mysql', 'information_schema', 'performance_schema', 'sys') AND schema_name NOT LIKE '#mysql50#%%' ORDER BY schema_name") || exit 3
sort_out
if [ -z "$there" ] && [ -z "$D" ]; then
  if [ -z "$names" ]; then echo "there is no database on it"; exit 3; fi
  m=
fi
size() { ask -D "$1" -e '/*!80000 SET SESSION information_schema_stats_expiry = 0 */; SELECT CAST(COALESCE(SUM(data_length + index_length), 0) AS UNSIGNED) FROM information_schema.tables WHERE table_schema = DATABASE()'; }
need=0
if [ -n "$m" ]; then need=$(size "$m") || exit 3; fi
for n in $names; do s=$(size "$n" 2>/dev/null) || s=0; need=$((need + ${s:-0})); done
# What is loaded is written to the binary log too, if there is one.
load=$need; if [ "$(new -N -B -e 'SELECT @@log_bin' 2>/dev/null)" = 1 ]; then load=$((need * 2)); fi
room $((need + load)) || exit 5
o=; if %[1]s --help 2>/dev/null | grep -q column-statistics; then o=--column-statistics=0; fi
dump() { old %[1]s --single-transaction --routines --triggers --events --no-tablespaces %[4]s $o --result-file="$d/$2" -- "$1"; }
if [ -n "$m" ]; then dump "$m" main || exit 3; fi
for n in $names; do if ! dump "$n" "db.$n"; then failed="$failed $n"; rm -f "$d/db.$n"; fi; done
s=$(($(du -sk $d | cut -f1) * 1024)); if [ $s -gt $load ]; then load=$s; fi
room $load || exit 5
into() { new "$1" < "$2"; }
if [ -n "$m" ]; then loading "$%[3]s_DATABASE" into "$%[3]s_DATABASE" $d/main || exit 4; rm -f $d/main; fi
b=$(printf '\140')
for n in $names; do
  [ -f "$d/db.$n" ] || continue
  made=
  if [ "$(new -N -B -e "SELECT COUNT(*) FROM information_schema.schemata WHERE schema_name = '$n'")" = 0 ]; then
    made=1; letters=$(ask -e "SELECT CONCAT(default_character_set_name, ' COLLATE ', default_collation_name) FROM information_schema.schemata WHERE schema_name = '$n'")
    new -e "CREATE DATABASE $b$n$b CHARACTER SET $letters" 2>/dev/null || new -e "CREATE DATABASE $b$n$b" || { failed="$failed $n"; continue; }
  fi
  if loading "$n" into "$n" "$d/db.$n"; then copied="$copied $n"; else
    failed="$failed $n"; if [ -n "$made" ]; then new -e "DROP DATABASE $b$n$b"; fi
  fi
  rm -f "$d/db.$n"
done
if users=$(ask -e "SELECT DISTINCT user FROM mysql.user WHERE user NOT IN ('', 'root', 'mysql', 'mysql.sys', 'mysql.session', 'mysql.infoschema', 'mariadb.sys', 'healthcheck', 'PUBLIC') ORDER BY user" 2>/dev/null); then
  users=$(printf '%%s\n' "$users" | grep -vxF -e "$%[3]s_USER" | join)
  if [ -n "$users" ]; then say users "$users"; fi
else say blind; fi
if [ -n "$copied" ] && [ -n "$%[3]s_USER" ]; then say rights "$%[3]s_USER"; fi
finish
`, dump, client, env, options)
}

// mongoLook says what the old server has: its size, its databases and its
// users. The restore leaves users out, and so does anything that reads only
// the databases.
const mongoLook = `
const a = db.getSiblingDB("admin"), only = process.env.DOKFORGE_D;
a.auth(process.env.DOKFORGE_U, process.env.DOKFORGE_W);
const names = a.adminCommand({ listDatabases: 1 }).databases.map((d) => d.name).filter((n) => !["admin", "config", "local"].includes(n));
let size = 0;
for (const n of [...names, "admin"]) {
  if (only && n !== only) continue;
  const s = db.getSiblingDB(n).stats();
  size += 2 * Number(s.dataSize) + Number(s.storageSize) + Number(s.indexSize);
}
print("size " + Math.ceil(size));
const list = (kind, all) => { if (all.length) print("dokforge-copy: " + kind + " " + all.map((n) => n.replace(/[\r\n]/g, " ")).join(", ")); };
if (only) list("others", names.filter((n) => n !== only));
try {
  list("users", a.getCollection("system.users").find().toArray().filter((u) => u.db !== "admin" || u.user !== process.env.DOKFORGE_U).map((u) => u.user + " of " + u.db));
  list("roles", a.getCollection("system.roles").find().toArray().map((r) => r.role + " of " + r.db));
} catch (e) { print("dokforge-copy: blind"); }
`

var copies = map[string]string{
	"postgres": copyPostgres,
	"mysql":    copySQL("mysqldump", "mysql", "MYSQL", "--set-gtid-purged=OFF"),
	"mariadb":  copySQL("mariadb-dump", "mariadb", "MARIADB", ""),
	// What people keep in the admin database comes along, and its users, roles
	// and settings do not.
	"mongodb": copyStart + `
data=/data/db; U=${U:-$MONGO_INITDB_ROOT_USERNAME}
conf() { printf 'password: "%s"\n' "$(q "$1")"; }
conf "${W:-$MONGO_INITDB_ROOT_PASSWORD}" > $d/from; conf "$MONGO_INITDB_ROOT_PASSWORD" > $d/to
DOKFORGE_U=$U DOKFORGE_W=${W:-$MONGO_INITDB_ROOT_PASSWORD} DOKFORGE_D=$D mongosh --quiet --norc --host "$H" --port "$P" --eval '` + mongoLook + `' > $d/look || { cat $d/look; exit 3; }
need=$(sed -n 's/^size //p' $d/look)
room "${need:-0}" || exit 5
mongodump --config=$d/from --host="$H" --port="$P" --username="$U" --authenticationDatabase=admin ${D:+--db="$D"} --quiet --archive=$d/main || exit 3
room $(($(wc -c < $d/main))) || exit 5
mongorestore --config=$d/to --username="$MONGO_INITDB_ROOT_USERNAME" --authenticationDatabase=admin --quiet --drop --nsExclude='admin.system.*' --nsExclude='config.*' --archive=$d/main || exit 4
grep '^dokforge-copy: ' $d/look
finish
`,
	// Redis copies itself: it follows the old one until it has everything,
	// and then stops.
	"redis": copyStart + `
data=/data
if [ "$U" = default ]; then U=; fi
old() { REDISCLI_AUTH="${W:-$REDIS_PASSWORD}" redis-cli -h "$H" -p "$P" ${U:+--user "$U"} "$@" < /dev/null 2>&1; }
about=$(old info memory)
need=$(printf '%s\n' "$about" | tr -d '\r' | sed -n 's/^used_memory:\([0-9][0-9]*\)$/\1/p')
if [ -z "$need" ]; then printf '%s\n' "$about" | tail -n 3; exit 3; fi
room $((need * 2)) || exit 5
users=$(old acl list | tr -d '\r')
case $users in
  *NOPERM*) say blind ;;
  *) users=$(printf '%s\n' "$users" | sed -n 's/^user \([^ ]*\) .*/\1/p' | grep -vx default | join)
    if [ -n "$users" ]; then say users "$users"; fi ;;
esac
export REDISCLI_AUTH="$REDIS_PASSWORD"
stop() { redis-cli replicaof no one; redis-cli config set masterauth ''; redis-cli config set masteruser ''; clean; }
trap 'stop >/dev/null' EXIT
printf '%s' "${W:-$REDIS_PASSWORD}" | redis-cli -x config set masterauth >/dev/null
if [ -n "$U" ]; then printf '%s' "$U" | redis-cli -x config set masteruser >/dev/null; fi
redis-cli replicaof "$H" "$P" | grep -q OK || { echo "Redis did not take the address"; exit 3; }
idle=0
while :; do
  i=$(redis-cli info replication | tr -d '\r')
  case $i in
    *master_link_status:up*) exit 0 ;;
    *master_sync_in_progress:1*) idle=0 ;;
    *) idle=$((idle + 1)) ;;
  esac
  if [ $idle -ge 30 ]; then echo "no copy began within 30 seconds: the address or the password is wrong, or that Redis is newer than this one"; exit 3; fi
  sleep 1
done
`,
}

// CopySaid reads what a copy command said: what someone should know of it, in
// sentences, and the rest, which is why it failed if it did.
func CopySaid(out string) (notes []string, rest string) {
	var said []string
	for _, line := range strings.Split(out, "\n") {
		note, ok := strings.CutPrefix(line, "dokforge-copy: ")
		if !ok {
			said = append(said, line)
			continue
		}
		kind, about, _ := strings.Cut(strings.TrimSpace(note), " ")
		switch kind {
		case "room":
			var need, free, keep float64
			if n, _ := fmt.Sscan(about, &need, &free, &keep); n == 3 {
				notes = append(notes, noRoom(need, free, keep))
			}
		case "copied":
			notes = append(notes, "The other databases on the old server came along too: "+about+".")
		case "others":
			notes = append(notes, "Only the database you named was copied. The old server has others, which stay there: "+about+".")
		case "left":
			notes = append(notes, "These databases are still only on the old server, as DokForge cannot copy them: "+about+". Their names have characters it does not take, or they let nobody in.")
		case "templates":
			notes = append(notes, "These templates for new databases did not come along: "+about+".")
		case "failed":
			notes = append(notes, "These databases could not be copied and are still only on the old server: "+about+".")
		case "users":
			notes = append(notes, "These users of the old server did not come along, nor what they may do: "+about+". Make them here if an app signs in as one.")
		case "roles":
			notes = append(notes, "These roles did not come along: "+about+".")
		case "rights":
			notes = append(notes, "In the other databases only root may read and write: give "+about+" its rights there if an app needs them.")
		case "settings":
			notes = append(notes, "Settings that were made for a database or a user did not come along: "+about+".")
		case "blind":
			notes = append(notes, "DokForge could not see which other users the old server has. They do not come along.")
		}
	}
	return notes, strings.TrimSpace(strings.Join(said, "\n"))
}

// noRoom says that a copy of need KB does not fit, with free KB there and keep
// KB to stay free.
func noRoom(need, free, keep float64) string {
	gb := func(kb float64) string { return fmt.Sprintf("%.1f GB", kb/(1<<20)) }
	return fmt.Sprintf("The copy needs about %s while it is made. The server's disk has %s free, and %s of it has to stay free for everything else on it.",
		gb(need), gb(free), gb(keep))
}

// CopyRuns is a command that ends with 0 while a copy runs in a database's
// container.
var CopyRuns = []string{"/bin/sh", "-c", `p=$(cat "${TMPDIR:-/tmp}/dokforge-copy.lock") && tr '\0' ' ' < "/proc/$p/cmdline" | grep -q dokforge-copy`}

// CopyCommand is what copies a database of an engine from src, to run in the
// new database's container, and what goes to its standard input.
func CopyCommand(engineName string, src Source) (command []string, input string, err error) {
	script, ok := copies[engineName]
	if !ok {
		return nil, "", fmt.Errorf("a %s cannot be copied this way", engineName)
	}
	src.Host = strings.TrimSpace(src.Host)
	switch {
	case src.Host == "" || strings.HasPrefix(src.Host, "-") || strings.ContainsAny(src.Host, " \t/@\"'\\,"):
		return nil, "", errors.New("give the old server's host name or IP address, without https:// or a port")
	case src.Port < 1 || src.Port > 65535:
		return nil, "", errors.New("give the port the old database is open at")
	case strings.ContainsAny(src.Username+src.Password+src.Database, "\r\n\x00"):
		return nil, "", errors.New("a name or password cannot span lines")
	case strings.HasPrefix(src.Database, "-") || strings.ContainsAny(src.Database, "=/\"'\\ "):
		return nil, "", errors.New("that is not the name of a database")
	}
	return []string{"/bin/sh", "-c", script},
		fmt.Sprintf("%s\n%d\n%s\n%s\n%s\n", src.Host, src.Port, src.Username, src.Password, src.Database), nil
}
