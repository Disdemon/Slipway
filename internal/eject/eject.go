// Package eject writes what runs an environment's services on a plain
// Docker host, without DokForge: a Compose file, a Caddyfile for their
// domains, a .env for their secrets, and scripts that back up and restore
// their databases. See docs/adr/0020-dokforge-toml.md.
package eject

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
	"golang.org/x/crypto/bcrypt"

	"github.com/Disdemon/DokForge/internal/backup"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Input is what is ejected.
type Input struct {
	Project, Environment string
	// Services are the environment's, with their secrets' values when
	// WithSecrets is set.
	Services []state.Service
	// Shared has the environment's shared variables, as a service would.
	Shared state.Service
	// WithSecrets writes the secrets' values into .env; without it, their
	// names are there with empty values, for the owner to fill in.
	WithSecrets bool
}

// Output is the files, by path, and notes on what needs doing by hand.
type Output struct {
	Files map[string]string `json:"files"`
	Notes []string          `json:"notes"`
}

type composeFile struct {
	Name     string                       `yaml:"name"`
	Services map[string]*composeService   `yaml:"services"`
	Volumes  map[string]map[string]string `yaml:"volumes,omitempty"`
	Secrets  map[string]composeSecret     `yaml:"secrets,omitempty"`
	Configs  map[string]composeConfig     `yaml:"configs,omitempty"`
}

// composeConfig is a file whose content is in the Compose file.
type composeConfig struct {
	Content string `yaml:"content"`
}

// composeSecret is a secret Compose takes from a variable.
type composeSecret struct {
	Environment string `yaml:"environment"`
}

type composeService struct {
	Image       string                     `yaml:"image,omitempty"`
	Build       *composeBuild              `yaml:"build,omitempty"`
	Entrypoint  []string                   `yaml:"entrypoint,omitempty"`
	Command     []string                   `yaml:"command,omitempty"`
	User        string                     `yaml:"user,omitempty"`
	WorkingDir  string                     `yaml:"working_dir,omitempty"`
	Hostname    string                     `yaml:"hostname,omitempty"`
	ExtraHosts  map[string]string          `yaml:"extra_hosts,omitempty"`
	Ulimits     map[string]workload.Limit  `yaml:"ulimits,omitempty"`
	SecurityOpt []string                   `yaml:"security_opt,omitempty"`
	CapDrop     []string                   `yaml:"cap_drop,omitempty"`
	CapAdd      []string                   `yaml:"cap_add,omitempty"`
	Restart     string                     `yaml:"restart"`
	DependsOn   map[string]composeDepends  `yaml:"depends_on,omitempty"`
	Environment map[string]string          `yaml:"environment,omitempty"`
	Ports       []string                   `yaml:"ports,omitempty"`
	Volumes     []string                   `yaml:"volumes,omitempty"`
	Configs     []composeSecretRef         `yaml:"configs,omitempty"`
	MemLimit    int64                      `yaml:"mem_limit,omitempty"`
	CPUs        float64                    `yaml:"cpus,omitempty"`
	Deploy      *composeDeploy             `yaml:"deploy,omitempty"`
	Networks    map[string]*composeNetwork `yaml:"networks,omitempty"`
}

// composeDepends is what must be true of a service before one that needs it
// starts.
type composeDepends struct {
	Condition string `yaml:"condition"`
}

type composeDeploy struct {
	Resources struct {
		Reservations struct {
			Memory string `yaml:"memory,omitempty"`
			CPUs   string `yaml:"cpus,omitempty"`
		} `yaml:"reservations"`
	} `yaml:"resources"`
}

type composeBuild struct {
	Context    string             `yaml:"context"`
	Dockerfile string             `yaml:"dockerfile,omitempty"`
	Args       map[string]string  `yaml:"args,omitempty"`
	Secrets    []composeSecretRef `yaml:"secrets,omitempty"`
}

type composeSecretRef struct {
	Source string `yaml:"source"`
	Target string `yaml:"target"`
}

type composeNetwork struct {
	Aliases []string `yaml:"aliases,omitempty"`
}

