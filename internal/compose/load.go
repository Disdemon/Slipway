// Package compose reads Docker Compose files and turns their services into
// DokForge services. It reads the parts of the Compose spec DokForge can run
// and names every part it leaves out, so a file deploys with warnings rather
// than failing. See docs/adr/0019-compose.md.
package compose

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/Disdemon/DokForge/internal/workload"
)

// MaxFileSize bounds a Compose file and each file it reads.
const MaxFileSize = 1 << 20

// File is a parsed Compose file.
type File struct {
	// Name is the file's top-level name, if it has one.
	Name     string
	Services []Service
	// Volumes are the top-level volumes; External marks those the file
	// expects to exist already.
	Volumes map[string]bool
	// Secrets are the top-level secrets: true for one from an environment
	// variable.
	Secrets map[string]bool
	// Configs are the top-level configs.
	Configs map[string]Config
	// Warnings name what the file has that DokForge leaves out.
	Warnings []string
}

// Service is one service of a Compose file, as written.
type Service struct {
	Name        string
	Image       string
	Build       *Build
	Command     []string
	Entrypoint  []string
	User        string
	Container   *workload.Container
	Environment map[string]string
	EnvFiles    []EnvFile
	Ports       []Port
	Volumes     []Mount
	Configs     []ConfigRef
	Labels      map[string]string
	MemoryBytes int64
	CPUMillis   int64
	// MemoryReserved and CPUReserved are kept for it.
	MemoryReserved int64
	CPUReserved    int64
	// Replicas is deploy.replicas; 0 when not set.
	Replicas int
	// Profiles, when set, keep the service from starting by default.
	Profiles []string
	// Unsupported are the keys DokForge leaves out, with why.
	Unsupported []string
	// DependsOn are the services this one needs, and Retries is how many
	// times one that fails is started again: 0 without a restart policy.
	DependsOn []Dependency
	Retries   int
	// Restart is its restart policy, as written.
	Restart string
	// Off is a service the file gives no replicas.
	Off bool
	// RunOnce is x-dokforge-run-once: it does its work and stops.
	RunOnce bool
	// UpdateOrder is deploy.update_config.order, StopFirst or StartFirst;
	// empty when not set.
	UpdateOrder string
}

// Whether the old container of a service stops before the new one starts.
const (
	StopFirst  = "stop-first"
	StartFirst = "start-first"
)

// Dependency is a service another needs, and what must be true of it first.
type Dependency struct{ Service, Condition string }

// Conditions of a dependency that DokForge waits for.
const (
	Healthy   = "service_healthy"
	Completed = "service_completed_successfully"
)

// Build is how a service's image is built.
type Build struct {
	Context    string
	Dockerfile string
	// Args are build.args; a nil value is taken from the shell.
	Args map[string]*string
	// Secrets are build.secrets.
	Secrets []SecretRef
}

// SecretRef is a top-level secret a build mounts, and the ID it mounts it
// by.
type SecretRef struct{ Source, ID string }

// EnvFile is a file of variables a service reads.
type EnvFile struct {
	Path     string
	Required bool
}

// Config is a top-level config: a file next to the Compose file, or its
// content in the file. With neither, DokForge cannot read it.
type Config struct {
	File    string
	Content *string
}

// ConfigRef mounts a config into a service's container.
type ConfigRef struct{ Source, Target string }

// Port publishes a container port.
type Port struct {
	Host, Container int
	Protocol        string
	HostIP          string
}

// Mount is a volume or bind mount.
type Mount struct {
	// Kind is "volume", "bind" or "tmpfs"; a volume with no Source is
	// anonymous.
	Kind     string
	Source   string
	Target   string
	ReadOnly bool
}

