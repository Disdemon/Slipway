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
const mysqlClient = `umask 077; printf '[client]\nuser=root\npassword=%s\n' "$MYSQL_ROOT_PASSWORD" > /tmp/slipway.cnf; `

var engines = map[string]engine{
	"postgres": {
		dump:       []string{"sh", "-c", `export PGPASSWORD="$POSTGRES_PASSWORD"; exec pg_dump -U "$POSTGRES_USER" -d "$POSTGRES_DB" --format=custom`},
		dumpName:   "pg_dump",
		restoreDir: "/tmp", restoreFile: "slipway-restore.dump",
		restore:     []string{"sh", "-c", `PGPASSWORD="$POSTGRES_PASSWORD" pg_restore -U "$POSTGRES_USER" -d "$POSTGRES_DB" --clean --if-exists --no-owner --single-transaction /tmp/slipway-restore.dump; s=$?; rm -f /tmp/slipway-restore.dump; exit $s`},
		restoreName: "pg_restore",
	},
	"mysql": {
		dump: []string{"sh", "-c", mysqlClient +
			`mysqldump --defaults-extra-file=/tmp/slipway.cnf --single-transaction --routines --triggers --events --databases "$MYSQL_DATABASE"; s=$?; rm -f /tmp/slipway.cnf; exit $s`},
		dumpName:   "mysqldump",
		restoreDir: "/tmp", restoreFile: "slipway-restore.sql",
		restore: []string{"sh", "-c", mysqlClient +
			`mysql --defaults-extra-file=/tmp/slipway.cnf < /tmp/slipway-restore.sql; s=$?; rm -f /tmp/slipway.cnf /tmp/slipway-restore.sql; exit $s`},
		restoreName: "mysql",
	},
	"redis": {
		dump:       []string{"sh", "-c", `f=/tmp/slipway-backup.rdb; REDISCLI_AUTH="$REDIS_PASSWORD" redis-cli --rdb "$f" >&2 || exit 1; cat "$f"; s=$?; rm -f "$f"; exit $s`},
		dumpName:   "redis-cli",
		restoreDir: "/data", restoreFile: "slipway-restore.rdb",
		// The container's command loads slipway-restore.rdb when it starts;
		// see the redis engine in internal/state/databases.go.
	},
}

// Commands are how an engine's database is dumped and loaded in its
// container, for scripts that run without Slipway, such as slip eject's.
type Commands struct {
	// Dump writes the dump to stdout.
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
	return Commands{Dump: e.dump, RestoreDir: e.restoreDir, RestoreFile: e.restoreFile, Restore: e.restore}, ok
}