// Eject writes the files.
func Eject(in Input) (Output, error) {
	e := &ejector{in: in, byName: map[string]state.Service{}, secrets: map[string]string{}}
	for _, s := range in.Services {
		e.byName[s.Name] = s
	}
	cf := composeFile{Name: composeName(in.Project, in.Environment), Services: map[string]*composeService{}}
	comments := map[string]string{}
	names := slices.Sorted(maps.Keys(e.byName))
	for _, name := range names {
		svc, comment := e.service(e.byName[name])
		cf.Services[name] = svc
		if comment != "" {
			comments[name] = comment
		}
		for _, v := range e.byName[name].Spec.Volumes {
			if cf.Volumes == nil {
				cf.Volumes = map[string]map[string]string{}
			}
			cf.Volumes[e.volumeName(name, v.Name)] = map[string]string{}
		}
	}
	cf.Configs = e.configs
	files := map[string]string{}
	if caddyfile := e.caddyfile(names); caddyfile != "" {
		edge := "caddy"
		if _, taken := e.byName[edge]; taken {
			edge = "dokforge-caddy"
		}
		cf.Services[edge] = &composeService{
			Image:   "caddy:2",
			Restart: "unless-stopped",
			// Other ports when something else has 80 and 443.
			Ports:   []string{"${HTTP_PORT:-80}:80", "${HTTPS_PORT:-443}:443", "${HTTPS_PORT:-443}:443/udp"},
			Volumes: []string{"./Caddyfile:/etc/caddy/Caddyfile:ro", "caddy-data:/data", "caddy-config:/config"},
		}
		cf.Services[edge].Environment = e.passwordEnv()
		comments[edge] = "Serves the domains over HTTPS, as DokForge's edge did: see Caddyfile."
		if cf.Volumes == nil {
			cf.Volumes = map[string]map[string]string{}
		}
		cf.Volumes["caddy-data"], cf.Volumes["caddy-config"] = map[string]string{}, map[string]string{}
		files["Caddyfile"] = caddyfile
	}

	for name, variable := range e.secretEnv {
		if cf.Secrets == nil {
			cf.Secrets = map[string]composeSecret{}
		}
		cf.Secrets[name] = composeSecret{Environment: variable}
	}

	var node yaml.Node
	if err := node.Encode(cf); err != nil {
		return Output{}, err
	}
	commentServices(&node, comments)
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "# The %s environment of %s, ejected from DokForge. Start it with: docker compose up -d\n", envName(in.Environment), in.Project)
	buf.WriteString("# Secrets come from .env; see README.md.\n")
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&node); err != nil {
		return Output{}, err
	}
	files["docker-compose.yml"] = buf.String()
	files[".env"] = e.envFile()
	if script := e.backupScript(names); script != "" {
		files["backup/backup.sh"] = script
		files["backup/restore.sh"] = e.restoreScript(names)
	}
	files["README.md"] = e.readme(names)
	slices.Sort(e.notes)
	return Output{Files: files, Notes: slices.Compact(e.notes)}, nil
}

type ejector struct {
	in      Input
	byName  map[string]state.Service
	secrets map[string]string // .env name -> value
	// passwords are the variables basic auth hashes come from.
	passwords []string
	// secretEnv are the build secrets, by the variable each comes from.
	secretEnv map[string]string
	// configs are the services' config files.
	configs map[string]composeConfig
	notes   []string
}

func (e *ejector) note(format string, args ...any) {
	e.notes = append(e.notes, fmt.Sprintf(format, args...))
}

