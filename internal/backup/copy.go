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
)

// copyRead takes the source from standard input, which no list of processes
// shows.
const copyRead = `umask 077; f=/tmp/slipway-copy
IFS= read -r H; IFS= read -r P; IFS= read -r U; IFS= read -r W; IFS= read -r D
q() { printf '%s' "$1" | sed 's/[\\"]/\\&/g'; }
clean() { rm -f $f $f.from $f.to; }; clean; trap clean EXIT; trap 'exit 1' HUP TERM INT
`

func copySQL(dump, client, env, options string) string {
	return copyRead + fmt.Sprintf(`
if [ -z "$U$W" ]; then U=root; W=$%[3]s_ROOT_PASSWORD; fi
conf() { printf '[client]\nuser="%%s"\npassword="%%s"\nloose-skip-ssl-verify-server-cert\n' "$(q "$1")" "$(q "$2")"; }
conf "$U" "$W" > $f.from; conf root "$%[3]s_ROOT_PASSWORD" > $f.to
o=; if %[1]s --help 2>/dev/null | grep -q column-statistics; then o=--column-statistics=0; fi
%[1]s --defaults-extra-file=$f.from --host="$H" --port="$P" --protocol=tcp --single-transaction --routines --triggers --events --no-tablespaces %[4]s $o --result-file=$f -- "${D:-$%[3]s_DATABASE}" || exit 3
%[2]s --defaults-extra-file=$f.to "$%[3]s_DATABASE" < $f || exit 4
`, dump, client, env, options)
}

var copies = map[string]string{
	"postgres": copyRead + `
export PGCONNECT_TIMEOUT=20
PGPASSWORD="${W:-$POSTGRES_PASSWORD}" pg_dump -w -h "$H" -p "$P" -U "${U:-$POSTGRES_USER}" -d "${D:-$POSTGRES_DB}" --format=custom --no-owner --no-acl --file=$f || exit 3
export PGPASSWORD="$POSTGRES_PASSWORD"
pg_restore -U "$POSTGRES_USER" -d "$POSTGRES_DB" --clean --if-exists --no-owner --no-acl --single-transaction $f || exit 4
psql -q -U "$POSTGRES_USER" -d "$POSTGRES_DB" -c ANALYZE >/dev/null 2>&1 || true
`,
	"mysql":   copySQL("mysqldump", "mysql", "MYSQL", "--set-gtid-purged=OFF"),
	"mariadb": copySQL("mariadb-dump", "mariadb", "MARIADB", ""),
	"mongodb": copyRead + `
conf() { printf 'password: "%s"\n' "$(q "$1")"; }
conf "${W:-$MONGO_INITDB_ROOT_PASSWORD}" > $f.from; conf "$MONGO_INITDB_ROOT_PASSWORD" > $f.to
mongodump --config=$f.from --host="$H" --port="$P" --username="${U:-$MONGO_INITDB_ROOT_USERNAME}" --authenticationDatabase=admin ${D:+--db="$D"} --quiet --archive=$f || exit 3
mongorestore --config=$f.to --username="$MONGO_INITDB_ROOT_USERNAME" --authenticationDatabase=admin --quiet --drop --nsExclude='admin.*' --nsExclude='config.*' --archive=$f || exit 4
`,
	// Redis copies itself: it follows the old one until it has everything,
	// and then stops.
	"redis": copyRead + `
export REDISCLI_AUTH="$REDIS_PASSWORD"
stop() { redis-cli replicaof no one; redis-cli config set masterauth ''; redis-cli config set masteruser ''; clean; }
trap 'stop >/dev/null' EXIT
printf '%s' "${W:-$REDIS_PASSWORD}" | redis-cli -x config set masterauth >/dev/null
if [ -n "$U" ] && [ "$U" != default ]; then printf '%s' "$U" | redis-cli -x config set masteruser >/dev/null; fi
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
