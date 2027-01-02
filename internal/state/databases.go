package state

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Disdemon/DokForge/internal/workload"
)

// Database makes a service a database DokForge runs: it picks the image, the
// volume, the health check and the credentials. See
// docs/adr/0012-databases.md.
type Database struct {
	// Engine is postgres, mysql, mariadb, mongodb or redis.
	Engine string `json:"engine"`
	// Version is the image tag, such as 17 or 8.4; empty means the engine's
	// default.
	Version string `json:"version,omitempty"`
	// Backup is how often it is backed up: hourly, daily, weekly, or empty
	// for only when asked. Keep is how many scheduled backups are kept; 0
	// means DefaultKeep.
	Backup string `json:"backup,omitempty"`
	Keep   int    `json:"keep,omitempty"`
}

// Backup schedules.
const (
	BackupHourly = "hourly"
	BackupDaily  = "daily"
	BackupWeekly = "weekly"
)

// BackupEvery is how long apart scheduled backups are.
var BackupEvery = map[string]time.Duration{
	BackupHourly: time.Hour,
	BackupDaily:  24 * time.Hour,
	BackupWeekly: 7 * 24 * time.Hour,
}

// DefaultKeep is how many scheduled backups are kept when not said.
const DefaultKeep = 7

const maxKeep = 1000

// Database engines.
const (
	EnginePostgres = "postgres"
	EngineMySQL    = "mysql"
	EngineMariaDB  = "mariadb"
	EngineMongoDB  = "mongodb"
	EngineRedis    = "redis"
	// EngineGarage keeps files, not tables: see docs/adr/0092-file-storage.md.
	EngineGarage = "garage"
)

// engine is what DokForge knows about running one database engine.
type engine struct {
	image string
	// tag is what comes before the version in the image's tag.
	tag            string
	defaultVersion string
	port           int
	// path is where its data lives, for a version.
	path func(version string) string
	// user and name are plain variables it is set up with; secrets are the
	// passwords DokForge generates.
	plain   map[string]string
	secrets []string
	// hex are the secrets that must be 32 bytes in hex.
	hex []string
	// urlVar is the variable with a URL to connect with, and url builds it
	// from a reference to the service's variables.
	urlVar string
	url    func(ref func(key string) string, port int) string
	// shares are the variables others need besides that URL, each with the
	// service's own variable it has the value of.
	shares map[string]string
	// config is a file written into the container, configVar the variable with
	// its content, and configText that content, given the service's private
	// host.
	config, configVar, configText string
	// files is set for an engine that keeps files over HTTP: it is backed up
	// by copying its volume, can have domains, and has no tables, console or
	// public port.
	files bool
	// command, if set, is the container's command.
	command []string
	// With public access on, the container's command is tlsFiles, which
	// writes the certificate for tlsOwner, then tlsStart, which starts the
	// database with TLS on beside plain connections. tlsPort, if set, is
	// where it takes TLS; otherwise port does both.
	tlsOwner string
	tlsStart string
	tlsPort  int
}

