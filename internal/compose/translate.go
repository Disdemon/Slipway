package compose

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Source is where a Compose file came from.
type Source struct {
	// Repository and Branch are set for a file in a git repository: its
	// build sections are built from there.
	Repository, Branch string
	// Dir is the directory of the file in the repository; "" is the root.
	Dir string
	// ReadFile reads a file next to the Compose file, for env_file, configs
	// and bind mounts; nil when there are no files to read, as for a pasted
	// file.
	ReadFile func(name string) ([]byte, error)
	// Volume, if set, is the volume a service that is there already has at a
	// path, and whether it is there. One that has none has run without that
	// folder of the server, maybe in several copies, which a volume would end.
	Volume func(service, at string) (name string, there bool)
	// Env are the variables the file was given: what its .env file has.
	Env map[string]string
}

func (s Source) volume(service, at string) (string, bool) {
	if s.Volume == nil {
		return "", false
	}
	return s.Volume(service, path.Clean(at))
}

// Plan is one DokForge service a Compose file or a dokforge.toml makes.
type Plan struct {
	// Name is the DokForge service name; From is the Compose service name.
	Name, From string
	Spec       workload.Spec
	Git        *state.GitSource
	Database   *state.Database
	// Secrets are a new database's passwords, as the file gives them.
	Secrets map[string]string
	Domains []state.Domain
	// Guarded are the hosts left out as not everyone may open them where the
	// file comes from, and what keeps them out there.
	Guarded map[string]string
	// Paths are the paths of its domains that lead to other services. They
	// replace those a domain has, and leave its other rules as they are.
	Paths map[string][]state.PathRoute
	// Node, if set, pins the service to that node; empty keeps its pin.
	Node string
	// Upload, for a service built from uploaded source, is the source's
	// digest.
	Upload string
	// NeedsSecrets names secrets the service expects to be set, so a
	// missing one is warned about. Their values are never in a file.
	NeedsSecrets []string
	// BuildVars, if not nil, replaces which variables the builds get.
	BuildVars map[string]state.BuildScope
	// Replicas, if set, is how many replicas the service runs; 0 keeps
	// its count.
	Replicas int
	// FixedReplicas stops a service that scales automatically from doing so;
	// without it Replicas is for one that does not.
	FixedReplicas bool
	// Autoscale, if set, has the number of replicas follow how busy the
	// service is.
	Autoscale *state.Autoscale
	// SleepAfter, if set, is after how many minutes without a visitor the
	// service sleeps, 0 for never; nil keeps what it has.
	SleepAfter *int
	// KeepRunning is set by a file that says the service does not run once;
	// one that says nothing of it keeps what the service has.
	KeepRunning bool
	// RunContainer is set by a file that says the service is no website
	// without a container; one that says nothing of it keeps what it has.
	RunContainer bool
	// NoTrace is set by a file that says requests are not followed; one that
	// says nothing of it keeps what the service has.
	NoTrace bool
	// StartFirst is set by a file that says new versions start beside the
	// old one; one that says nothing of it keeps what the service has.
	StartFirst bool
}