// Load parses a Compose file. Variables such as ${TAG:-1.0} take their
// values from env; ${{service.KEY}}, DokForge's own references, are kept.
func Load(content []byte, env map[string]string) (*File, error) {
	if len(content) > MaxFileSize {
		return nil, fmt.Errorf("the file is larger than %d bytes", MaxFileSize)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(content, &doc); err != nil {
		return nil, fmt.Errorf("not valid YAML: %w", err)
	}
	if len(doc.Content) == 0 {
		return nil, errors.New("the file is empty")
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, errors.New("the file is not a Compose file: it should be a mapping with services")
	}
	in := interpolator{env: env, missing: map[string]bool{}}
	if err := in.node(root); err != nil {
		return nil, err
	}
	f := &File{Volumes: map[string]bool{}}
	var services *yaml.Node
	for k, v := range pairs(root) {
		switch k {
		case "services":
			services = v
		case "name":
			f.Name = v.Value
		case "version", "networks":
			// The version is obsolete, and each environment has its own
			// network.
		case "secrets":
			// Used by build.secrets; a service that mounts one itself is
			// warned about there.
			loadTopSecrets(v, f)
		case "configs":
			loadTopConfigs(v, f)
		case "volumes":
			for name, spec := range pairs(v) {
				external := false
				if spec.Kind == yaml.MappingNode {
					for k, v := range pairs(spec) {
						if k == "external" {
							external = truthy(v)
						}
					}
				}
				f.Volumes[name] = external
			}
		default:
			if !strings.HasPrefix(k, "x-") {
				f.Warnings = append(f.Warnings, fmt.Sprintf("top-level %s is not supported and was left out", k))
			}
		}
	}
	if services == nil || services.Kind != yaml.MappingNode || len(services.Content) == 0 {
		return nil, errors.New("the file has no services")
	}
	for name, v := range pairs(services) {
		if v.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("service %s is not a mapping", name)
		}
		s, err := loadService(name, v)
		if err != nil {
			return nil, fmt.Errorf("service %s: %w", name, err)
		}
		f.Services = append(f.Services, s)
	}
	slices.SortFunc(f.Services, func(a, b Service) int { return strings.Compare(a.Name, b.Name) })
	for _, v := range slices.Sorted(maps.Keys(in.missing)) {
		f.Warnings = append(f.Warnings, fmt.Sprintf("variable %s is not set: it was left empty", v))
	}
	return f, nil
}

// quietKeys are service keys DokForge does without: it reaches every port
// over the environment's network, starts services together and restarts
// them itself, and names their containers.
var quietKeys = map[string]bool{
	"expose": true, "networks": true, "container_name": true, "pull_policy": true, "stop_signal": true,
	"stop_grace_period": true, "logging": true, "init": true, "tty": true, "stdin_open": true,
}

func loadService(name string, n *yaml.Node) (Service, error) {
	s := Service{Name: name, Environment: map[string]string{}, Labels: map[string]string{}}
	unsupported := func(key, why string) {
		s.Unsupported = append(s.Unsupported, key+" "+why)
	}
	cleared := false // the entrypoint is there and empty: do without the image's
	for k, v := range pairs(n) {
		var err error
		switch k {
		case "image":
			s.Image = strings.TrimSpace(v.Value)
		case "build":
			s.Build, err = loadBuild(v, unsupported)
		case "command":
			s.Command, err = commandOf(v)
		case "entrypoint":
			s.Entrypoint, err = commandOf(v)
			cleared = err == nil && len(s.Entrypoint) == 0 && v.Tag != "!!null"
		case "user":
			s.User = strings.TrimSpace(v.Value)
		case "environment":
			err = loadMap(v, s.Environment, func(key string) {
				unsupported("environment "+key, "has no value: give one, since DokForge's servers are not your shell")
			})
		case "env_file":
			s.EnvFiles, err = loadEnvFiles(v)
		case "labels":
			err = loadMap(v, s.Labels, func(string) {})
		case "ports":
			s.Ports, err = loadPorts(v, unsupported)
		case "volumes":
			s.Volumes, err = loadMounts(v)
		case "configs":
			s.Configs, err = loadConfigRefs(v, unsupported)
		case "mem_limit":
			s.MemoryBytes, err = parseBytes(v.Value)
		case "mem_reservation":
			s.MemoryReserved, err = parseBytes(v.Value)
		case "cpus":
			s.CPUMillis, err = parseCPUs(v.Value)
		case "deploy":
			err = loadDeploy(v, &s, unsupported)
		case "profiles":
			s.Profiles = stringList(v)
		case "restart":
			r, times, _ := strings.Cut(v.Value, ":")
			s.restartPolicy(v.Value, r, times)
		case "x-dokforge-run-once":
			s.RunOnce = v.Value == "true"
		case "working_dir", "hostname", "extra_hosts", "ulimits", "security_opt", "cap_drop", "cap_add", "dns", "links":
			if s.Container == nil {
				s.Container = &workload.Container{}
			}
			loadContainer(k, v, s.Container, unsupported)
		case "depends_on":
			s.DependsOn = loadDependsOn(v)
		case "healthcheck":
			if !healthDisabled(v) {
				unsupported("healthcheck", "is not supported: DokForge checks that the service's port answers instead")
			}
		default:
			switch {
			case quietKeys[k], strings.HasPrefix(k, "x-"):
			default:
				unsupported(k, "is not supported")
			}
		}
		if err != nil {
			return s, fmt.Errorf("%s: %w", k, err)
		}
	}
	switch {
	case cleared && len(s.Command) > 0:
		s.Entrypoint, s.Command = s.Command, nil
	case cleared:
		unsupported("entrypoint", "is empty, and there is no command: DokForge starts the image's own")
	}
	settleCapabilities(s.Container)
	s.Container = s.Container.Clone()
	return s, nil
}

