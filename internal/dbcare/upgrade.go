package dbcare

import (
	"fmt"
	"strings"
)

// Moving a database to a newer version: the new version runs beside the old
// one, with a volume of its own, and the new version's own tools read the
// old one. The old one is never written to, but for the switch that has it
// refuse writes.

// CanUpgrade reports whether an engine's data can be copied to a newer
// version this way. MongoDB's cannot: its data names the host it runs on.
func CanUpgrade(engine string) bool { return engine != "mongodb" && Known(engine) }

// How a copy ends besides 0.
const (
	// Unread is that the old database could not be read.
	Unread = 3
	// Unwritten is that the data did not get into the new one.
	Unwritten = 4
)

const pgReadOnly = "default_transaction_read_only"

// pgWrites counts the rows ever changed in all of the app's tables: with
// writes paused it stays the same.
const pgWrites = "SELECT 'writes ' || coalesce(sum(n_tup_ins + n_tup_upd + n_tup_del), 0) FROM pg_stat_user_tables;"

// Pause has a database refuse writes. Reading goes on. It ends with what
// Writes prints.
func Pause(engine string) Command {
	switch engine {
	case "postgres":
		// The setting is in the old data's own configuration, which no dump
		// has in it, and lasts when the database starts again.
		return shell(psql, "ALTER SYSTEM SET "+pgReadOnly+` = on;
SELECT 1 WHERE pg_reload_conf() IS NULL;
SELECT 1 WHERE pg_sleep(1) IS NULL;
SELECT 1 FROM (SELECT pg_terminate_backend(pid) AS ended FROM pg_stat_activity WHERE backend_type = 'client backend' AND pid <> pg_backend_pid()) t WHERE ended IS NULL;
SELECT 1 WHERE pg_sleep(2) IS NULL;
`+pgWrites+"\n")
	case "mysql":
		// super_read_only is for root too.
		return shell(clientOf(engine), "SET GLOBAL super_read_only = ON;\n"+mysqlWrites)
	case "mariadb":
		return shell(clientOf(engine), "SET GLOBAL read_only = ON;\n"+mariaWrites)
	}
	// It takes writes only with this many followers, which it never has.
	return shell(redisCLI+" config set min-replicas-to-write 99 | grep -q OK && "+redisWrites, "")
}

// Resume has it take writes again. It does no harm to one that does.
func Resume(engine string) Command {
	switch engine {
	case "postgres":
		return shell(psql, "ALTER SYSTEM RESET "+pgReadOnly+`;
SELECT 1 WHERE pg_reload_conf() IS NULL;
SELECT 1 WHERE pg_sleep(1) IS NULL;
SELECT 1 FROM (SELECT pg_terminate_backend(pid) AS ended FROM pg_stat_activity WHERE backend_type = 'client backend' AND pid <> pg_backend_pid()) t WHERE ended IS NULL;
`)
	case "mysql":
		return shell(clientOf(engine), "SET GLOBAL super_read_only = OFF;\nSET GLOBAL read_only = OFF;\n")
	case "mariadb":
		return shell(clientOf(engine), "SET GLOBAL read_only = OFF;\n")
	}
	return shell(redisCLI+` config set min-replicas-to-write 0 | grep -q OK`, "")
}

// Writes prints something that stays the same for as long as nothing could
// write: Postgres's count of changed rows, since an app may insist there, and
// elsewhere the setting, which is gone once the database started again.
func Writes(engine string) Command {
	switch engine {
	case "postgres":
		return shell(psql, pgWrites+"\n")
	case "mysql":
		return shell(clientOf(engine), mysqlWrites)
	case "mariadb":
		return shell(clientOf(engine), mariaWrites)
	}
	return shell(redisWrites, "")
}

const (
	mysqlWrites = "SELECT CONCAT('writes ', @@global.super_read_only);\n"
	mariaWrites = "SELECT CONCAT('writes ', @@global.read_only);\n"
	redisWrites = `echo "writes $(` + redisCLI + ` config get min-replicas-to-write | tail -n 1)"`
)

const redisCLI = `REDISCLI_AUTH="$REDIS_PASSWORD" redis-cli`

// upgradeRead takes the old database's address from standard input. What
// goes on inside is said on the standard output, where the last lines are
// kept.
const upgradeRead = `umask 077; f=/tmp/dokforge-upgrade
IFS= read -r H; IFS= read -r P
clean() { rm -f $f $f.*; }; clean; trap clean EXIT; trap 'exit 1' HUP TERM INT
exec 2>&1
`

// Who can sign in comes first, with their passwords as the server keeps
// them, then each database with all that belongs to it: owners, rights and
// settings. A dump goes straight into the new database, so it takes no disk
// of its own.
const upgradePostgres = upgradeRead + `
export PGPASSWORD="$POSTGRES_PASSWORD" PGCONNECT_TIMEOUT=20 PGOPTIONS='-c default_transaction_read_only=off'
old="-w -h $H -p $P"
pg_dumpall $old -U "$POSTGRES_USER" --roles-only > $f.roles || exit 3
psql -X -q -U "$POSTGRES_USER" -d postgres -f $f.roles > $f.said 2>&1
if grep ERROR $f.said | grep -v 'already exists'; then exit 4; fi
psql -X -At $old -U "$POSTGRES_USER" -d postgres -c "SELECT datname FROM pg_database WHERE datallowconn AND NOT datistemplate ORDER BY 1" > $f.names || exit 3
while IFS= read -r d; do
  { pg_dump $old -U "$POSTGRES_USER" --format=custom --compress=0 --no-tablespaces -- "$d" < /dev/null || : > $f.bad; } |
    pg_restore -U "$POSTGRES_USER" -d template1 --clean --if-exists --create --exit-on-error --no-tablespaces
  [ $? = 0 ] && [ ! -e $f.bad ] || exit 4
done < $f.names
vacuumdb -U "$POSTGRES_USER" --all --analyze-only --quiet || true
`