// Translate turns a Compose file's services into DokForge services, with a
// warning for everything left out.
func Translate(f *File, src Source) ([]Plan, []string) {
	warnings := slices.Clone(f.Warnings)
	warn := func(service, format string, args ...any) {
		warnings = append(warnings, service+": "+fmt.Sprintf(format, args...))
	}
	names := map[string]string{}
	for _, s := range f.Services {
		names[s.Name] = ServiceName(s.Name)
	}
	var plans []Plan
	at := map[string][]address{}
	// A service may use what the labels of another define.
	var labels []map[string]string
	for _, s := range f.Services {
		labels = append(labels, s.Labels)
	}
	guards := middlewaresOf(labels...)
	for _, s := range f.Services {
		name := names[s.Name]
		if len(s.Profiles) > 0 {
			warn(s.Name, "left out: it has profiles (%s), so Compose does not start it by default", strings.Join(s.Profiles, ", "))
			continue
		}
		if s.Off {
			warn(s.Name, "left out: the file gives it 0 replicas")
			continue
		}
		if !state.ValidServiceName(name) {
			warn(s.Name, "left out: DokForge service names are lowercase letters, digits and dashes, at most 32 characters")
			continue
		}
		if name != s.Name {
			warn(s.Name, "runs as %s, the name DokForge allows; other services reach it as %s", name, name)
		}
		for _, u := range s.Unsupported {
			warn(s.Name, "%s", u)
		}
		p := Plan{Name: name, From: s.Name, Spec: workload.Spec{Name: name, Command: s.Command,
			Entrypoint: s.Entrypoint, User: s.User, Container: s.Container, MemoryBytes: s.MemoryBytes, CPUMillis: s.CPUMillis,
			MemoryReserved: s.MemoryReserved, CPUReserved: s.CPUReserved, StopFirst: s.UpdateOrder == StopFirst},
			StartFirst: s.UpdateOrder == StartFirst}
		runsOnce(f, s, &p.Spec)
		if r := s.Restart; p.Spec.Once == nil && (r == "no" || r == "false" || strings.HasPrefix(r, "on-failure")) {
			warn(s.Name, "restart: %s: DokForge starts a service that stops again. If it is meant to do its work and stop, turn on Run once in its settings", r)
		}

		env := map[string]string{}
		for _, ef := range s.EnvFiles {
			vars, err := readEnvFile(src, ef)
			if err != nil {
				warn(s.Name, "env_file %s %v", ef.Path, err)
				continue
			}
			maps.Copy(env, vars)
		}
		maps.Copy(env, s.Environment)
		if s.Build != nil && src.Repository != "" {
			buildVars(f, s, &p, env, func(format string, args ...any) { warn(s.Name, format, args...) })
		}
		if len(env) > 0 {
			p.Spec.Env = env
		}

		for _, port := range s.Ports {
			p.Spec.Ports = append(p.Spec.Ports, workload.Port{HostPort: port.Host, ContainerPort: port.Container,
				Protocol: port.Protocol, HostIP: port.HostIP})
		}
		at[s.Name], p.Guarded = addressesOf(s, guards, func(format string, args ...any) { warn(s.Name, format, args...) })
		if p.Spec.Once != nil && len(p.Spec.Ports)+len(at[s.Name]) > 0 {
			warn(s.Name, "its ports and domains were left out: it runs once and stops before anyone can use them")
			p.Spec.Ports = nil
			delete(at, s.Name)
		}

		switch {
		case s.Build != nil && src.Repository == "":
			warn(s.Name, "left out: it is built from source, which needs the file to come from a git repository")
			continue
		case s.Build != nil:
			ctx := path.Clean(path.Join(src.Dir, s.Build.Context))
			if ctx == "." {
				ctx = ""
			}
			if ctx == ".." || strings.HasPrefix(ctx, "../") || path.IsAbs(s.Build.Context) {
				warn(s.Name, "left out: its build context %s is outside the repository", s.Build.Context)
				continue
			}
			p.Git = &state.GitSource{Repository: src.Repository, Branch: src.Branch, Context: ctx, Dockerfile: s.Build.Dockerfile}
		case s.Image == "":
			warn(s.Name, "left out: it has neither an image nor a build")
			continue
		default:
			p.Spec.Image = s.Image
			if db, secrets, why := managedDatabase(s, env); db != nil {
				p.Database, p.Secrets = db, secrets
				p.Spec.Image, p.Spec.Command, p.Spec.Container = "", nil, nil
				p.Spec.StopFirst, p.StartFirst = false, false // its volume has it stop first
				if db.Engine == state.EngineMariaDB {
					p.Spec.Env = mariadbNames(p.Spec.Env)
				}
				for _, k := range slices.Collect(maps.Keys(secrets)) {
					delete(p.Spec.Env, k)
				}
				// The image's own defaults, which the file's other
				// services count on, rather than DokForge's.
				if db.Engine == state.EnginePostgres {
					if p.Spec.Env == nil {
						p.Spec.Env = map[string]string{}
					}
					user := cmp.Or(p.Spec.Env["POSTGRES_USER"], "postgres")
					p.Spec.Env["POSTGRES_USER"] = user
					p.Spec.Env["POSTGRES_DB"] = cmp.Or(p.Spec.Env["POSTGRES_DB"], user)
				}
				if len(s.Volumes) > 0 {
					warn(s.Name, "is a %s database DokForge runs and backs up: its data is in DokForge's own volume, not %s",
						db.Engine, mountNames(s.Volumes))
				}
				if len(s.Command) > 0 && db.Engine != state.EngineRedis {
					warn(s.Name, "its command was left out: DokForge starts its databases itself. If the app needs %q, run the image under another name", strings.Join(s.Command, " "))
				}
				if slices.ContainsFunc(s.Volumes, func(m Mount) bool { return strings.HasPrefix(m.Target, "/docker-entrypoint-initdb.d") }) {
					warn(s.Name, "the scripts in /docker-entrypoint-initdb.d were left out: run them in its Data tab")
				}
				if s.Replicas > 1 {
					warn(s.Name, "runs one replica, not %d: a database runs as one container", s.Replicas)
				}
				plans = append(plans, p)
				continue
			} else if why != "" {
				warn(s.Name, "%s", why)
			}
		}

		// The names volumes have in the file come first.
		var taken []string
		for _, m := range s.Volumes {
			if m.Kind == "volume" {
				taken = append(taken, ServiceName(m.Source))
			}
		}
		for _, m := range s.Volumes {
			folder := ""
			if m.Kind == "bind" {
				folder = volumeFor(m, src, taken)
				if has, there := src.volume(p.Name, m.Target); folder != "" && there {
					folder = has
				}
			}
			switch {
			case folder != "":
				taken = append(taken, folder)
				p.Spec.Volumes = append(p.Spec.Volumes, workload.Volume{Name: folder, Path: path.Clean(m.Target), ReadOnly: m.ReadOnly})
				warn(s.Name, "%s is the folder %s of the server in the file. Here it is a volume, %s, which has none of that folder's files yet", m.Target, m.Source, folder)
			case m.Kind == "bind" && src.ReadFile == nil:
				warn(s.Name, "volume %s:%s is a bind mount, which is not supported: use a named volume, or if it is a file, add it to the service's config files", m.Source, m.Target)
			case m.Kind == "bind":
				content, err := readBeside(src, m.Source)
				if err == nil {
					err = addFile(&p.Spec, m.Target, content)
				}
				if err != nil {
					warn(s.Name, "volume %s:%s is a bind mount that was left out: it %v. Single text files of the repository are copied; for a folder, use a named volume",
						m.Source, m.Target, err)
				}
			case m.Kind == "tmpfs":
				warn(s.Name, "tmpfs %s is not supported", m.Target)
			case m.Kind != "volume":
				warn(s.Name, "%s mount %s is not supported", m.Kind, m.Target)
			case m.Source == "":
				warn(s.Name, "anonymous volume %s is not supported: name it, as name:%s", m.Target, m.Target)
			default:
				if f.Volumes[m.Source] {
					warn(s.Name, "volume %s is external: DokForge makes its own, empty", m.Source)
				}
				vol := ServiceName(m.Source)
				// Compose takes /data/ for /data.
				p.Spec.Volumes = append(p.Spec.Volumes, workload.Volume{Name: vol, Path: path.Clean(m.Target), ReadOnly: m.ReadOnly})
			}
		}
		for _, c := range s.Configs {
			if err := addConfig(f, src, &p.Spec, c); err != nil {
				warn(s.Name, "config %s was left out: it %v", c.Source, err)
			}
		}
		switch {
		case p.Spec.Once != nil:
		case s.Replicas > 1 && len(p.Spec.Volumes) > 0:
			warn(s.Name, "runs one replica, not %d: replicas cannot share its volumes", s.Replicas)
		case s.Replicas > 0:
			p.Replicas = s.Replicas
		}
		plans = append(plans, p)
	}
	addressPlans(plans, at, warn)
	return plans, warnings
}