var engines = map[string]engine{
	EnginePostgres: {
		image: "postgres", defaultVersion: "17", port: 5432,
		// Postgres 18 images keep data in a directory per major version
		// under /var/lib/postgresql.
		path: func(v string) string {
			if major(v) >= 18 {
				return "/var/lib/postgresql"
			}
			return "/var/lib/postgresql/data"
		},
		plain:   map[string]string{"POSTGRES_USER": "app", "POSTGRES_DB": "app"},
		secrets: []string{"POSTGRES_PASSWORD"},
		urlVar:  "DATABASE_URL",
		url: func(ref func(string) string, port int) string {
			return fmt.Sprintf("postgresql://%s:%s@%s:%d/%s", ref("POSTGRES_USER"), ref("POSTGRES_PASSWORD"), ref(VarPrivateHost), port, ref("POSTGRES_DB"))
		},
		tlsOwner: "postgres",
		tlsStart: `exec docker-entrypoint.sh postgres -c ssl=on -c ssl_cert_file=/tmp/dokforge-tls.crt -c ssl_key_file=/tmp/dokforge-tls.key`,
	},
	EngineMySQL: {
		image: "mysql", defaultVersion: "8.4", port: 3306,
		path:    func(string) string { return "/var/lib/mysql" },
		plain:   map[string]string{"MYSQL_USER": "app", "MYSQL_DATABASE": "app"},
		secrets: []string{"MYSQL_PASSWORD", "MYSQL_ROOT_PASSWORD"},
		urlVar:  "DATABASE_URL",
		url: func(ref func(string) string, port int) string {
			return fmt.Sprintf("mysql://%s:%s@%s:%d/%s", ref("MYSQL_USER"), ref("MYSQL_PASSWORD"), ref(VarPrivateHost), port, ref("MYSQL_DATABASE"))
		},
		tlsOwner: "mysql",
		tlsStart: `exec docker-entrypoint.sh mysqld --ssl-cert=/tmp/dokforge-tls.crt --ssl-key=/tmp/dokforge-tls.key`,
	},
	EngineMariaDB: {
		image: "mariadb", defaultVersion: "11.8", port: 3306,
		path:    func(string) string { return "/var/lib/mysql" },
		plain:   map[string]string{"MARIADB_USER": "app", "MARIADB_DATABASE": "app"},
		secrets: []string{"MARIADB_PASSWORD", "MARIADB_ROOT_PASSWORD"},
		urlVar:  "DATABASE_URL",
		// MariaDB speaks MySQL's protocol, and drivers and ORMs know mysql://.
		url: func(ref func(string) string, port int) string {
			return fmt.Sprintf("mysql://%s:%s@%s:%d/%s", ref("MARIADB_USER"), ref("MARIADB_PASSWORD"), ref(VarPrivateHost), port, ref("MARIADB_DATABASE"))
		},
		tlsOwner: "mysql",
		tlsStart: `exec docker-entrypoint.sh mariadbd --ssl-cert=/tmp/dokforge-tls.crt --ssl-key=/tmp/dokforge-tls.key`,
	},
	EngineMongoDB: {
		image: "mongo", defaultVersion: "8.0", port: 27017,
		path: func(string) string { return "/data/db" },
		// The root user, in the admin database, is the app's. app is the
		// database the URL names; MongoDB makes it on the first write.
		plain:   map[string]string{"MONGO_INITDB_ROOT_USERNAME": "app", "MONGO_INITDB_DATABASE": "app"},
		secrets: []string{"MONGO_INITDB_ROOT_PASSWORD", "MONGO_REPLICA_KEY"},
		urlVar:  "MONGO_URL",
		url: func(ref func(string) string, port int) string {
			return fmt.Sprintf("mongodb://%s:%s@%s:%d/%s?authSource=admin&replicaSet=%s", ref("MONGO_INITDB_ROOT_USERNAME"), ref("MONGO_INITDB_ROOT_PASSWORD"), ref(VarPrivateHost), port, ref("MONGO_INITDB_DATABASE"), mongoReplicaSet)
		},
		command:  []string{"sh", "-c", mongoStart},
		tlsOwner: "mongodb",
		// The self-signed certificate is its own CA; clients need not
		// present one.
		tlsStart: strings.Replace(strings.Replace(mongoStart, mongoLimit, "", 1), "--bind_ip_all",
			"--bind_ip_all --tlsMode allowTLS --tlsCertificateKeyFile /tmp/dokforge-tls.pem --tlsCAFile /tmp/dokforge-tls.crt --tlsAllowConnectionsWithoutCertificates", 1),
	},
	EngineRedis: {
		image: "redis", defaultVersion: "7.4", port: 6379,
		path:    func(string) string { return "/data" },
		secrets: []string{"REDIS_PASSWORD"},
		urlVar:  "REDIS_URL",
		url: func(ref func(string) string, port int) string {
			return fmt.Sprintf("redis://default:%s@%s:%d", ref("REDIS_PASSWORD"), ref(VarPrivateHost), port)
		},
		// The password comes from the environment, so it is not in the
		// command line Docker shows. A restore leaves dokforge-restore.rdb in
		// the volume and starts the container again: Redis then loads it
		// with the append-only file off, and turns that on again, which
		// rewrites it from what was loaded.
		command:  []string{"sh", "-c", redisStart},
		tlsOwner: "redis",
		tlsPort:  6380,
		tlsStart: strings.ReplaceAll(redisStart, `--requirepass "$REDIS_PASSWORD"`,
			`--requirepass "$REDIS_PASSWORD" --tls-port 6380 --tls-cert-file /tmp/dokforge-tls.crt --tls-key-file /tmp/dokforge-tls.key --tls-auth-clients no`),
	},
	EngineGarage: {
		image: "dxflrs/garage", tag: "v", defaultVersion: strings.TrimPrefix(DefaultStorageImage, "dxflrs/garage:v"), port: 3900,
		files: true,
		path:  func(string) string { return "/var/lib/garage" },
		plain: map[string]string{"GARAGE_DEFAULT_BUCKET": "files", "AWS_REGION": storageRegion},
		// The access key is a secret too: the two are made together.
		secrets: []string{"GARAGE_DEFAULT_ACCESS_KEY", "GARAGE_DEFAULT_SECRET_KEY", "GARAGE_RPC_SECRET"},
		hex:     []string{"GARAGE_RPC_SECRET"},
		// The names S3 libraries read by themselves.
		urlVar: "AWS_ENDPOINT_URL_S3",
		url: func(ref func(string) string, port int) string {
			return fmt.Sprintf("http://%s:%d", ref(VarPrivateHost), port)
		},
		shares: map[string]string{"AWS_ACCESS_KEY_ID": "GARAGE_DEFAULT_ACCESS_KEY", "AWS_SECRET_ACCESS_KEY": "GARAGE_DEFAULT_SECRET_KEY",
			"S3_BUCKET": "GARAGE_DEFAULT_BUCKET"},
		config: "/etc/garage.toml", configVar: "GARAGE_CONFIG", configText: garageConfig,
		// On its first start it sets itself up as the only server, and makes
		// the key and the bucket from the variables above.
		command: []string{"/garage", "server", "--single-node", "--default-bucket"},
	},
}

