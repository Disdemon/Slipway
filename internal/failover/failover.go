// Package failover makes the containers of a Postgres database that survives
// the loss of a server: two copies run by Patroni, three etcd keepers that
// hold the vote on which copy is the main one, and an HAProxy on every server
// of the environment that leads to it. See
// docs/adr/0109-database-failover.md.
package failover

import (
	_ "embed" // the scripts
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/Disdemon/DokForge/internal/workload"
)

const (
	// Keepers is how many keepers a cluster has: it goes on without one.
	Keepers = 3
	// ProxyImage is the official HAProxy image.
	ProxyImage = "haproxy:3.2-alpine"
	// StatusPort is where Patroni says how its copy does.
	StatusPort = 8008
	// Role is the database role a copy follows the main one as.
	Role = "dokforge_copies"

	imageRepository = "dokforge/postgres-failover"
	// recipeVersion is raised when recipe.sh changes what is in the image.
	recipeVersion = 1

	postgresPort   = 5432
	keeperPort     = 2379
	keeperPeerPort = 2380
	keeperData     = "/var/lib/dokforge-keeper"
	proxyConfig    = "/usr/local/etc/haproxy/haproxy.cfg"
	// startTimeout is how long, in seconds, a container of these has to
	// start: a copy waits for the keepers, and they for each other.
	startTimeout = 300
)

var (
	//go:embed recipe.sh
	recipe string
	//go:embed copy.sh
	copyScript string
	//go:embed keeper.sh
	keeperScript string
	//go:embed off.sh
	offScript string

	imageRe    = regexp.MustCompile(`^` + imageRepository + `:([0-9]+(?:\.[0-9]+){0,2}-[a-z]+)-r([0-9]+)$`)
	codenameRe = regexp.MustCompile(`^[a-z]{3,20}$`)
)

// Image is the image of the copies and keepers of a Postgres version on a
// Debian release, by its code name. No registry has it: each server makes it
// from the official image, with Recipe.
//
// The release is in the name because the two copies must sort text the same
// way, which Debian's C library decides: the plain tag moves on to the next
// release, and a server that pulls it later than the other would get another.
func Image(version, codename string) string {
	return fmt.Sprintf("%s:%s-%s-r%d", imageRepository, version, codename, recipeVersion)
}

// ValidCodename reports whether s can be a Debian release's code name.
func ValidCodename(s string) bool { return codenameRe.MatchString(s) }

// BaseImage is the official image that image, one of Image's, is made from,
// and whether it is one.
func BaseImage(image string) (string, bool) {
	m := imageRe.FindStringSubmatch(image)
	if m == nil {
		return "", false
	}
	return "postgres:" + m[1], true
}

// Recipe is the shell script that, run as root in a container of the base
// image, makes it into the image.
func Recipe() string { return recipe }

// Cluster is one database and what makes it survive.
type Cluster struct {
	// Workload is the name of the database's own workload, which its copies
	// keep, and Service and Domain what it is reached as: <service>.<domain>.
	Workload, Service, Domain string
	// Image is the copies', and KeeperImage the keepers': they stay on the
	// one they were made with, so that they never all start again at once.
	Image, KeeperImage string
	// Copies are the numbers of the copies the proxies know.
	Copies []int
	// ReplicationPassword is Role's, and StatusPassword lets DokForge give
	// Patroni orders.
	ReplicationPassword, StatusPassword string
}

// CopyName is what the nth copy is called: its host name in the environment,
// and Patroni's name for it.
func (c Cluster) CopyName(n int) string { return CopyName(c.Service, n) }

// CopyName is Cluster.CopyName for a service.
func CopyName(service string, n int) string { return fmt.Sprintf("%s-copy-%d", service, n) }

// KeeperName is the host name of a service's nth keeper.
func KeeperName(service string, n int) string { return fmt.Sprintf("%s-keeper-%d", service, n) }

// WaitingProxyName is the host name of a proxy that does not lead to the
// database yet.
func WaitingProxyName(service string) string { return service + "-proxy" }

// KeeperWorkload and ProxyWorkload are the names of the keeper's and the
// proxy's workload beside the database workload's own. A server runs at most
// one of each.
func KeeperWorkload(workload string) string { return workload + "-keeper" }