// The users come first, then the data, then what each user may do: a right
// on a table needs the table.
func upgradeMySQL(vars, dump, client, users, options string) string {
	return upgradeRead + fmt.Sprintf(`
conf() { printf '[client]\nuser=root\npassword="%%s"\nloose-skip-ssl-verify-server-cert\n' "$%[1]s_ROOT_PASSWORD"; }
conf > $f.cnf
from="--defaults-extra-file=$f.cnf --host=$H --port=$P --protocol=tcp"
to="--defaults-extra-file=$f.cnf"
# What the database does by the clock waits until it has taken over.
%[3]s $to -e "SET GLOBAL event_scheduler = OFF" || exit 4
# Some passwords are kept as bytes that are no text.
hex=; if %[3]s $from -e "SELECT @@print_identified_with_as_hex" >/dev/null 2>&1; then hex='SET SESSION print_identified_with_as_hex = ON; '; fi
%[3]s $from -N -B -r -e "SELECT CONCAT(QUOTE(user), '@', QUOTE(host)) FROM mysql.user WHERE user NOT IN ('', 'root', 'mysql', 'mysql.sys', 'mysql.session', 'mysql.infoschema', 'mariadb.sys', 'healthcheck')%[4]s" > $f.users || exit 3
while IFS= read -r u; do
  printf 'DROP USER IF EXISTS %%s;\n' "$u" >> $f.make
  %[3]s $from -N -B -r -e "${hex}SHOW CREATE USER $u" < /dev/null > $f.one || exit 3
  sed 's/$/;/' $f.one >> $f.make
  %[3]s $from -N -B -r -e "SHOW GRANTS FOR $u" < /dev/null > $f.one || exit 3
  sed 's/$/;/' $f.one >> $f.rights
done < $f.users
touch $f.make $f.rights
%[3]s $to < $f.make || exit 4
%[3]s $from -N -B -r -e "SELECT schema_name FROM information_schema.schemata WHERE schema_name NOT IN ('mysql', 'sys', 'information_schema', 'performance_schema')" > $f.names || exit 3
o=; if %[2]s --help 2>/dev/null | grep -q column-statistics; then o=--column-statistics=0; fi
while IFS= read -r d; do
  { %[2]s $from --single-transaction --quick --routines --triggers --events --no-tablespaces %[5]s $o --databases -- "$d" < /dev/null || : > $f.bad; } | %[3]s $to
  [ $? = 0 ] && [ ! -e $f.bad ] || exit 4
done < $f.names
%[3]s $to < $f.rights || exit 4
`, vars, dump, client, users, options)
}

// Redis follows the old one until it has everything, and then stands alone.
const upgradeRedis = upgradeRead + `
export REDISCLI_AUTH="$REDIS_PASSWORD"
stop() { redis-cli replicaof no one; redis-cli config set masterauth ''; clean; }
trap 'stop >/dev/null' EXIT
printf '%s' "$REDIS_PASSWORD" | redis-cli -x config set masterauth >/dev/null
redis-cli replicaof "$H" "$P" | grep -q OK || { echo "Redis did not take the address"; exit 3; }
idle=0
while :; do
  i=$(redis-cli info replication | tr -d '\r')
  case $i in
    *master_link_status:up*) break ;;
    *master_sync_in_progress:1*) idle=0 ;;
    *) idle=$((idle + 1)) ;;
  esac
  if [ $idle -ge 30 ]; then echo "no copy began within 30 seconds"; exit 3; fi
  sleep 1
done
# What it has is written to disk before the next one starts on it.
stop >/dev/null
redis-cli bgrewriteaof >/dev/null
sleep 1
while redis-cli info persistence | tr -d '\r' | grep -Eq 'aof_rewrite_(in_progress|scheduled):1'; do sleep 1; done
`

// Copy fills a new, empty database of a newer version from the old one at
// host and port. It runs in the new one, which has the old one's passwords.
func Copy(engine, host string, port int) Command {
	script := upgradePostgres
	switch engine {
	case "mysql":
		script = upgradeMySQL("MYSQL", "mysqldump", "mysql", "", "--set-gtid-purged=OFF")
	case "mariadb":
		script = upgradeMySQL("MARIADB", "mariadb-dump", "mariadb", " AND is_role = 'N'", "")
	case "redis":
		script = upgradeRedis
	}
	return shell(script, fmt.Sprintf("%s\n%d\n", host, port))
}

// ParseWrites finds what Pause and Writes printed.
func ParseWrites(out string) string {
	for line := range strings.Lines(out) {
		if n, ok := strings.CutPrefix(strings.TrimSpace(line), "writes "); ok {
			return n
		}
	}
	return ""
}