// DefaultStorageImage is the file storage a new service gets.
const DefaultStorageImage = "dxflrs/garage:v2.6.0"

// storageRegion is what clients sign requests for. Many assume this one when
// nobody says.
const storageRegion = "us-east-1"

// garageConfig is for one server with one copy of the data: an index that a
// power cut does not break, and files that are flushed to the disk. Only the
// S3 port listens outside the container, on IPv4 as the networks of apps are:
// on [::] it does not start on a server without IPv6. Its root_domain has it
// read the bucket from the host name too, where many S3 libraries put it.
const garageConfig = `# Written by DokForge. Its secrets come from the service's variables.
metadata_dir = "/var/lib/garage/meta"
data_dir = "/var/lib/garage/data"
db_engine = "sqlite"
metadata_fsync = true
data_fsync = true
replication_factor = 1
block_ram_buffer_max = "64MiB"

rpc_bind_addr = "127.0.0.1:3901"
rpc_public_addr = "127.0.0.1:3901"

[s3_api]
api_bind_addr = "0.0.0.0:3900"
s3_region = "` + storageRegion + `"
root_domain = ".%s"
`

const redisStart = `cd /data
if [ -f dokforge-restore.rdb ]; then
  rm -rf appendonlydir appendonly.aof
  mv dokforge-restore.rdb dump.rdb
  (until REDISCLI_AUTH="$REDIS_PASSWORD" redis-cli config set appendonly yes 2>/dev/null | grep -q OK; do sleep 1; done) &
  exec docker-entrypoint.sh redis-server --appendonly no --requirepass "$REDIS_PASSWORD"
fi
exec docker-entrypoint.sh redis-server --appendonly yes --requirepass "$REDIS_PASSWORD"`