func loadBuild(n *yaml.Node, unsupported func(key, why string)) (*Build, error) {
	b := &Build{Context: "."}
	switch n.Kind {
	case yaml.ScalarNode:
		b.Context = n.Value
	case yaml.MappingNode:
		for k, v := range pairs(n) {
			switch k {
			case "context":
				b.Context = v.Value
			case "dockerfile":
				b.Dockerfile = v.Value
			case "args":
				if err := loadBuildArgs(v, b); err != nil {
					return nil, err
				}
			case "secrets":
				if err := loadBuildSecrets(v, b); err != nil {
					return nil, err
				}
			default:
				if !strings.HasPrefix(k, "x-") {
					unsupported("build."+k, "is not supported")
				}
			}
		}
	default:
		return nil, errors.New("must be a path or a mapping")
	}
	if b.Context == "" {
		b.Context = "."
	}
	return b, nil
}

// restartPolicy keeps a restart policy, and how often it has a service that
// failed start again: 3 times when the file does not say.
func (s *Service) restartPolicy(written, policy, times string) {
	s.Restart, s.Retries = written, 0
	if policy == "on-failure" {
		s.Retries = 3
		if n, err := strconv.Atoi(times); err == nil && n > 0 {
			s.Retries = n
		}
	}
}

func loadDeploy(n *yaml.Node, s *Service, unsupported func(key, why string)) error {
	for k, v := range pairs(n) {
		switch k {
		case "resources":
			for k, v := range pairs(v) {
				memory, cpus := &s.MemoryBytes, &s.CPUMillis
				kind := k
				switch kind {
				case "limits":
				case "reservations":
					memory, cpus = &s.MemoryReserved, &s.CPUReserved
				default:
					unsupported("deploy.resources."+kind, "is not supported")
					continue
				}
				for k, v := range pairs(v) {
					var err error
					switch k {
					case "memory":
						*memory, err = parseBytes(v.Value)
					case "cpus":
						*cpus, err = parseCPUs(v.Value)
					default:
						unsupported("deploy.resources."+kind+"."+k, "is not supported")
					}
					if err != nil {
						return fmt.Errorf("resources.limits.%s: %w", k, err)
					}
				}
			}
		case "replicas":
			n, err := strconv.Atoi(v.Value)
			if err != nil || n < 0 {
				return fmt.Errorf("deploy.replicas: %q is not a number of replicas", v.Value)
			}
			switch {
			case n == 0:
				s.Off = true
			case n > 20:
				unsupported("deploy.replicas", "is more than 20: it runs 20")
				s.Replicas = 20
			default:
				s.Replicas = n
			}
		case "update_config":
			for k, v := range pairs(v) {
				switch {
				case k == "order" && (v.Value == StopFirst || v.Value == StartFirst):
					s.UpdateOrder = v.Value
				case k == "order":
					return fmt.Errorf("deploy.update_config.order: %q is neither stop-first nor start-first", v.Value)
				default:
					unsupported("deploy.update_config."+k, "is not supported")
				}
			}
		case "mode":
			if v.Value != "replicated" {
				unsupported("deploy.mode", "is not supported")
			}
		case "restart_policy":
			if s.Restart != "" {
				break // the service's own wins
			}
			policy, times := "", ""
			for k, v := range pairs(v) {
				switch k {
				case "condition":
					policy = v.Value
				case "max_attempts":
					times = v.Value
				}
			}
			if policy == "none" {
				policy = "no"
			}
			if policy == "no" || policy == "on-failure" {
				s.restartPolicy(policy, policy, times)
			}
			// DokForge restarts services itself.
		default:
			unsupported("deploy."+k, "is not supported")
		}
	}
	return nil
}