// ProxyWorkload is the proxy's; see KeeperWorkload.
func ProxyWorkload(workload string) string { return workload + "-proxy" }

func (c Cluster) host(name string) string { return name + "." + c.Domain }

// scope is where the cluster's keys are in etcd.
func (c Cluster) scope() string { return "/dokforge/" + c.Workload }

func (c Cluster) keeperURLs(port int, scheme string) []string {
	out := make([]string, 0, Keepers)
	for n := 1; n <= Keepers; n++ {
		out = append(out, fmt.Sprintf("%s%s:%d", scheme, c.host(KeeperName(c.Service, n)), port))
	}
	return out
}

// Copy is the database's workload as its nth copy, given the workload it has
// without a second one. A copy's spec does not say whether it is the main
// one, so changing places restarts nothing.
func (c Cluster) Copy(w workload.Spec, n int) (workload.Spec, error) {
	params, err := Parameters(w.Command)
	if err != nil {
		return w, err
	}
	params["unix_socket_directories"] = "/var/run/postgresql"
	name := c.CopyName(n)
	follow := map[string]any{"username": Role, "password": c.ReplicationPassword}
	dataDir := DataDir(w)
	patroni := map[string]any{
		"namespace": "/dokforge/",
		"scope":     c.Workload,
		"name":      name,
		"restapi": map[string]any{
			"listen":          fmt.Sprintf("0.0.0.0:%d", StatusPort),
			"connect_address": fmt.Sprintf("%s:%d", c.host(name), StatusPort),
			"authentication":  map[string]any{"username": "dokforge", "password": c.StatusPassword},
		},
		"etcd3": map[string]any{"hosts": c.keeperURLs(keeperPort, "")},
		// There is no "bootstrap" section, and must never be one: with it,
		// Patroni makes a new, empty database when it finds none.
		"postgresql": map[string]any{
			"listen":               fmt.Sprintf("*:%d", postgresPort),
			"connect_address":      fmt.Sprintf("%s:%d", c.host(name), postgresPort),
			"data_dir":             dataDir,
			"pgpass":               "/run/dokforge/pgpass",
			"use_unix_socket":      true,
			"use_unix_socket_repl": true,
			"authentication": map[string]any{
				"superuser":   map[string]any{"username": superuser(w)},
				"replication": follow,
				"rewind":      follow,
			},
			"parameters":             params,
			"create_replica_methods": []string{"basebackup"},
			"basebackup":             []any{map[string]any{"checkpoint": "fast"}},
			// A copy that went its own way before its server was lost is made
			// again from the main one.
			"remove_data_directory_on_rewind_failure":     true,
			"remove_data_directory_on_diverged_timelines": true,
		},
	}
	conf, err := json.Marshal(patroni)
	if err != nil {
		return w, err
	}
	shared, err := json.Marshal(map[string]any{
		"ttl": 30, "loop_wait": 10, "retry_timeout": 10,
		// What an app was told is saved is on both servers. When the second
		// is gone the main one goes on alone.
		"synchronous_mode": true,
		// Without the keepers, the main copy goes on as long as it can reach
		// the other one.
		"failsafe_mode": true,
		"postgresql":    map[string]any{"use_pg_rewind": true, "use_slots": true},
	})
	if err != nil {
		return w, err
	}
	w.Env = maps.Clone(w.Env)
	if w.Env == nil {
		w.Env = map[string]string{}
	}
	w.Env["PGDATA"] = dataDir
	w.Env["DOKFORGE_PATRONI"] = string(conf)
	w.Env["DOKFORGE_SHARED"] = string(shared)
	w.Env["DOKFORGE_SCOPE"] = c.scope()
	w.Env["DOKFORGE_KEEPERS"] = strings.Join(c.keeperURLs(keeperPort, "http://"), ",")
	w.Image, w.Digest = c.Image, ""
	w.Entrypoint, w.Command = []string{"bash", "-c", copyScript}, nil
	// That Patroni runs, not that Postgres answers: making the second copy
	// can take hours.
	w.Health = &workload.HealthCheck{Path: "/liveness", Port: StatusPort, TimeoutSeconds: startTimeout, NoRestart: true}
	return w, nil
}