// mongoReplicaSet is the replica set each MongoDB database is the one
// member of, so transactions and change streams work.
const mongoReplicaSet = "rs0"

// mongoStart runs MongoDB as a one-member replica set. Members of a replica
// set with users authenticate to each other with a key file, made here from
// MONGO_REPLICA_KEY. In the background, it starts the replica set once the
// root user can sign in (the image makes that user on the first start),
// with the service's private host name as the member's address: drivers
// connect to the addresses the set lists. Each try has a time limit: when one
// hangs, nothing else starts the replica set, and the database never takes a
// write.
const mongoStart = `umask 077
printf '%s' "$MONGO_REPLICA_KEY" > /tmp/dokforge-keyfile
chown mongodb:mongodb /tmp/dokforge-keyfile
chmod 400 /tmp/dokforge-keyfile
export DOKFORGE_MONGO_HOST="${DOKFORGE_PRIVATE_HOST:-$(hostname)}:27017"
(until ` + mongoLimit + `mongosh --quiet --host 127.0.0.1 --eval '
  db.getSiblingDB("admin").auth(process.env.MONGO_INITDB_ROOT_USERNAME, process.env.MONGO_INITDB_ROOT_PASSWORD);
  try { rs.status() } catch (e) {
    if (e.codeName !== "NotYetInitialized") throw e;
    rs.initiate({ _id: "rs0", members: [{ _id: 0, host: process.env.DOKFORGE_MONGO_HOST }] });
  }
  if (!db.hello().isWritablePrimary) throw new Error("not primary yet");
' >/dev/null 2>&1; do sleep 1; done) &
exec docker-entrypoint.sh mongod --replSet rs0 --keyFile /tmp/dokforge-keyfile --bind_ip_all`

// mongoLimit ends a try that hangs. A public database's command is without it:
// that one is made anew on every push to the server, so a change would restart
// databases that have long been started.
const mongoLimit = "timeout -k 5 60 "

// Engines lists the database engines, for messages.
func Engines() []string { return slices.Sorted(maps.Keys(engines)) }

// DatabaseVolume names the data volume of a database made before volumes
// were named after their database. Volumes belong to an environment, so two
// such databases in one environment shared it; they keep it, to keep their
// data, and new ones get DatabaseVolumeName.
const DatabaseVolume = "data"

// DatabaseVolumeName is the data volume of a new database named name: its
// own, since volumes are shared by name within an environment.
func DatabaseVolumeName(name string) string { return name + "-data" }

var versionRe = regexp.MustCompile(`^[0-9]+(\.[0-9]+){0,2}(-alpine)?$`)

// major is a version's major number, such as 18 of 18.1 and 18-alpine, or 0.
func major(v string) int {
	digits := strings.IndexFunc(v, func(r rune) bool { return r < '0' || r > '9' })
	if digits < 0 {
		digits = len(v)
	}
	n, _ := strconv.Atoi(v[:digits])
	return n
}

// Normalized checks a database and fills in its default version.
func (d Database) Normalized() (Database, error) {
	d.Engine = strings.ToLower(strings.TrimSpace(d.Engine))
	e, ok := engines[d.Engine]
	if !ok {
		return d, fmt.Errorf("database engine %q is not one of %s", d.Engine, strings.Join(Engines(), ", "))
	}
	d.Version = strings.TrimSpace(d.Version)
	if d.Version == "" {
		d.Version = e.defaultVersion
	}
	if !versionRe.MatchString(d.Version) || e.files && (strings.Count(d.Version, ".") != 2 || strings.HasSuffix(d.Version, "-alpine")) {
		return d, fmt.Errorf("database version %q must be a version such as %s", d.Version, e.defaultVersion)
	}
	if d.Engine == EngineMongoDB && major(d.Version) < 5 {
		// Older images lack mongosh, which sets the database up.
		return d, fmt.Errorf("MongoDB %s is older than DokForge can run as a database: use 5.0 or newer", d.Version)
	}
	d.Backup = strings.ToLower(strings.TrimSpace(d.Backup))
	if _, ok := BackupEvery[d.Backup]; !ok && d.Backup != "" {
		return d, fmt.Errorf("backup schedule %q is not hourly, daily or weekly", d.Backup)
	}
	switch {
	case d.Keep < 0 || d.Keep > maxKeep:
		return d, fmt.Errorf("keep must be between 1 and %d backups", maxKeep)
	case d.Keep == 0 && d.Backup != "":
		d.Keep = DefaultKeep
	case d.Backup == "":
		d.Keep = 0
	}
	return d, nil
}

