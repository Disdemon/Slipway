package backup

// engine is how one database engine is dumped and loaded inside its
// container. The commands read the credentials from the container's own
// environment, so they never pass through the agent.
type engine struct {
	dump     []string
	dumpName string
	// The dump is copied to restoreDir/restoreFile and then restore runs;
	// with no restore command, the container is started again and loads
	// the file itself.
	restoreDir, restoreFile string
	restore                 []string
	restoreName             string
}

// mysqlClient writes a client options file, so the root password is not on
// a command line.
const mysqlClient = `umask 077; printf '[client]\nuser=root\npassword=%s\n' "$MYSQL_ROOT_PASSWORD" > /tmp/dokforge.cnf; `

// mariadbClient is mysqlClient for MariaDB's variables.
const mariadbClient = `umask 077; printf '[client]\nuser=root\npassword=%s\n' "$MARIADB_ROOT_PASSWORD" > /tmp/dokforge.cnf; `

// mongoClient writes the root password to a config file the MongoDB tools
// read, so it is not on a command line.
const mongoClient = `umask 077; printf 'password: "%s"\n' "$MONGO_INITDB_ROOT_PASSWORD" > /tmp/dokforge-mongo.yaml; `

// mongoAuth are the MongoDB tools' options to sign in as the root user.
const mongoAuth = `--config=/tmp/dokforge-mongo.yaml --username="$MONGO_INITDB_ROOT_USERNAME" --authenticationDatabase=admin`

var engines = map[string]engine{
	"postgres": {
		dump:       []string{"sh", "-c", `export PGPASSWORD="$POSTGRES_PASSWORD"; exec pg_dump -U "$POSTGRES_USER" -d "$POSTGRES_DB" --format=custom`},
		dumpName:   "pg_dump",
		restoreDir: "/tmp", restoreFile: "dokforge-restore.dump",
		restore:     []string{"sh", "-c", pgRestore + `one "$@"`},
		restoreName: "pg_restore",
	},
	"mysql": {
		dump:       []string{"sh", "-c", mysqlDump(mysqlClient, "mysqldump", "mysql")},
		dumpName:   "mysqldump",
		restoreDir: "/tmp", restoreFile: "dokforge-restore.sql",
		restore: []string{"sh", "-c", mysqlClient +
			`mysql --defaults-extra-file=/tmp/dokforge.cnf < /tmp/dokforge-restore.sql; s=$?; rm -f /tmp/dokforge.cnf /tmp/dokforge-restore.sql; exit $s`},
		restoreName: "mysql",
	},
	"mariadb": {
		dump:       []string{"sh", "-c", mysqlDump(mariadbClient, "mariadb-dump", "mariadb")},
		dumpName:   "mariadb-dump",
		restoreDir: "/tmp", restoreFile: "dokforge-restore.sql",
		restore: []string{"sh", "-c", mariadbClient +
			`mariadb --defaults-extra-file=/tmp/dokforge.cnf < /tmp/dokforge-restore.sql; s=$?; rm -f /tmp/dokforge.cnf /tmp/dokforge-restore.sql; exit $s`},
		restoreName: "mariadb",
	},
	// The archive holds every database but local. A restore drops and loads
	// the collections in it, and leaves users, roles and the replica set's
	// settings as they are, so the database keeps its own credentials.
	"mongodb": {
		dump: []string{"sh", "-c", mongoClient +
			`mongodump ` + mongoAuth + ` --quiet --archive; s=$?; rm -f /tmp/dokforge-mongo.yaml; exit $s`},
		dumpName:   "mongodump",
		restoreDir: "/tmp", restoreFile: "dokforge-restore.archive",
		restore: []string{"sh", "-c", mongoClient +
			`mongorestore ` + mongoAuth + ` --quiet --drop --nsExclude='admin.*' --nsExclude='config.*' --archive=/tmp/dokforge-restore.archive; s=$?; rm -f /tmp/dokforge-mongo.yaml /tmp/dokforge-restore.archive; exit $s`},
		restoreName: "mongorestore",
	},
	"redis": {
		dump:       []string{"sh", "-c", `f=/tmp/dokforge-backup.rdb; REDISCLI_AUTH="$REDIS_PASSWORD" redis-cli --rdb "$f" >&2 || exit 1; cat "$f"; s=$?; rm -f "$f"; exit $s`},
		dumpName:   "redis-cli",
		restoreDir: "/data", restoreFile: "dokforge-restore.rdb",
		// The container's command loads dokforge-restore.rdb when it starts;
		// see the redis engine in internal/state/databases.go.
	},
}

// Commands are how an engine's database is dumped and loaded in its
// container, for scripts that run without DokForge, such as dok eject's.
type Commands struct {
	// Dump writes a dump of every database to stdout.
	Dump []string
	// The dump is copied to RestoreDir/RestoreFile, then Restore runs;
	// with no Restore, the container is started again and loads the file
	// itself.
	RestoreDir, RestoreFile string
	Restore                 []string
}

// EngineCommands returns the commands for an engine, if it has them.
func EngineCommands(engineName string) (Commands, bool) {
	e, ok := engines[engineName]
	if engineName == "postgres" {
		e.dump, e.restore = []string{"sh", "-c", pgDumpAll}, []string{"sh", "-c", pgRestoreAll}
	}
	return Commands{Dump: e.dump, RestoreDir: e.restoreDir, RestoreFile: e.restoreFile, Restore: e.restore}, ok
}