// runsOnce gives a service what its restart policy and its depends_on mean:
// one that others wait for to complete runs once per deploy, as does one that
// is not to be restarted and that nobody can open or needs. It waits for all it
// depends on, as it is not started again until they are there. Any other
// waits for what it says must be healthy or complete first, and finds
// the rest when it answers.
func runsOnce(f *File, s Service, spec *workload.Spec) {
	needed, completes := false, false
	for _, o := range f.Services {
		for _, d := range o.DependsOn {
			needed = needed || d.Service == s.Name
			completes = completes || d.Service == s.Name && d.Condition == Completed
		}
	}
	stops := !needed && (s.Restart == "no" || s.Restart == "false") && len(s.Ports) == 0 && !hasAddress(s)
	if s.RunOnce || stops || completes {
		spec.Once = &workload.Once{Retries: min(s.Retries, workload.MaxOnceRetries)}
	}
	for _, d := range s.DependsOn {
		there := slices.ContainsFunc(f.Services, func(o Service) bool { return o.Name == d.Service && len(o.Profiles) == 0 && !o.Off })
		if there && (spec.Once != nil || d.Condition == Completed || d.Condition == Healthy) {
			spec.WaitFor = append(spec.WaitFor, ServiceName(d.Service))
		}
	}
	slices.Sort(spec.WaitFor)
	spec.WaitFor = slices.Compact(spec.WaitFor)
}