func loadDependsOn(n *yaml.Node) []Dependency {
	if n.Kind != yaml.MappingNode {
		var out []Dependency
		for _, name := range stringList(n) {
			out = append(out, Dependency{Service: name})
		}
		return out
	}
	var out []Dependency
	for name, v := range pairs(n) {
		d := Dependency{Service: name}
		for k, v := range pairs(v) {
			if k == "condition" {
				d.Condition = v.Value
			}
		}
		out = append(out, d)
	}
	return out
}

func healthDisabled(n *yaml.Node) bool {
	for k, v := range pairs(n) {
		if k == "disable" && truthy(v) {
			return true
		}
		if k == "test" && v.Kind == yaml.SequenceNode && len(v.Content) > 0 && v.Content[0].Value == "NONE" {
			return true
		}
	}
	return false
}

func loadEnvFiles(n *yaml.Node) ([]EnvFile, error) {
	var out []EnvFile
	add := func(v *yaml.Node) error {
		switch v.Kind {
		case yaml.ScalarNode:
			out = append(out, EnvFile{Path: v.Value, Required: true})
		case yaml.MappingNode:
			f := EnvFile{Required: true}
			for k, v := range pairs(v) {
				switch k {
				case "path":
					f.Path = v.Value
				case "required":
					f.Required = truthy(v)
				}
			}
			out = append(out, f)
		default:
			return errors.New("must be a path or a list of them")
		}
		return nil
	}
	if n.Kind == yaml.SequenceNode {
		for _, v := range n.Content {
			if err := add(v); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	return out, add(n)
}

var portRe = regexp.MustCompile(`^(?:(?:\[?([0-9a-fA-F.:]+?)\]?:)?([0-9]+(?:-[0-9]+)?):)?([0-9]+(?:-[0-9]+)?)(?:/(tcp|udp))?$`)

func loadPorts(n *yaml.Node, unsupported func(key, why string)) ([]Port, error) {
	if n.Kind != yaml.SequenceNode {
		return nil, errors.New("must be a list")
	}
	var out []Port
	for _, v := range n.Content {
		var p Port
		var spec string
		switch v.Kind {
		case yaml.ScalarNode:
			spec = v.Value
			m := portRe.FindStringSubmatch(v.Value)
			if m == nil {
				return nil, fmt.Errorf("%q is not a port", v.Value)
			}
			if strings.Contains(m[2], "-") || strings.Contains(m[3], "-") {
				unsupported("ports "+spec, "is not supported: publish ports one at a time")
				continue
			}
			p.HostIP, p.Protocol = m[1], m[4]
			p.Container, _ = strconv.Atoi(m[3])
			if m[2] != "" {
				p.Host, _ = strconv.Atoi(m[2])
			}
		case yaml.MappingNode:
			for k, v := range pairs(v) {
				switch k {
				case "target":
					p.Container, _ = strconv.Atoi(v.Value)
				case "published":
					p.Host, _ = strconv.Atoi(v.Value)
				case "protocol":
					p.Protocol = v.Value
				case "host_ip":
					p.HostIP = v.Value
				}
			}
			spec = fmt.Sprintf("%d:%d", p.Host, p.Container)
		default:
			return nil, errors.New("must be a list of ports")
		}
		if p.Container == 0 {
			return nil, fmt.Errorf("%q has no container port", spec)
		}
		if p.Host == 0 {
			unsupported("ports "+spec, "is not published: give it a host port; other services reach it by name without one")
			continue
		}
		out = append(out, p)
	}
	return out, nil
}

func loadMounts(n *yaml.Node) ([]Mount, error) {
	if n.Kind != yaml.SequenceNode {
		return nil, errors.New("must be a list")
	}
	var out []Mount
	for _, v := range n.Content {
		var m Mount
		switch v.Kind {
		case yaml.ScalarNode:
			parts := strings.Split(v.Value, ":")
			switch len(parts) {
			case 1:
				m.Target = parts[0]
			case 2, 3:
				m.Source, m.Target = parts[0], parts[1]
				if len(parts) == 3 {
					m.ReadOnly = slices.Contains(strings.Split(parts[2], ","), "ro")
				}
			default:
				return nil, fmt.Errorf("%q is not a volume", v.Value)
			}
			m.Kind = "volume"
			if strings.HasPrefix(m.Source, ".") || strings.HasPrefix(m.Source, "/") || strings.HasPrefix(m.Source, "~") {
				m.Kind = "bind"
			}
		case yaml.MappingNode:
			m.Kind = "volume"
			for k, v := range pairs(v) {
				switch k {
				case "type":
					m.Kind = v.Value
				case "source":
					m.Source = v.Value
				case "target":
					m.Target = v.Value
				case "read_only":
					m.ReadOnly = truthy(v)
				}
			}
		default:
			return nil, errors.New("must be a list of volumes")
		}
		if m.Target == "" {
			return nil, fmt.Errorf("a volume has no target")
		}
		out = append(out, m)
	}
	return out, nil
}

func loadTopConfigs(n *yaml.Node, f *File) {
	f.Configs = map[string]Config{}
	for name, spec := range pairs(n) {
		var c Config
		if spec.Kind == yaml.MappingNode {
			for k, v := range pairs(spec) {
				switch k {
				case "file":
					c.File = v.Value
				case "content":
					content := v.Value
					c.Content = &content
				}
			}
		}
		f.Configs[name] = c
	}
}

// loadConfigRefs reads a service's configs: names, or mappings with a source
// and a target.
func loadConfigRefs(n *yaml.Node, unsupported func(key, why string)) ([]ConfigRef, error) {
	if n.Kind != yaml.SequenceNode {
		return nil, errors.New("must be a list")
	}
	var out []ConfigRef
	for _, v := range n.Content {
		var c ConfigRef
		switch v.Kind {
		case yaml.ScalarNode:
			c.Source = v.Value
		case yaml.MappingNode:
			for k, v := range pairs(v) {
				switch k {
				case "source":
					c.Source = v.Value
				case "target":
					c.Target = v.Value
				case "mode", "uid", "gid":
					unsupported("configs."+k, "is not supported: everyone in the container can read its config files")
				}
			}
		default:
			return nil, errors.New("must be names or mappings")
		}
		if c.Source == "" {
			return nil, errors.New("a config has no source")
		}
		if !strings.HasPrefix(c.Target, "/") {
			c.Target = "/" + cmp.Or(c.Target, c.Source)
		}
		out = append(out, c)
	}
	return out, nil
}

// loadMap reads a mapping or a list of KEY=VALUE. A key without a value is
// reported through bare.
func loadMap(n *yaml.Node, out map[string]string, bare func(key string)) error {
	switch n.Kind {
	case yaml.MappingNode:
		for k, v := range pairs(n) {
			if v.Kind == yaml.ScalarNode && v.Tag == "!!null" {
				bare(k)
				continue
			}
			if v.Kind != yaml.ScalarNode {
				return fmt.Errorf("%s must be a single value", k)
			}
			out[k] = v.Value
		}
	case yaml.SequenceNode:
		for _, v := range n.Content {
			k, val, ok := strings.Cut(v.Value, "=")
			if !ok {
				bare(k)
				continue
			}
			out[k] = val
		}
	default:
		return errors.New("must be a mapping or a list of KEY=VALUE")
	}
	return nil
}

func commandOf(n *yaml.Node) ([]string, error) {
	switch n.Kind {
	case yaml.ScalarNode:
		if n.Tag == "!!null" {
			return nil, nil
		}
		return splitWords(n.Value)
	case yaml.SequenceNode:
		return stringList(n), nil
	}
	return nil, errors.New("must be a string or a list")
}

// splitWords splits a command line as Compose does: on spaces, with quotes
// and backslashes, and no shell.
func splitWords(s string) ([]string, error) {
	var out []string
	var cur strings.Builder
	in, quote, escaped := false, rune(0), false
	for _, r := range s {
		switch {
		case escaped:
			cur.WriteRune(r)
			escaped, in = false, true
		case r == '\\' && quote != '\'':
			escaped = true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote, in = r, true
		case r == ' ' || r == '\t' || r == '\n':
			if in {
				out = append(out, cur.String())
				cur.Reset()
				in = false
			}
		default:
			cur.WriteRune(r)
			in = true
		}
	}
	if quote != 0 || escaped {
		return nil, fmt.Errorf("%q has an unclosed quote", s)
	}
	if in {
		out = append(out, cur.String())
	}
	return out, nil
}

func stringList(n *yaml.Node) []string {
	if n.Kind == yaml.ScalarNode {
		return []string{n.Value}
	}
	var out []string
	for _, v := range n.Content {
		out = append(out, v.Value)
	}
	return out
}

func truthy(n *yaml.Node) bool {
	v := strings.ToLower(n.Value)
	return v == "true" || v == "yes" || v == "1"
}

// pairs walks a mapping's keys and values in order, following aliases. A
// merge key (<<: *base) yields the merged mapping's pairs first, so the
// mapping's own keys override them.
func pairs(n *yaml.Node) func(func(string, *yaml.Node) bool) {
	return func(yield func(string, *yaml.Node) bool) {
		n = deref(n)
		if n == nil || n.Kind != yaml.MappingNode {
			return
		}
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value != "<<" {
				continue
			}
			merged := deref(n.Content[i+1])
			bases := []*yaml.Node{merged}
			if merged != nil && merged.Kind == yaml.SequenceNode {
				bases = merged.Content
			}
			for _, base := range bases {
				for k, v := range pairs(base) {
					if !yield(k, v) {
						return
					}
				}
			}
		}
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value == "<<" {
				continue
			}
			if !yield(n.Content[i].Value, deref(n.Content[i+1])) {
				return
			}
		}
	}
}