// Copied is the database as an environment copy or preview gets it: the
// same engine and version, empty, and not backed up on a schedule.
func (d *Database) Copied() *Database {
	if d == nil {
		return nil
	}
	return &Database{Engine: d.Engine, Version: d.Version}
}

// IsDatabaseSecret reports whether key is one of the passwords DokForge made
// for the database.
func (d *Database) IsDatabaseSecret(key string) bool {
	return d != nil && slices.Contains(engines[d.Engine].secrets, key)
}

// Image is the image the database runs.
func (d Database) Image() string {
	e := engines[d.Engine]
	return e.image + ":" + e.tag + d.Version
}

// KeepsFiles reports whether it is file storage rather than a database.
func (d *Database) KeepsFiles() bool { return d != nil && engines[d.Engine].files }

// Subdomains are the names before a service's private host that lead to it
// too: the bucket of file storage, given its variables.
func (d *Database) Subdomains(env map[string]string) []string {
	if bucket := env["GARAGE_DEFAULT_BUCKET"]; d.KeepsFiles() && hostLabelRe.MatchString(bucket) {
		return []string{bucket}
	}
	return nil
}

// Noun is what it is, in a sentence.
func (d Database) Noun() string {
	if engines[d.Engine].files {
		return "file storage"
	}
	return d.Engine + " database"
}

// Command is the database container's command, if it has its own.
func (d Database) Command() []string { return slices.Clone(engines[d.Engine].command) }

// Port is the port the database listens on.
func (d Database) Port() int { return engines[d.Engine].port }

// URLVar is the variable other services refer to, to connect.
func (d Database) URLVar() string { return engines[d.Engine].urlVar }

// ConnectVars are all the variables other services refer to, to connect.
func (d Database) ConnectVars() []string {
	e := engines[d.Engine]
	out := append([]string{e.urlVar}, slices.Sorted(maps.Keys(e.shares))...)
	if e.files {
		out = append(out, "AWS_REGION")
	}
	return out
}

// Major is the database's major version, such as 17.
func (d Database) Major() int { return major(d.Version) }

// DataPath is where the database keeps its data in its container.
func (d Database) DataPath() string { return engines[d.Engine].path(d.Version) }

// Secrets names the passwords DokForge generates for the database.
func (d Database) Secrets() []string { return slices.Clone(engines[d.Engine].secrets) }

// DefaultEnv is the variables a database named name is given when it is
// made without them, its URL among them.
func (d Database) DefaultEnv(name string) map[string]string {
	spec, err := databaseSpec(d, workload.Spec{Name: name}, DatabaseVolumeName(name))
	if err != nil {
		return map[string]string{}
	}
	return spec.Env
}