// Keeper is the nth keeper. gen counts how often keepers were made for this
// database, so that one never starts on what an older one left; join is set
// for one that takes the place of a lost one.
func (c Cluster) Keeper(n, gen int, join bool) workload.Spec {
	peers := c.keeperURLs(keeperPeerPort, "http://")
	var members, others []string
	for i, u := range peers {
		members = append(members, KeeperName(c.Service, i+1)+"="+u)
		if i+1 != n {
			others = append(others, c.keeperURLs(keeperPort, "http://")[i])
		}
	}
	env := map[string]string{
		"KEEPER_NAME":    KeeperName(c.Service, n),
		"KEEPER_DATA":    keeperData,
		"KEEPER_PEER":    peers[n-1],
		"KEEPER_CLIENT":  c.keeperURLs(keeperPort, "http://")[n-1],
		"KEEPER_MEMBERS": strings.Join(members, ","),
		"KEEPER_OTHERS":  strings.Join(others, ","),
		"KEEPER_TOKEN":   c.Workload,
	}
	if join {
		env["KEEPER_JOIN"] = "1"
	}
	return workload.Spec{
		Name: KeeperWorkload(c.Workload), Image: c.KeeperImage,
		Entrypoint: []string{"bash", "-c", keeperScript}, Env: env,
		Volumes: []workload.Volume{{Name: fmt.Sprintf("%s-g%d", KeeperWorkload(c.Workload), gen), Path: keeperData}},
		Health:  &workload.HealthCheck{Port: keeperPeerPort, TimeoutSeconds: startTimeout},
	}
}

// Proxy is the proxy every server of the environment runs: connections to
// the database's name go to it, and on to the copy that says it is the main
// one. When that changes it ends the open ones, so that apps connect again
// instead of waiting for a server that is gone.
//
// waiting is set for one that does not have the database's name yet. It says
// so in its spec, as a container gets its names when it is made.
func (c Cluster) Proxy(waiting bool) workload.Spec {
	var b strings.Builder
	b.WriteString(`global
  maxconn 4000

defaults
  mode tcp
  timeout connect 4s
  timeout check 4s
  # A pool may keep a connection open without a word for as long as it wants.
  timeout client 24d
  timeout server 24d
  option clitcpka
  option srvtcpka

resolvers docker
  nameserver docker 127.0.0.11:53
  resolve_retries 2
  timeout resolve 1s
  timeout retry 1s
  hold valid 2s

listen postgres
  bind :5432
  option httpchk
  http-check send meth GET uri /primary
  http-check expect status 200
  default-server inter 2s fastinter 1s fall 3 rise 1 on-marked-down shutdown-sessions check port 8008 resolvers docker resolve-prefer ipv4 init-addr none
`)
	for _, n := range c.Copies {
		fmt.Fprintf(&b, "  server %s %s:%d\n", c.CopyName(n), c.host(c.CopyName(n)), postgresPort)
	}
	const variable = "HAPROXY_CONFIG"
	env := map[string]string{variable: b.String()}
	if waiting {
		env["DOKFORGE_WAITING"] = "1"
	}
	return workload.Spec{
		Name: ProxyWorkload(c.Workload), Image: ProxyImage,
		Env:    env,
		Files:  []workload.File{{Path: proxyConfig, Variable: variable}},
		Health: &workload.HealthCheck{Port: postgresPort, TimeoutSeconds: startTimeout},
	}
}

// Off is the workload of a database that had a second copy and has none any
// more: before the official image starts Postgres, it puts back the settings
// Patroni had replaced.
func Off(w workload.Spec) workload.Spec {
	if len(w.Command) == 0 {
		w.Command = []string{"postgres"}
	}
	w.Entrypoint = []string{"bash", "-c", offScript, "dokforge"}
	return w
}

// DataDir is where a Postgres workload keeps its data: its data volume, or
// from 18 on a directory per major version in it.
func DataDir(w workload.Spec) string {
	if d := w.Env["PGDATA"]; d != "" {
		return path.Clean(d)
	}
	const old = "/var/lib/postgresql/data"
	if slices.ContainsFunc(w.Volumes, func(v workload.Volume) bool { return v.Path == old }) {
		return old
	}
	major, _, _ := strings.Cut(imageVersion(w.Image), ".")
	return "/var/lib/postgresql/" + major + "/docker"
}