// service is one Compose service, and a comment on what to do by hand.
func (e *ejector) service(s state.Service) (*composeService, string) {
	out := &composeService{Restart: "unless-stopped", MemLimit: s.Spec.MemoryBytes,
		CPUs: float64(s.Spec.CPUMillis) / 1000}
	if s.Spec.MemoryReserved > 0 || s.Spec.CPUReserved > 0 {
		out.Deploy = &composeDeploy{}
		r := &out.Deploy.Resources.Reservations
		if s.Spec.MemoryReserved > 0 {
			r.Memory = strconv.FormatInt(s.Spec.MemoryReserved, 10)
		}
		if s.Spec.CPUReserved > 0 {
			r.CPUs = strconv.FormatFloat(float64(s.Spec.CPUReserved)/1000, 'f', -1, 64)
		}
	}
	if o := s.Spec.Once; o != nil {
		out.Restart = "no"
		if o.Retries > 0 {
			out.Restart = fmt.Sprintf("on-failure:%d", o.Retries)
		}
	}
	for _, name := range s.Spec.WaitFor {
		other, ok := e.byName[name]
		if !ok {
			continue
		}
		if out.DependsOn == nil {
			out.DependsOn = map[string]composeDepends{}
		}
		out.DependsOn[name] = composeDepends{Condition: "service_started"}
		if other.Spec.Once != nil {
			out.DependsOn[name] = composeDepends{Condition: "service_completed_successfully"}
		}
	}
	var comment string
	switch {
	case s.Git != nil && s.Git.Uploaded():
		out.Build = &composeBuild{Context: "./" + s.Name, Dockerfile: dockerfile(s.Git.Dockerfile)}
		comment = fmt.Sprintf("Built from source uploaded with dok up: put it in ./%s.", s.Name)
		e.note("%s: put the source dok up uploaded in ./%s", s.Name, s.Name)
	case s.Git != nil:
		ref := s.Git.Branch
		if state.ValidCommit(s.Build.Commit) {
			ref = s.Build.Commit
		}
		context := s.Git.Repository + "#" + ref
		if s.Git.Context != "" {
			context += ":" + s.Git.Context
		}
		out.Build = &composeBuild{Context: context, Dockerfile: dockerfile(s.Git.Dockerfile)}
		comment = "Built from " + s.Git.Repository + " at the commit DokForge last built."
		if s.GitTokenSet {
			e.note("%s: %s is private, so docker compose needs git credentials to build it", s.Name, s.Git.Repository)
		}
	default:
		out.Image = s.Spec.Image
	}
	if s.Git != nil && s.Git.Builder != state.BuilderDockerfile {
		why := "was built with Railpack"
		if s.Git.Builder == "" {
			why = "was built with Railpack if it has no Dockerfile"
		}
		comment += " It " + why + ", which Compose cannot do: add a Dockerfile, or build the image with railpack and use image."
		e.note("%s %s: Compose needs a Dockerfile to build it", s.Name, why)
	}
	for _, c := range s.Spec.Command {
		out.Command = append(out.Command, escapeDollars(c))
	}
	for _, c := range s.Spec.Entrypoint {
		out.Entrypoint = append(out.Entrypoint, escapeDollars(c))
	}
	out.User = s.Spec.User
	if c := s.Spec.Container; c != nil {
		out.WorkingDir, out.Hostname, out.ExtraHosts, out.Ulimits = escapeDollars(c.WorkDir), c.Hostname, c.Hosts, c.Limits
		out.CapDrop, out.CapAdd = c.DropCapabilities, c.KeepCapabilities
		if c.NoNewPrivileges {
			out.SecurityOpt = []string{"no-new-privileges:true"}
		}
	}
	out.Environment = e.environment(s)
	if out.Build != nil {
		e.buildVars(s, out.Build)
	}
	for _, p := range s.Spec.Ports {
		v := fmt.Sprintf("%d:%d", p.HostPort, p.ContainerPort)
		if p.HostIP != "" {
			ip := p.HostIP
			if strings.Contains(ip, ":") {
				ip = "[" + ip + "]"
			}
			v = ip + ":" + v
		}
		if p.Protocol != "" && p.Protocol != "tcp" {
			v += "/" + p.Protocol
		}
		out.Ports = append(out.Ports, v)
	}
	for _, v := range s.Spec.Volumes {
		m := e.volumeName(s.Name, v.Name) + ":" + v.Path
		if v.ReadOnly {
			m += ":ro"
		}
		out.Volumes = append(out.Volumes, m)
	}
	for i, f := range s.Spec.Files {
		if e.configs == nil {
			e.configs = map[string]composeConfig{}
		}
		name := fmt.Sprintf("%s-file-%d", s.Name, i+1)
		e.configs[name] = composeConfig{Content: out.Environment[f.Variable]}
		out.Configs = append(out.Configs, composeSecretRef{Source: name, Target: f.Path})
		e.note("%s: its file %s needs Docker Compose 2.23.1 or newer", s.Name, f.Path)
	}
	for _, f := range s.Spec.Files {
		delete(out.Environment, f.Variable)
	}
	// The names DokForge gave it still reach it.
	out.Networks = map[string]*composeNetwork{"default": {Aliases: []string{s.PrivateHost(), s.WorkloadName()}}}
	for _, sub := range s.Database.Subdomains(s.Spec.Env) {
		out.Networks["default"].Aliases = append(out.Networks["default"].Aliases, sub+"."+s.Name)
	}
	if s.Database.KeepsFiles() {
		e.note("%s: its files are in the volume %s, which backup.sh does not copy; copy them with an S3 client, or restore a DokForge backup with restic", s.Name, e.volumeName(s.Name, s.Spec.Volumes[0].Name))
	}
	if p := s.Spec.PreDeploy; p != nil {
		e.note("%s: its pre-deploy command (%s) is not ejected; run it yourself before starting a new version", s.Name, p.Command)
	}
	if s.Spec.Health != nil && s.Spec.Health.Path != "" {
		e.note("%s: its health check (GET %s) is not ejected; deploys are no longer health-gated", s.Name, s.Spec.Health.Path)
	}
	return out, strings.TrimSpace(comment)
}