func hasAddress(s Service) bool {
	at, guarded := addressesOf(s, nil, func(string, ...any) {})
	return len(at)+len(guarded) > 0
}

var nameCharRe = regexp.MustCompile(`[^a-z0-9-]+`)

// ServiceName is the DokForge name for a Compose name: lowercase, with
// anything else turned into dashes.
func ServiceName(s string) string {
	return strings.Trim(nameCharRe.ReplaceAllString(strings.ToLower(s), "-"), "-")
}

func readEnvFile(src Source, ef EnvFile) (map[string]string, error) {
	if len(src.Env) > 0 && path.Clean(ef.Path) == ".env" {
		return src.Env, nil
	}
	if src.ReadFile == nil {
		return nil, fmt.Errorf("is not read: a pasted file has no files beside it, so set its variables in DokForge")
	}
	content, err := readBeside(src, ef.Path)
	if err != nil {
		if !ef.Required && !errors.Is(err, errOutside) {
			return nil, nil
		}
		return nil, err
	}
	vars, err := ParseEnvFile(content)
	if err != nil {
		return nil, fmt.Errorf("is not a variables file: %v", err)
	}
	return vars, nil
}

var errOutside = errors.New("is outside the repository")

// readBeside reads a file by its path from the Compose file.
func readBeside(src Source, name string) ([]byte, error) {
	p := path.Clean(path.Join(src.Dir, name))
	if p == ".." || strings.HasPrefix(p, "../") || path.IsAbs(name) || strings.HasPrefix(name, "~") {
		return nil, errOutside
	}
	content, err := src.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("could not be read: %w", err)
	}
	return content, nil
}

func addConfig(f *File, src Source, spec *workload.Spec, ref ConfigRef) error {
	c, ok := f.Configs[ref.Source]
	switch {
	case !ok:
		return errors.New("is not among the file's configs")
	case c.Content != nil:
		return addFile(spec, ref.Target, []byte(*c.Content))
	case c.File == "":
		return errors.New("has neither a file nor content")
	case src.ReadFile == nil:
		return errors.New("is a file, and a pasted file has none beside it: add it to the service's config files")
	}
	content, err := readBeside(src, c.File)
	if err != nil {
		return err
	}
	return addFile(spec, ref.Target, content)
}

// addFile makes a file of a service. Its content is a variable; see
// docs/adr/0056-config-files.md.
func addFile(spec *workload.Spec, target string, content []byte) error {
	if !utf8.Valid(content) || bytes.IndexByte(content, 0) >= 0 {
		return errors.New("is not a text file")
	}
	total := len(content)
	for _, f := range spec.Files {
		total += len(spec.Env[f.Variable])
	}
	if total > workload.MaxFileBytes {
		return fmt.Errorf("brings the service's files over %d KiB", workload.MaxFileBytes>>10)
	}
	target = path.Clean(target)
	if slices.ContainsFunc(spec.Files, func(f workload.File) bool { return f.Path == target }) {
		return fmt.Errorf("is a second file at %s", target)
	}
	if spec.Env == nil {
		spec.Env = map[string]string{}
	}
	name := workload.FileVariable(target)
	variable := name
	for i := 2; ; i++ {
		if _, taken := spec.Env[variable]; !taken {
			break
		}
		variable = fmt.Sprintf("%s_%d", name, i)
	}
	spec.Env[variable] = string(content)
	spec.Files = append(spec.Files, workload.File{Path: target, Variable: variable})
	return nil
}

func mountNames(ms []Mount) string {
	var out []string
	for _, m := range ms {
		if m.Source != "" {
			out = append(out, m.Source)
		} else {
			out = append(out, m.Target)
		}
	}
	return strings.Join(out, ", ")
}

