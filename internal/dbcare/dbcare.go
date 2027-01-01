// Package dbcare has the commands that look after a database DokForge runs:
// they change its passwords, keep its look-only logins, and move its data to
// a newer version. Each runs in a database's own container, with the client
// that is there. See docs/adr/0119-database-care.md.
package dbcare

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/Disdemon/DokForge/internal/failover"
)

// Command is what to run in a database's container. Input goes to its
// standard input: no list of processes shows what is in it.
type Command struct {
	Args  []string
	Input string
}

func shell(script, input string) Command {
	return Command{Args: []string{"/bin/sh", "-c", script}, Input: input}
}

// psql runs statements from standard input as the app's user, which is the
// superuser. Passwords stay out of the server's log.
const psql = `export PGPASSWORD="$POSTGRES_PASSWORD" PGOPTIONS='-c default_transaction_read_only=off'
exec psql -X -q -At -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"`

const quietLog = "SET log_statement = 'none';\nSET log_min_error_statement = 'panic';\nSET log_min_duration_statement = -1;\n"

// mysqlClient runs statements from standard input as root, whose password is
// in a file only the container's root reads.
func mysqlClient(vars, client string) string {
	return `umask 077; f=$(mktemp); trap 'rm -f "$f"' EXIT
printf '[client]\nuser=root\npassword="%s"\n' "$` + vars + `_ROOT_PASSWORD" > "$f"
` + client + ` --defaults-extra-file="$f" -N -B`
}

func clientOf(engine string) string {
	if engine == "mariadb" {
		return mysqlClient("MARIADB", "mariadb")
	}
	return mysqlClient("MYSQL", "mysql")
}

// mongosh runs JavaScript signed in as the app's user, which is root. It
// gets the first line of standard input as process.env.DOKFORGE_IN.
func mongosh(js, input string) Command {
	return Command{Input: input + "\n", Args: []string{"/bin/sh", "-c",
		`IFS= read -r DOKFORGE_IN; export DOKFORGE_IN; exec mongosh --quiet --host 127.0.0.1 --eval "$0"`,
		`const admin = db.getSiblingDB("admin"); admin.auth(process.env.MONGO_INITDB_ROOT_USERNAME, process.env.MONGO_INITDB_ROOT_PASSWORD); ` + js}}
}