// imageVersion is the version in an image's tag, such as 18.1.
func imageVersion(image string) string {
	_, tag, _ := strings.Cut(image, ":")
	version, _, _ := strings.Cut(tag, "-")
	return version
}

func superuser(w workload.Spec) string {
	if u := w.Env["POSTGRES_USER"]; u != "" {
		return u
	}
	return "postgres"
}

// ErrCommand is a database started by a command Parameters cannot read.
var ErrCommand = errors.New("it is started with a command of its own; only settings, as in postgres -c work_mem=64MB, can be carried over")

// Parameters reads the settings in the command a database runs with, such
// as postgres -c work_mem=64MB: Patroni starts Postgres itself, and wants
// them apart.
func Parameters(command []string) (map[string]string, error) {
	out := map[string]string{}
	args := command
	if len(args) > 0 && args[0] == "postgres" {
		args = args[1:]
	}
	for len(args) > 0 {
		var setting string
		switch a := args[0]; {
		case a == "-c" && len(args) > 1:
			setting, args = args[1], args[2:]
		case strings.HasPrefix(a, "--"):
			setting, args = a[2:], args[1:]
		case strings.HasPrefix(a, "-c"):
			setting, args = a[2:], args[1:]
		default:
			return nil, ErrCommand
		}
		k, v, ok := strings.Cut(setting, "=")
		if !ok || k == "" {
			return nil, ErrCommand
		}
		out[strings.ReplaceAll(k, "-", "_")] = v
	}
	return out, nil
}

// PrepareSQL makes the role the second copy follows the main one as, with
// just what it needs: to copy the data, and to find where it went another
// way after its server was lost. Run it in the postgres database; it can be
// run again.
func PrepareSQL(password string) string {
	return fmt.Sprintf(`SET password_encryption = 'scram-sha-256';
SET log_statement = 'none';
SET log_min_duration_statement = -1;
DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname = '%[1]s') THEN CREATE ROLE %[1]s; END IF; END $$;
ALTER ROLE %[1]s WITH LOGIN REPLICATION PASSWORD '%[2]s';
GRANT EXECUTE ON FUNCTION pg_catalog.pg_ls_dir(text, boolean, boolean) TO %[1]s;
GRANT EXECUTE ON FUNCTION pg_catalog.pg_stat_file(text, boolean) TO %[1]s;
GRANT EXECUTE ON FUNCTION pg_catalog.pg_read_binary_file(text) TO %[1]s;
GRANT EXECUTE ON FUNCTION pg_catalog.pg_read_binary_file(text, bigint, bigint, boolean) TO %[1]s;
`, Role, password)
}

// Look is an order for a database that may get a second copy: it prints the
// Debian release it runs on, and how many tablespaces it has of its own.
var Look = []string{"bash", "-c", `. /etc/os-release; echo "$VERSION_CODENAME"
exec psql -X -U "${POSTGRES_USER:-postgres}" -d postgres -Atc "SELECT count(*) FROM pg_catalog.pg_tablespace WHERE spcname NOT IN ('pg_default', 'pg_global')"`}

// Prepare is an order that reads PrepareSQL.
var Prepare = []string{"bash", "-c", `exec psql -X -q -v ON_ERROR_STOP=1 -U "${POSTGRES_USER:-postgres}" -d postgres 2>&1`}

// Orders given in a container: KeepersReady ends well once the keepers agree
// with each other, Switch makes another copy the main one, and Again makes a
// copy from the main one again.
var KeepersReady = []string{"bash", "-c", `etcdctl --endpoints="$KEEPER_CLIENT,$KEEPER_OTHERS" --dial-timeout=3s --command-timeout=5s endpoint health 2>&1`}

const ctl = "exec gosu postgres patronictl -c /run/dokforge/patroni.json "

// Switch is an order; see KeepersReady.
func Switch(from, to string) []string {
	return []string{"bash", "-c", ctl + `switchover --leader "$0" --candidate "$1" --force 2>&1`, from, to}
}

// Pause is an order: no copy takes over by itself any more. For when the
// main one is to go on alone, and the other cannot be told to stop.
var Pause = []string{"bash", "-c", ctl + `pause --wait 2>&1`}

// Again is an order; see KeepersReady.
func Again(scope, name string) []string {
	return []string{"bash", "-c", ctl + `reinit "$0" "$1" --force 2>&1`, scope, name}
}