// managedDatabase decides whether a service becomes a database DokForge
// runs: a Postgres, MySQL, MariaDB, MongoDB or Redis image whose
// credentials carry over, so the services that use it connect as before. Otherwise it says why the
// service runs as written, if it is a database.
func managedDatabase(s Service, env map[string]string) (*state.Database, map[string]string, string) {
	repo, tag := splitImage(s.Image)
	engine := ""
	switch repo {
	case "postgres":
		engine = state.EnginePostgres
	case "mysql":
		engine = state.EngineMySQL
	case "mariadb":
		engine = state.EngineMariaDB
	case "mongo":
		engine = state.EngineMongoDB
	case "redis":
		engine = state.EngineRedis
	default:
		return nil, nil, ""
	}
	secrets := map[string]string{}
	switch engine {
	case state.EnginePostgres:
		if env["POSTGRES_PASSWORD"] == "" {
			return nil, nil, "runs as written, without backups: it has no POSTGRES_PASSWORD for DokForge to keep"
		}
		secrets["POSTGRES_PASSWORD"] = env["POSTGRES_PASSWORD"]
	case state.EngineMySQL:
		if env["MYSQL_ROOT_PASSWORD"] == "" {
			return nil, nil, "runs as written, without backups: it has no MYSQL_ROOT_PASSWORD for DokForge to keep"
		}
		secrets["MYSQL_ROOT_PASSWORD"] = env["MYSQL_ROOT_PASSWORD"]
		if env["MYSQL_PASSWORD"] != "" {
			secrets["MYSQL_PASSWORD"] = env["MYSQL_PASSWORD"]
		}
	case state.EngineMariaDB:
		// The image reads MARIADB_* and, as before it had its own names,
		// MYSQL_*.
		root := cmp.Or(env["MARIADB_ROOT_PASSWORD"], env["MYSQL_ROOT_PASSWORD"])
		if root == "" {
			return nil, nil, "runs as written, without backups: it has no MARIADB_ROOT_PASSWORD for DokForge to keep"
		}
		secrets["MARIADB_ROOT_PASSWORD"] = root
		if pw := cmp.Or(env["MARIADB_PASSWORD"], env["MYSQL_PASSWORD"]); pw != "" {
			secrets["MARIADB_PASSWORD"] = pw
		}
	case state.EngineMongoDB:
		if env["MONGO_INITDB_ROOT_PASSWORD"] == "" {
			return nil, nil, "runs as written, without backups: DokForge's MongoDB needs a root user (MONGO_INITDB_ROOT_USERNAME and MONGO_INITDB_ROOT_PASSWORD), and the services using this one connect without"
		}
		secrets["MONGO_INITDB_ROOT_PASSWORD"] = env["MONGO_INITDB_ROOT_PASSWORD"]
	case state.EngineRedis:
		pw := requirePass(s.Command)
		if pw == "" {
			return nil, nil, "runs as written, without backups: DokForge's Redis needs a password (--requirepass), and the services using this one connect without"
		}
		secrets["REDIS_PASSWORD"] = pw
	}
	version := tag
	if version == "latest" || version == "" {
		version = ""
	} else if !versionTagRe.MatchString(version) {
		version = leadingVersionRe.FindString(version)
	}
	db, err := state.Database{Engine: engine, Version: version}.Normalized()
	if err != nil {
		return nil, nil, fmt.Sprintf("runs as written, without backups: %v", err)
	}
	return &db, secrets, ""
}

// mariadbNames renames the MYSQL_* variables the MariaDB image also reads
// to their MARIADB_* names, which DokForge's MariaDB uses; a MARIADB_* one
// already set wins, as in the image.
func mariadbNames(env map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range env {
		if rest, ok := strings.CutPrefix(k, "MYSQL_"); ok {
			if _, set := env["MARIADB_"+rest]; !set {
				out["MARIADB_"+rest] = v
			}
			continue
		}
		out[k] = v
	}
	return out
}

var (
	versionTagRe     = regexp.MustCompile(`^[0-9]+(\.[0-9]+){0,2}(-alpine)?$`)
	leadingVersionRe = regexp.MustCompile(`^[0-9]+(\.[0-9]+){0,2}`)
)

// splitImage returns an image's repository, without a registry or library/
// for Docker Hub, and its tag.
func splitImage(image string) (repo, tag string) {
	image, _, _ = strings.Cut(image, "@")
	if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") {
		image, tag = image[:i], image[i+1:]
	}
	for _, p := range []string{"docker.io/", "index.docker.io/", "library/"} {
		image = strings.TrimPrefix(image, p)
	}
	return image, tag
}

// requirePass finds the password in a redis-server command line.
func requirePass(cmd []string) string {
	for i, a := range cmd {
		if a == "--requirepass" && i+1 < len(cmd) {
			return cmd[i+1]
		}
		if v, ok := strings.CutPrefix(a, "--requirepass="); ok {
			return v
		}
	}
	return ""
}