// quote makes a string literal of a value for SQL.
func quote(engine, v string) string {
	if engine != "postgres" {
		v = strings.ReplaceAll(v, `\`, `\\`)
	}
	return "'" + strings.ReplaceAll(v, "'", "''") + "'"
}

func ident(engine, v string) string {
	if engine == "postgres" {
		return `"` + strings.ReplaceAll(v, `"`, `""`) + `"`
	}
	return "`" + strings.ReplaceAll(v, "`", "``") + "`"
}

// Login is somebody who can sign in to a database, besides the app and the
// database's own administrators.
type Login struct {
	Name string `json:"name"`
	// LookOnly is set for one that DokForge made, which cannot change data.
	LookOnly bool `json:"look_only"`
}

// lookOnly ends the name of a look-only login. It is how DokForge knows the
// ones it made, whatever happened to the database since.
const lookOnly = "_readonly"

var loginRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,21}$`)

// LoginName is the name of the look-only login for somebody.
func LoginName(who string) (string, error) {
	who = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(who)), lookOnly)
	if !loginRe.MatchString(who) {
		return "", errors.New("give a name of lowercase letters, digits and underscores that starts with a letter, at most 22 characters")
	}
	return who + lookOnly, nil
}

// HasLogins reports whether an engine's database can have look-only logins.
// Redis forgets its users when it starts again.
func HasLogins(engine string) bool { return engine != "redis" && Known(engine) }

// Known reports whether this package can look after an engine at all.
func Known(engine string) bool {
	switch engine {
	case "postgres", "mysql", "mariadb", "mongodb", "redis":
		return true
	}
	return false
}

// SetPasswords changes the passwords inside a database: secrets are its new
// secrets, by name, and user the app's user. ok is false when the database
// reads its password when it starts, so that there is nothing to run.
func SetPasswords(engine, user string, secrets map[string]string) (c Command, ok bool) {
	switch engine {
	case "postgres":
		return shell(psql, fmt.Sprintf("%sALTER ROLE %s PASSWORD %s;\n", quietLog, ident(engine, user), quote(engine, secrets["POSTGRES_PASSWORD"]))), true
	case "mysql", "mariadb":
		vars := strings.ToUpper(engine)
		root := quote(engine, secrets[vars+"_ROOT_PASSWORD"])
		sql := ""
		if user != "" && user != "root" {
			sql = fmt.Sprintf("ALTER USER IF EXISTS %s@'%%' IDENTIFIED BY %s;\n", quote(engine, user), quote(engine, secrets[vars+"_PASSWORD"]))
		}
		// Root last: the client signs in with the old one once.
		sql += fmt.Sprintf("ALTER USER IF EXISTS 'root'@'localhost' IDENTIFIED BY %[1]s, 'root'@'%%' IDENTIFIED BY %[1]s;\n", root)
		return shell(clientOf(engine), sql), true
	case "mongodb":
		return mongosh(`admin.changeUserPassword(process.env.MONGO_INITDB_ROOT_USERNAME, process.env.DOKFORGE_IN);`,
			secrets["MONGO_INITDB_ROOT_PASSWORD"]), true
	}
	return Command{}, false
}

// SignedIn is a command that signs in with other passwords than the
// container's variables have: those that are true since they were changed.
func SignedIn(c Command, secrets map[string]string) Command {
	first, input := "", ""
	for _, k := range slices.Sorted(maps.Keys(secrets)) {
		first += "IFS= read -r " + k + "; export " + k + "\n"
		input += secrets[k] + "\n"
	}
	args := slices.Clone(c.Args)
	args[2] = first + args[2]
	return Command{Args: args, Input: input + c.Input}
}

// ListLogins prints each login on a line.
func ListLogins(engine string) Command {
	switch engine {
	case "postgres":
		return shell(psql, `SELECT rolname FROM pg_roles WHERE rolcanlogin AND rolname <> current_user AND rolname <> '`+failover.Role+`' ORDER BY 1;`)
	case "mongodb":
		return mongosh(`admin.getUsers().users.map((u) => u.user).filter((u) => u !== process.env.MONGO_INITDB_ROOT_USERNAME).sort().forEach((u) => print(u));`, "")
	case "mariadb":
		return shell(clientOf(engine), `SELECT DISTINCT user FROM mysql.user WHERE is_role = 'N' ORDER BY 1;`)
	}
	return shell(clientOf(engine), `SELECT DISTINCT user FROM mysql.user ORDER BY 1;`)
}

// own are the users that MySQL's and MariaDB's images make for themselves.
var own = map[string]bool{"": true, "root": true, "mysql": true, "mysql.sys": true, "mysql.session": true, "mysql.infoschema": true,
	"mariadb.sys": true, "healthcheck": true, "PUBLIC": true}

// ParseLogins reads what ListLogins printed. user is the app's, which is
// left out.
func ParseLogins(out, user string) []Login {
	logins := []Login{}
	for line := range strings.Lines(out) {
		name := strings.TrimRight(line, "\r\n")
		if own[name] || name == user {
			continue
		}
		logins = append(logins, Login{Name: name, LookOnly: IsLookOnly(name)})
	}
	return logins
}

// IsLookOnly reports whether a login's name is one that DokForge gave.
func IsLookOnly(name string) bool {
	who, ok := strings.CutSuffix(name, lookOnly)
	return ok && loginRe.MatchString(who)
}

// AddLogin makes a login that can read all the data of the app's database
// and change none of it.
func AddLogin(engine, database, login, password string) Command {
	switch engine {
	case "postgres":
		// pg_read_all_data covers the tables of tomorrow too. That new
		// sessions only read is a second lock, not the one that holds.
		return shell(psql+" -1", fmt.Sprintf(`%[1]sCREATE ROLE %[2]s LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD %[3]s;
GRANT pg_read_all_data TO %[2]s;
ALTER ROLE %[2]s SET default_transaction_read_only = on;
`, quietLog, ident(engine, login), quote(engine, password)))
	case "mongodb":
		return mongosh(`const [user, pwd, name] = process.env.DOKFORGE_IN.split(" "); admin.createUser({ user, pwd, roles: [{ role: "read", db: name }] });`,
			login+" "+password+" "+database)
	}
	// _ and % in the name of a database stand for others in a GRANT.
	name := strings.NewReplacer(`\`, `\\`, "_", `\_`, "%", `\%`).Replace(database)
	return shell(clientOf(engine), fmt.Sprintf("CREATE USER %[1]s@'%%' IDENTIFIED BY %[2]s;\nGRANT SELECT, SHOW VIEW ON %[3]s.* TO %[1]s@'%%';\n",
		quote(engine, login), quote(engine, password), ident(engine, name)))
}

// RemoveLogin takes a login away and ends its connections.
func RemoveLogin(engine, login string) Command {
	switch engine {
	case "postgres":
		return shell(psql, fmt.Sprintf(`ALTER ROLE %[1]s NOLOGIN;
SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = %[2]s;
DROP OWNED BY %[1]s;
DROP ROLE %[1]s;
`, ident(engine, login), quote(engine, login)))
	case "mongodb":
		return mongosh(`admin.dropUser(process.env.DOKFORGE_IN);`, login)
	}
	// Its open connections lose their rights with it.
	return shell(clientOf(engine), fmt.Sprintf("REVOKE ALL PRIVILEGES, GRANT OPTION FROM %[1]s@'%%';\nDROP USER %[1]s@'%%';\n", quote(engine, login)))
}