func dockerfile(name string) string {
	if name == "Dockerfile" {
		return ""
	}
	return name
}

// environment is a service's variables, references resolved: to a value,
// or to a secret in .env.
func (e *ejector) environment(s state.Service) map[string]string {
	env := map[string]string{}
	for k, v := range e.builtins(s) {
		env[k] = escapeDollars(v)
	}
	for k, v := range s.Spec.Env {
		if s.BuildVars[k] != state.ScopeBuildOnly {
			env[k] = e.resolve(s.Name, v, map[string]bool{})
		}
	}
	for _, k := range s.SecretKeys {
		if s.BuildVars[k] != state.ScopeBuildOnly {
			env[k] = e.secretRef(s, k)
		}
	}
	if s.Database != nil {
		for _, k := range s.Database.Secrets() {
			env[k] = e.secretRef(s, k)
		}
	}
	if len(env) == 0 {
		return nil
	}
	return env
}

// buildVars gives a build its variables: plain ones as arguments, secrets
// as build secrets from .env.
func (e *ejector) buildVars(s state.Service, build *composeBuild) {
	for _, k := range slices.Sorted(maps.Keys(s.BuildVars)) {
		switch {
		case isSecret(s, k):
			name := strings.TrimSuffix(strings.TrimPrefix(e.secretRef(s, k), "${"), "}")
			if e.secretEnv == nil {
				e.secretEnv = map[string]string{}
			}
			e.secretEnv[name] = name
			build.Secrets = append(build.Secrets, composeSecretRef{Source: name, Target: k})
		case hasVar(s.Spec.Env, k):
			if build.Args == nil {
				build.Args = map[string]string{}
			}
			build.Args[k] = e.resolve(s.Name, s.Spec.Env[k], map[string]bool{})
			if interpolationRe.MatchString(build.Args[k]) {
				e.note("%s: the build argument %s holds a secret, which the image's history keeps; DokForge mounted it as a secret instead", s.Name, k)
			}
		}
	}
}

func (e *ejector) builtins(s state.Service) map[string]string {
	vars := map[string]string{
		state.VarProject:     e.in.Project,
		state.VarEnvironment: envName(e.in.Environment),
		state.VarService:     s.Name,
		state.VarPrivateHost: s.Name,
	}
	if len(s.Domains) > 0 {
		vars[state.VarPublicURL] = "https://" + s.Domains[0].Host
	}
	return vars
}