func deref(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	return n
}

var bytesRe = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)\s*([kmgt]?)i?b?$`)

// parseBytes reads a size such as 512m, 1g or 1073741824.
func parseBytes(s string) (int64, error) {
	m := bytesRe.FindStringSubmatch(strings.ToLower(strings.TrimSpace(s)))
	if m == nil {
		return 0, fmt.Errorf("%q is not a size", s)
	}
	n, _ := strconv.ParseFloat(m[1], 64)
	mult := map[string]float64{"": 1, "k": 1 << 10, "m": 1 << 20, "g": 1 << 30, "t": 1 << 40}[m[2]]
	return int64(n * mult), nil
}

func parseCPUs(s string) (int64, error) {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || f < 0 {
		return 0, fmt.Errorf("%q is not a number of CPUs", s)
	}
	return int64(f * 1000), nil
}

// interpolator replaces ${VAR} and the like in a document's values.
type interpolator struct {
	env     map[string]string
	missing map[string]bool
}

func (in *interpolator) node(n *yaml.Node) error {
	switch n.Kind {
	case yaml.DocumentNode, yaml.SequenceNode:
		for _, c := range n.Content {
			if err := in.node(c); err != nil {
				return err
			}
		}
	case yaml.MappingNode:
		for i := 1; i < len(n.Content); i += 2 {
			if err := in.node(n.Content[i]); err != nil {
				return err
			}
		}
	case yaml.ScalarNode:
		if !strings.Contains(n.Value, "$") {
			return nil
		}
		v, err := in.expand(n.Value)
		if err != nil {
			return err
		}
		n.Value = v
	}
	return nil
}

var varNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*`)