// databaseSpec makes the spec a database service runs from what was given:
// the engine's image, its data volume, a health check and its variables.
// Variables already given are kept, so they can be changed.
// Its data volume is named volume.
func databaseSpec(d Database, spec workload.Spec, volume string) (workload.Spec, error) {
	e := engines[d.Engine]
	if spec.Image != "" && spec.Image != d.Image() {
		return spec, fmt.Errorf("a %s database runs %s; change its version instead of its image", d.Engine, d.Image())
	}
	spec.Image = d.Image()
	if e.command != nil {
		spec.Command = slices.Clone(e.command)
	}
	path := e.path(d.Version)
	spec.Volumes = slices.DeleteFunc(slices.Clone(spec.Volumes), func(v workload.Volume) bool {
		return v.Name == DatabaseVolume || v.Name == volume || v.Name == DatabaseVolumeName(spec.Name) || v.Path == path
	})
	spec.Volumes = append(spec.Volumes, workload.Volume{Name: volume, Path: path})
	if spec.Health == nil {
		spec.Health = &workload.HealthCheck{Port: e.port}
	}
	env := maps.Clone(spec.Env)
	if env == nil {
		env = map[string]string{}
	}
	for k, v := range e.plain {
		if _, ok := env[k]; !ok {
			env[k] = v
		}
	}
	ref := func(key string) string { return "${{" + spec.Name + "." + key + "}}" }
	if _, ok := env[e.urlVar]; !ok {
		env[e.urlVar] = e.url(ref, e.port)
	}
	for k, own := range e.shares {
		if _, ok := env[k]; !ok {
			env[k] = ref(own)
		}
	}
	if e.config != "" {
		if _, ok := env[e.configVar]; !ok {
			env[e.configVar] = fmt.Sprintf(e.configText, ref(VarPrivateHost))
		}
		spec.Files = []workload.File{{Path: e.config, Variable: e.configVar}}
	}
	for _, k := range e.secrets {
		delete(env, k) // passwords are secrets
	}
	spec.Env = env
	return spec, nil
}

// databaseSecrets generates a database's passwords.
func databaseSecrets(d Database) map[string]string {
	out := map[string]string{}
	e := engines[d.Engine]
	for _, k := range e.secrets {
		out[k] = password()
		if slices.Contains(e.hex, k) {
			var b [32]byte
			_, _ = rand.Read(b[:])
			out[k] = hex.EncodeToString(b[:])
		}
	}
	return out
}

// keepDatabaseSecrets returns the passwords of a database that already has
// them, so a copy made again keeps the credentials its data was made with,
// and generates any that are missing.
func keepDatabaseSecrets(d Database, have map[string]string) map[string]string {
	out := databaseSecrets(d)
	for k := range out {
		if v, ok := have[k]; ok && v != "" {
			out[k] = v
		}
	}
	return out
}

// NewPassword is what DokForge gives databases.
func NewPassword() string { return password() }

// password is 32 random letters and digits: safe in a URL without escaping.
func password() string {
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

func databaseEqual(a, b *Database) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

// checkDatabaseChange refuses changes a database's data would not survive.
func checkDatabaseChange(old, d *Database) error {
	switch {
	case old == nil || d == nil:
		return nil
	case old.Engine != d.Engine:
		return fmt.Errorf("a %s cannot become a %s; make a new service", old.Noun(), d.Noun())
	case old.Engine == EnginePostgres && major(old.Version) != major(d.Version):
		return errors.New("another major version of Postgres cannot read this data: move the database with New version on its Database tab, or with dok db upgrade")
	case old.Engine == EnginePostgres && strings.HasSuffix(old.Version, "-alpine") != strings.HasSuffix(d.Version, "-alpine"):
		return errors.New("Alpine's Postgres sorts text in another order, which breaks the indexes of a database made without it, and the other way round: move the database with New version on its Database tab, or with dok db upgrade")
	case old.Engine == EngineGarage && major(old.Version) != major(d.Version):
		return errors.New("a major version of the file storage changes how it keeps its data; make a new one and copy the files")
	case old.Engine == EngineMongoDB && major(d.Version) < major(old.Version):
		return errors.New("MongoDB cannot go back to an older major version; make a new database and restore a backup into it")
	case old.Engine == EngineMongoDB && major(d.Version) > major(old.Version)+1:
		return fmt.Errorf("MongoDB upgrades one major version at a time: go to %d first", major(old.Version)+1)
	}
	return nil
}