// interpolationRe finds a variable Compose fills in from .env.
var interpolationRe = regexp.MustCompile(`(^|[^$])\$\{`)

var referenceRe = regexp.MustCompile(`\$\{\{\s*([a-z0-9](?:[a-z0-9-]*[a-z0-9])?)\.([A-Za-z_][A-Za-z0-9_]*)\s*\}\}`)

// resolve writes a value for Compose: its references resolved, a secret
// as ${NAME} from .env, and other dollars escaped.
func (e *ejector) resolve(from, value string, active map[string]bool) string {
	var b strings.Builder
	last := 0
	for _, m := range referenceRe.FindAllStringSubmatchIndex(value, -1) {
		b.WriteString(escapeDollars(value[last:m[0]]))
		last = m[1]
		target, key := value[m[2]:m[3]], value[m[4]:m[5]]
		t, ok := e.byName[target]
		if !ok && target == state.SharedName {
			t, ok = e.in.Shared, true
		}
		switch {
		case !ok:
			e.note("%s refers to ${{%s.%s}}, but there is no service %s; it is empty", from, target, key, target)
		case isSecret(t, key):
			b.WriteString(e.secretRef(t, key))
		case hasVar(e.builtins(t), key):
			b.WriteString(escapeDollars(e.builtins(t)[key]))
		case hasVar(t.Spec.Env, key):
			id := target + "." + key
			if active[id] {
				e.note("${{%s}} refers back to itself; it is empty", id)
				continue
			}
			active[id] = true
			b.WriteString(e.resolve(target, t.Spec.Env[key], active))
			delete(active, id)
		default:
			e.note("%s refers to ${{%s.%s}}, but %s has no variable %s; it is empty", from, target, key, target, key)
		}
	}
	b.WriteString(escapeDollars(value[last:]))
	return b.String()
}

func isSecret(s state.Service, key string) bool {
	return slices.Contains(s.SecretKeys, key) || s.Database.IsDatabaseSecret(key)
}

func hasVar(m map[string]string, k string) bool {
	_, ok := m[k]
	return ok
}

// secretRef is a secret's place in .env, as Compose interpolates it.
func (e *ejector) secretRef(s state.Service, key string) string {
	name := strings.ToUpper(strings.ReplaceAll(s.Name, "-", "_")) + "_" + key
	if _, ok := e.secrets[name]; !ok {
		v := ""
		if e.in.WithSecrets {
			v = s.Secrets[key]
		}
		e.secrets[name] = v
	}
	return "${" + name + "}"
}

func escapeDollars(s string) string { return strings.ReplaceAll(s, "$", "$$") }

func (e *ejector) envFile() string {
	var b strings.Builder
	b.WriteString("# Secrets for docker-compose.yml. Keep this file private.\n")
	if !e.in.WithSecrets && len(e.secrets) > 0 {
		b.WriteString("# Their values were left out: fill them in, or eject again with --with-secrets.\n")
	}
	b.WriteString("# HTTP_PORT and HTTPS_PORT, if set, are the ports Caddy listens on.\n")
	for _, k := range slices.Sorted(maps.Keys(e.secrets)) {
		fmt.Fprintf(&b, "%s=%s\n", k, envValue(e.secrets[k]))
	}
	if len(e.passwords) > 0 {
		b.WriteString("# Basic auth passwords are not exported. For each, put the output of\n")
		b.WriteString("# docker run --rm -it caddy:2 caddy hash-password here, in single quotes.\n")
		for _, v := range e.passwords {
			fmt.Fprintf(&b, "%s=\n", v)
		}
	}
	return b.String()
}

// passwordEnv are the variables the Caddyfile takes basic auth hashes from,
// for Caddy's service. Until one is set it has the hash of a password nobody
// knows, so its user cannot sign in.
func (e *ejector) passwordEnv() map[string]string {
	if len(e.passwords) == 0 {
		return nil
	}
	random := make([]byte, 32)
	_, _ = rand.Read(random)
	hash, err := bcrypt.GenerateFromPassword(random, bcrypt.DefaultCost)
	if err != nil {
		hash = []byte("$2a$10$invalidinvalidinvalidinvalidinvalidinvalidinvalidinva")
	}
	out := map[string]string{}
	for _, v := range e.passwords {
		// $$ is a $ to Compose.
		out[v] = "${" + v + ":-" + strings.ReplaceAll(string(hash), "$", "$$") + "}"
	}
	return out
}