// ValidVariable reports whether a Compose file can name a variable so.
func ValidVariable(name string) bool { return name != "" && varNameRe.FindString(name) == name }

// expand interpolates one value: $$ is a dollar sign, $VAR and ${VAR} take
// the variable, and ${VAR:-default}, ${VAR-default}, ${VAR:?error},
// ${VAR?error}, ${VAR:+other} and ${VAR+other} work as in Compose.
func (in *interpolator) expand(s string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '$' {
			b.WriteByte(s[i])
			i++
			continue
		}
		rest := s[i+1:]
		switch {
		case strings.HasPrefix(rest, "$"):
			b.WriteByte('$')
			i += 2
		case strings.HasPrefix(rest, "{{"):
			// A DokForge reference, ${{service.KEY}}: kept whole.
			end := strings.Index(rest, "}}")
			if end < 0 {
				return "", fmt.Errorf("%q has an unclosed ${{", s)
			}
			b.WriteString(s[i : i+1+end+2])
			i += 1 + end + 2
		case strings.HasPrefix(rest, "{"):
			end := closingBrace(rest)
			if end < 0 {
				return "", fmt.Errorf("%q has an unclosed ${", s)
			}
			v, err := in.braced(rest[1:end])
			if err != nil {
				return "", err
			}
			b.WriteString(v)
			i += 1 + end + 1
		default:
			name := varNameRe.FindString(rest)
			if name == "" {
				b.WriteByte('$')
				i++
				continue
			}
			v, _ := in.lookup(name, true)
			b.WriteString(v)
			i += 1 + len(name)
		}
	}
	return b.String(), nil
}

// closingBrace finds the } that closes the { at the start of s, allowing
// nested ${...} in defaults.
func closingBrace(s string) int {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func (in *interpolator) braced(expr string) (string, error) {
	name := varNameRe.FindString(expr)
	if name == "" {
		return "", fmt.Errorf("${%s} is not a variable", expr)
	}
	op := expr[len(name):]
	if op == "" {
		v, _ := in.lookup(name, true)
		return v, nil
	}
	v, set := in.lookup(name, false)
	for _, o := range []string{":-", ":?", ":+", "-", "?", "+"} {
		arg, ok := strings.CutPrefix(op, o)
		if !ok {
			continue
		}
		emptyCounts := strings.HasPrefix(o, ":")
		present := set && (!emptyCounts || v != "")
		arg, err := in.expand(arg)
		if err != nil {
			return "", err
		}
		switch o[len(o)-1] {
		case '-':
			if present {
				return v, nil
			}
			return arg, nil
		case '?':
			if present {
				return v, nil
			}
			if arg == "" {
				arg = "is required"
			}
			return "", fmt.Errorf("variable %s %s", name, arg)
		case '+':
			if present {
				return arg, nil
			}
			return "", nil
		}
	}
	return "", fmt.Errorf("${%s} is not a variable expression Compose knows", expr)
}

func (in *interpolator) lookup(name string, warn bool) (string, bool) {
	v, ok := in.env[name]
	if !ok && warn {
		in.missing[name] = true
	}
	return v, ok
}

// ParseEnvFile reads KEY=VALUE lines, as in a .env file: blank lines and
// comments are skipped, "export " is allowed, and quotes around a value are
// removed.
func ParseEnvFile(content []byte) (map[string]string, error) {
	out := map[string]string{}
	for i, line := range strings.Split(string(content), "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		if !ok || !varNameRe.MatchString(k) || varNameRe.FindString(k) != k {
			return nil, fmt.Errorf("line %d is not KEY=VALUE", i+1)
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\'') {
			v = v[1 : len(v)-1]
		} else if j := strings.Index(v, " #"); j >= 0 {
			v = strings.TrimSpace(v[:j])
		}
		out[k] = v
	}
	return out, nil
}