// envValue quotes a value for a .env file, so Compose takes it as it is.
func envValue(v string) string {
	if v == "" {
		return ""
	}
	if !strings.Contains(v, "'") && !strings.ContainsAny(v, "\n\r") {
		return "'" + v + "'"
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "$", `\$`)
	return `"` + r.Replace(v) + `"`
}

func (e *ejector) caddyfile(names []string) string {
	var b strings.Builder
	for _, name := range names {
		for _, d := range e.byName[name].Domains {
			port := cmp.Or(d.Port, state.DefaultDomainPort)
			e.site(&b, name, d, port)
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return "# Domains, ejected from DokForge. Point their DNS at this server.\n\n" + strings.TrimSuffix(b.String(), "\n")
}

func (e *ejector) databases(names []string) []state.Service {
	var out []state.Service
	for _, n := range names {
		if s := e.byName[n]; s.Database != nil {
			if _, ok := backup.EngineCommands(s.Database.Engine); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

var dumpExt = map[string]string{state.EnginePostgres: "dump", state.EngineMySQL: "sql", state.EngineMariaDB: "sql", state.EngineMongoDB: "archive", state.EngineRedis: "rdb"}

func (e *ejector) backupScript(names []string) string {
	dbs := e.databases(names)
	if len(dbs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(`#!/bin/sh
# Backs up the databases into backups/, keeping the newest of each as
# DokForge did. Run it from cron at the schedule in README.md:
#   ./backup/backup.sh            every database
#   ./backup/backup.sh NAME       one
set -eu
cd "$(dirname "$0")/.."
mkdir -p backups
stamp=$(date -u +%Y%m%dT%H%M%SZ)
only=${1:-}

dump() { # name keep ext command
  name=$1 keep=$2 ext=$3 cmd=$4
  [ -z "$only" ] || [ "$only" = "$name" ] || return 0
  out="backups/$name-$stamp.$ext"
  docker compose exec -T "$name" sh -c "$cmd" > "$out.part"
  mv "$out.part" "$out"
  echo "backed up $name to $out"
  ls -1t backups/"$name"-*."$ext" | tail -n +$((keep + 1)) | while read -r old; do rm -f -- "$old"; done
}

`)
	for _, s := range dbs {
		cmds, _ := backup.EngineCommands(s.Database.Engine)
		keep := cmp.Or(s.Database.Keep, state.DefaultKeep)
		fmt.Fprintf(&b, "dump %s %d %s %s\n", s.Name, keep, dumpExt[s.Database.Engine], shQuote(cmds.Dump[2]))
	}
	return b.String()
}

func (e *ejector) restoreScript(names []string) string {
	var b strings.Builder
	b.WriteString(`#!/bin/sh
# Restores a database from a backup: ./backup/restore.sh NAME FILE
set -eu
cd "$(dirname "$0")/.."
[ $# -eq 2 ] || { echo "usage: $0 NAME FILE" >&2; exit 2; }
name=$1 file=$2
case "$name" in
`)
	for _, s := range e.databases(names) {
		cmds, _ := backup.EngineCommands(s.Database.Engine)
		fmt.Fprintf(&b, "%s)\n  docker compose cp \"$file\" %s:%s/%s\n", s.Name, s.Name, cmds.RestoreDir, cmds.RestoreFile)
		if len(cmds.Restore) == 3 {
			fmt.Fprintf(&b, "  docker compose exec -T %s sh -c %s\n", s.Name, shQuote(cmds.Restore[2]))
		} else {
			fmt.Fprintf(&b, "  docker compose restart %s\n", s.Name)
		}
		b.WriteString("  ;;\n")
	}
	b.WriteString("*)\n  echo \"$name is not a database here\" >&2; exit 2\n  ;;\nesac\necho \"restored $name from $file\"\n")
	return b.String()
}

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'" }

var cronOf = map[string]string{state.BackupHourly: "0 * * * *", state.BackupDaily: "0 3 * * *", state.BackupWeekly: "0 3 * * 0"}

func (e *ejector) readme(names []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s (%s), without DokForge\n\n", e.in.Project, envName(e.in.Environment))
	b.WriteString("These files run the services DokForge ran, on any server with Docker and\nthe Compose plugin:\n\n")
	b.WriteString("```sh\ndocker compose up -d\n```\n\n")
	b.WriteString("- `docker-compose.yml` has the services, their variables and volumes.\n")
	b.WriteString("- `.env` has their secrets. ")
	if e.in.WithSecrets {
		b.WriteString("It holds their values: keep it private.\n")
	} else {
		b.WriteString("Their values were left out: fill them in first.\n")
	}
	if slices.ContainsFunc(names, func(n string) bool { return len(e.byName[n].Domains) > 0 }) {
		b.WriteString("- `Caddyfile` serves the domains over HTTPS. Point their DNS at this server.\n")
	}
	b.WriteString("\nThe data is not copied: volumes start empty. Restore each database from a\nDokForge backup with `backup/restore.sh`.\n")
	if dbs := e.databases(names); len(dbs) > 0 {
		b.WriteString("\n## Backups\n\n`backup/backup.sh` dumps the databases into `backups/`. DokForge's schedule, as\ncron lines (`crontab -e`):\n\n```\n")
		for _, s := range dbs {
			if c, ok := cronOf[s.Database.Backup]; ok {
				fmt.Fprintf(&b, "%s cd %s && ./backup/backup.sh %s\n", c, "/path/to/this/folder", s.Name)
			} else {
				fmt.Fprintf(&b, "# %s was backed up only when asked: ./backup/backup.sh %s\n", s.Name, s.Name)
			}
		}
		b.WriteString("```\n\nCopy `backups/` off the server: DokForge kept backups in S3.\n")
	}
	if len(e.notes) > 0 {
		b.WriteString("\n## To do by hand\n\n")
		notes := slices.Clone(e.notes)
		slices.Sort(notes)
		for _, n := range slices.Compact(notes) {
			fmt.Fprintf(&b, "- %s\n", n)
		}
	}
	return b.String()
}

// commentServices puts each comment above its service in the Compose file.
func commentServices(doc *yaml.Node, comments map[string]string) {
	root := doc
	if root.Kind == yaml.DocumentNode && len(root.Content) > 0 {
		root = root.Content[0]
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value != "services" {
			continue
		}
		services := root.Content[i+1]
		for j := 0; j+1 < len(services.Content); j += 2 {
			if c, ok := comments[services.Content[j].Value]; ok {
				services.Content[j].HeadComment = wrap(c)
			}
		}
	}
}

// wrap breaks a comment into lines of about 76 characters.
func wrap(s string) string {
	var lines []string
	line := ""
	for _, w := range strings.Fields(s) {
		if line != "" && len(line)+1+len(w) > 76 {
			lines = append(lines, line)
			line = ""
		}
		line = strings.TrimSpace(line + " " + w)
	}
	return strings.Join(append(lines, line), "\n")
}

func composeName(project, env string) string {
	if env == "" || env == state.DefaultEnvironment {
		return project
	}
	return project + "-" + env
}

func envName(env string) string { return cmp.Or(env, state.DefaultEnvironment) }

// volumeName is a service's volume in the Compose file: one that several
// services share has the same name for all, that of the first. A database's
// is its own.
func (e *ejector) volumeName(service, volume string) string {
	for _, name := range slices.Sorted(maps.Keys(e.byName)) {
		if e.byName[service].Database == nil && e.byName[name].Database == nil && slices.ContainsFunc(e.byName[name].Spec.Volumes, func(v workload.Volume) bool { return v.Name == volume }) {
			return name + "-" + volume
		}
	}
	return service + "-" + volume
}
