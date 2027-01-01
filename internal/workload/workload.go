// Package workload defines a workload spec, the container a node should run,
// as dokd stores it and dok-agent applies it. See
// docs/adr/0003-running-workloads-with-docker.md.
package workload

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
)

// Spec is one workload.
type Spec struct {
	Name    string   `json:"name"`
	Image   string   `json:"image"`
	Command []string `json:"command,omitempty"`
	// Entrypoint replaces the image's, with Command as its arguments, and
	// User is who the container runs as, user[:group]. Empty means the
	// image's own. See docs/adr/0077-entrypoint-user-and-shared-volumes.md.
	Entrypoint  []string          `json:"entrypoint,omitempty"`
	User        string            `json:"user,omitempty"`
	Container   *Container        `json:"container,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	Ports       []Port            `json:"ports,omitempty"`
	Volumes     []Volume          `json:"volumes,omitempty"`
	MemoryBytes int64             `json:"memory_bytes,omitempty"`
	CPUMillis   int64             `json:"cpu_millis,omitempty"`
	// MemoryReserved and CPUReserved are kept for the workload when its
	// server is short of either. See docs/adr/0059-sensible-limits.md.
	MemoryReserved int64 `json:"memory_reserved_bytes,omitempty"`
	CPUReserved    int64 `json:"cpu_reserved_millis,omitempty"`
	// Health decides when a new container may take traffic. Nil means the
	// defaults in docs/adr/0006-health-gated-deploys-and-rollback.md.
	Health *HealthCheck `json:"health,omitempty"`
	// PreDeploy is a command run before a new version rolls out, such as a
	// database migration. Nil means none. See
	// docs/adr/0048-pre-deploy-command.md.
	PreDeploy *PreDeploy `json:"pre_deploy,omitempty"`
	// Files are written into the container before it starts. See
	// docs/adr/0056-config-files.md.
	Files []File `json:"files,omitempty"`
	// Digest is the version of Image that was the newest when DokForge last
	// looked it up, as sha256:<hex>. Empty means whichever version of it the
	// server has. See docs/adr/0067-deploy-links.md.
	Digest string `json:"digest,omitempty"`
	// Once has the workload run once per deploy and stop, rather than be kept
	// running, and WaitFor names the services of its environment whose latest
	// deploy must have ended well before a new version of it starts. See
	// docs/adr/0078-services-that-run-once.md.
	Once    *Once    `json:"once,omitempty"`
	WaitFor []string `json:"wait_for,omitempty"`
	// StopFirst has the old container stop before the new one starts, for a
	// program of which two must never run at once. StopsFirst says whether
	// that is so. See docs/adr/0116-stop-first-services.md.
	StopFirst bool `json:"stop_first,omitempty"`
	// Site is set for a website made of files only, which the edge proxy
	// serves without a container.
	Site *Site `json:"site,omitempty"`
	// Trace has what the workload does for each request recorded.
	Trace *Trace `json:"trace,omitempty"`
	// Restarted is the number of the deploy that last restarted it. Nothing
	// else of the spec changes in a restart, and only another spec gets new
	// containers. DokForge sets it. See docs/adr/0134-a-restart-restarts.md.
	Restarted int `json:"restarted,omitempty"`
}

// StopsFirst reports whether a new version starts only once the old one has
// stopped: where it was asked for, and where two could not run side by side,
// as they would share host ports or files.
func (s Spec) StopsFirst() bool { return s.StopFirst || len(s.Ports) > 0 || len(s.Volumes) > 0 }

// Once is how a workload that runs once per deploy does.
type Once struct {
	// Retries is how many times it is started again after it failed.
	Retries int `json:"retries,omitempty"`
	// TimeoutSeconds is how long it may take, retries included; 0 means
	// DefaultOnceTimeout.
	TimeoutSeconds int `json:"timeout_seconds,omitempty"`
}

// How long a workload that runs once may take, and how often it is tried.
const (
	DefaultOnceTimeout = 3600
	MaxOnceTimeout     = 24 * 3600
	MaxOnceRetries     = 20
)

// OnceTimeout is how long a workload that runs once may take.
func (s Spec) OnceTimeout() time.Duration {
	if s.Once == nil || s.Once.TimeoutSeconds == 0 {
		return DefaultOnceTimeout * time.Second
	}
	return time.Duration(s.Once.TimeoutSeconds) * time.Second
}

// PinnedImage is the image with its exact version, if DokForge knows it.
func (s Spec) PinnedImage() string {
	if s.Digest == "" || s.Image == "" || strings.Contains(s.Image, "@") {
		return s.Image
	}
	return NormalizeImage(s.Image) + "@" + s.Digest
}

var digestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// File is a file in the container whose content is the value of a variable.
// The container does not get that variable itself.
type File struct {
	Path     string `json:"path"`
	Variable string `json:"variable"`
}

// FileVariable is the name of a variable for a file's content when nobody
// gave one: FILE_ETC_APP_CONF for /etc/app.conf.
func FileVariable(path string) string {
	name := strings.Trim(notVariableRe.ReplaceAllString(strings.ToUpper(path), "_"), "_")
	return "FILE_" + name
}

// ContainerEnv is the variables the container gets: all but the contents of
// its files.
func (s Spec) ContainerEnv() map[string]string {
	if len(s.Files) == 0 {
		return s.Env
	}
	env := maps.Clone(s.Env)
	for _, f := range s.Files {
		delete(env, f.Variable)
	}
	return env
}

// MissingFile returns an error naming a file whose content is not set, as
// that of a secret is not in a copied environment.
func (s Spec) MissingFile() error {
	for _, f := range s.Files {
		if _, ok := s.Env[f.Variable]; !ok {
			return fmt.Errorf("the file %s has no content yet: set the variable or secret %s", f.Path, f.Variable)
		}
	}
	return nil
}

// PreDeploy is a command run in a container of its own, once per deploy,
// before the new version takes traffic.
type PreDeploy struct {
	// Command is read like a cron job's: run directly when it is a program
	// and its arguments, and by a shell when it uses shell syntax.
	Command string `json:"command"`
	// TimeoutSeconds is how long the command may run; 0 means
	// DefaultPreDeployTimeout.
	TimeoutSeconds int `json:"timeout_seconds,omitempty"`
}

// How long a pre-deploy command may run.
const (
	DefaultPreDeployTimeout = 600
	MaxPreDeployTimeout     = 3600
	maxPreDeployCommand     = 4096
)

// HealthCheck is how the agent probes a new container.
type HealthCheck struct {
	// Path is the HTTP path to GET; empty means a TCP connect.
	Path string `json:"path,omitempty"`
	// Port is the container port; 0 means the route's port or the first
	// published container port.
	Port int `json:"port,omitempty"`
	// TimeoutSeconds is how long a new container has to pass; 0 means
	// DefaultHealthTimeout.
	TimeoutSeconds int `json:"timeout_seconds,omitempty"`
	// NoRestart leaves a container that stops answering or keeps crashing
	// alone, where DokForge would restart or pause it.
	NoRestart bool `json:"no_restart,omitempty"`
}

// DefaultHealthTimeout is how long a new container has to pass its health
// check when the spec does not say.
const DefaultHealthTimeout = 60

// maxHealthTimeout bounds a health check, which holds up the node's reconcile
// pass while it runs.
const maxHealthTimeout = 600

// Port publishes a container port on the host.
type Port struct {
	HostPort      int    `json:"host_port"`
	ContainerPort int    `json:"container_port"`
	Protocol      string `json:"protocol,omitempty"` // "tcp" (default) or "udp"
	HostIP        string `json:"host_ip,omitempty"`  // empty means all addresses
}

// Volume mounts a named volume.
type Volume struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	ReadOnly bool   `json:"read_only,omitempty"`
}

// Limits keep one bad request from producing an unwieldy container.
const (
	maxPorts      = 64
	maxVolumes    = 32
	maxEnv        = 512
	maxCommand    = 256
	minMemory     = 6 << 20 // Docker refuses less
	maxCPUMillis  = 1_000_000
	maxImageBytes = 512
	maxFiles      = 32
	maxWaitFor    = 32
	// MaxFileBytes is how much a workload's files may hold together: the
	// agent gets them with the rest of its desired state.
	MaxFileBytes = 512 << 10
)

var (
	nameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	// notVariableRe matches what a variable's name leaves out of a path.
	notVariableRe = regexp.MustCompile(`[^A-Z0-9]+`)
	userRe        = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,63}(:[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,63})?$`)
	volumeRe      = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
)

// Validate checks a spec on its own. ValidateSet checks a node's workloads
// together.
func (s Spec) Validate() error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if !nameRe.MatchString(s.Name) {
		add("name %q must be lowercase letters, digits and dashes, at most 63 characters", s.Name)
	}
	if s.Image == "" || len(s.Image) > maxImageBytes || strings.ContainsAny(s.Image, " \t\r\n") {
		add("image %q is not a valid image reference", s.Image)
	}
	if s.Digest != "" && !digestRe.MatchString(s.Digest) {
		add("digest %q must be sha256: and 64 hex digits", s.Digest)
	}
	if len(s.Command) > maxCommand {
		add("command has more than %d arguments", maxCommand)
	}
	for _, arg := range s.Command {
		if strings.ContainsRune(arg, 0) {
			add("command contains a NUL byte")
			break
		}
	}
	if len(s.Entrypoint) > maxCommand {
		add("entrypoint has more than %d arguments", maxCommand)
	}
	if slices.ContainsFunc(s.Entrypoint, func(arg string) bool { return strings.ContainsRune(arg, 0) }) {
		add("entrypoint contains a NUL byte")
	}
	if len(s.Entrypoint) > 0 && s.Entrypoint[0] == "" {
		add("entrypoint names no program")
	}
	if s.User != "" && !userRe.MatchString(s.User) {
		add("user %q must be a name or number, with :group after it if it needs one", s.User)
	}
	s.Container.validate(add)
	if len(s.Env) > maxEnv {
		add("more than %d environment variables", maxEnv)
	}
	for k, v := range s.Env {
		if k == "" || strings.ContainsAny(k, "=\x00") || strings.ContainsRune(v, 0) {
			add("environment variable %q is not valid", k)
		}
	}
	if len(s.Ports) > maxPorts {
		add("more than %d ports", maxPorts)
	}
	for _, p := range s.Ports {
		if p.HostPort < 1 || p.HostPort > 65535 || p.ContainerPort < 1 || p.ContainerPort > 65535 {
			add("port %d:%d is out of range", p.HostPort, p.ContainerPort)
		}
		if p.Protocol != "" && p.Protocol != "tcp" && p.Protocol != "udp" {
			add("port protocol %q must be tcp or udp", p.Protocol)
		}
		if p.HostIP != "" && net.ParseIP(p.HostIP) == nil {
			add("host IP %q is not an IP address", p.HostIP)
		}
	}
	if len(s.Volumes) > maxVolumes {
		add("more than %d volumes", maxVolumes)
	}
	paths := map[string]bool{}
	for _, v := range s.Volumes {
		if !volumeRe.MatchString(v.Name) {
			add("volume name %q is not valid", v.Name)
		}
		if !strings.HasPrefix(v.Path, "/") || path.Clean(v.Path) != v.Path || v.Path == "/" {
			add("volume path %q must be a clean absolute path other than /", v.Path)
		}
		if paths[v.Path] {
			add("two volumes are mounted at %s", v.Path)
		}
		paths[v.Path] = true
	}
	if len(s.Files) > maxFiles {
		add("more than %d files", maxFiles)
	}
	total := 0
	for _, f := range s.Files {
		if !strings.HasPrefix(f.Path, "/") || path.Clean(f.Path) != f.Path || f.Path == "/" || len(f.Path) > 1024 || strings.ContainsFunc(f.Path, unicode.IsControl) {
			add("file path %q must be a clean absolute path, such as /etc/app/config.yml", f.Path)
		}
		for _, dir := range []string{"/proc", "/sys", "/dev"} {
			if f.Path == dir || strings.HasPrefix(f.Path, dir+"/") {
				add("file %s: %s belongs to the system", f.Path, dir)
			}
		}
		if f.Variable == "" || strings.ContainsAny(f.Variable, "=\x00") {
			add("file %s needs the name of the variable that holds its content", f.Path)
		}
		if paths[f.Path] {
			add("%s is used twice, by a file and another file or a volume", f.Path)
		}
		for _, v := range s.Volumes {
			if v.ReadOnly && strings.HasPrefix(f.Path, v.Path+"/") {
				add("file %s is inside the read-only volume at %s", f.Path, v.Path)
			}
		}
		paths[f.Path] = true
		total += len(s.Env[f.Variable])
	}
	if total > MaxFileBytes {
		add("files hold more than %d KiB together", MaxFileBytes>>10)
	}
	if s.MemoryBytes != 0 && s.MemoryBytes < minMemory {
		add("memory limit must be at least 6 MiB")
	}
	if s.MemoryBytes < 0 || s.CPUMillis < 0 || s.CPUMillis > maxCPUMillis {
		add("resource limits are out of range")
	}
	if s.MemoryReserved != 0 && s.MemoryReserved < minMemory {
		add("reserved memory must be at least 6 MiB")
	}
	if s.MemoryReserved < 0 || s.CPUReserved < 0 || s.CPUReserved > maxCPUMillis {
		add("reserved memory or CPU is out of range")
	}
	if s.MemoryBytes > 0 && s.MemoryReserved > s.MemoryBytes {
		add("more memory is reserved than the memory limit allows")
	}
	if s.CPUMillis > 0 && s.CPUReserved > s.CPUMillis {
		add("more CPU is reserved than the CPU limit allows")
	}
	if h := s.Health; h != nil {
		if h.Path != "" && (!strings.HasPrefix(h.Path, "/") || len(h.Path) > 1024 || strings.ContainsAny(h.Path, " \t\r\n\x00")) {
			add("health check path %q must start with / and contain no spaces", h.Path)
		}
		if h.Port < 0 || h.Port > 65535 {
			add("health check port %d is out of range", h.Port)
		}
		if h.TimeoutSeconds < 0 || h.TimeoutSeconds > maxHealthTimeout {
			add("health check timeout must be between 1 and %d seconds", maxHealthTimeout)
		}
	}
	if p := s.PreDeploy; p != nil {
		if strings.TrimSpace(p.Command) == "" || len(p.Command) > maxPreDeployCommand || strings.ContainsRune(p.Command, 0) {
			add("pre-deploy command must be 1 to %d characters", maxPreDeployCommand)
		}
		if p.TimeoutSeconds < 0 || p.TimeoutSeconds > MaxPreDeployTimeout {
			add("pre-deploy timeout must be between 1 and %d seconds", MaxPreDeployTimeout)
		}
	}
	if o := s.Once; o != nil {
		if s.Trace != nil {
			add("a service that runs once answers no requests to follow")
		}
		if o.Retries < 0 || o.Retries > MaxOnceRetries {
			add("a service that runs once is tried again at most %d times", MaxOnceRetries)
		}
		if o.TimeoutSeconds < 0 || o.TimeoutSeconds > MaxOnceTimeout {
			add("a service that runs once may take between 1 second and %d hours", MaxOnceTimeout/3600)
		}
		if len(s.Ports) > 0 {
			add("a service that runs once publishes no server ports: it stops before anyone can use them")
		}
		if s.PreDeploy != nil {
			add("a service that runs once takes no pre-deploy command: it is one itself")
		}
	}
	s.validateSite(add)
	s.Trace.validate(add)
	if len(s.WaitFor) > maxWaitFor {
		add("it waits for more than %d services", maxWaitFor)
	}
	for i, name := range s.WaitFor {
		switch {
		case !nameRe.MatchString(name):
			add("it cannot wait for %q, which is not the name of a service", name)
		case slices.Contains(s.WaitFor[:i], name):
			add("it waits for %s twice", name)
		}
	}
	return errors.Join(errs...)
}

// ValidateSet checks a node's workloads: each one, unique names, and no two
// binding the same host port.
func ValidateSet(specs []Spec) error {
	var errs []error
	names := map[string]bool{}
	type bind struct {
		ip    string
		port  int
		proto string
	}
	var binds []bind
	for _, s := range specs {
		if err := s.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("workload %s: %w", s.Name, err))
		}
		if names[s.Name] {
			errs = append(errs, fmt.Errorf("workload name %s is used twice", s.Name))
		}
		names[s.Name] = true
		for _, p := range s.Ports {
			b := bind{ip: p.HostIP, port: p.HostPort, proto: protocol(p.Protocol)}
			for _, o := range binds {
				// An empty IP binds every address, so it clashes with any IP.
				if o.port == b.port && o.proto == b.proto && (o.ip == b.ip || o.ip == "" || b.ip == "") {
					errs = append(errs, fmt.Errorf("host port %d/%s is used twice", b.port, b.proto))
				}
			}
			binds = append(binds, b)
		}
	}
	return errors.Join(errs...)
}

func protocol(p string) string {
	if p == "" {
		return "tcp"
	}
	return p
}

// Normalized returns the spec with defaults filled in, so equal specs compare
// and hash equal.
func (s Spec) Normalized() Spec {
	out := s
	// The agent knows the version as part of the image.
	out.Image, out.Digest = NormalizeImage(s.PinnedImage()), ""
	if len(s.Command) == 0 {
		out.Command = nil
	}
	if len(s.Entrypoint) == 0 {
		out.Entrypoint = nil
	}
	if len(s.Env) == 0 {
		out.Env = nil
	}
	out.Container = s.Container.normalized()
	out.Ports = nil
	for _, p := range s.Ports {
		p.Protocol = protocol(p.Protocol)
		out.Ports = append(out.Ports, p)
	}
	out.Volumes = slices.Clone(s.Volumes)
	if len(out.Volumes) == 0 {
		out.Volumes = nil
	}
	out.Files = slices.Clone(s.Files)
	slices.SortFunc(out.Files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	if len(out.Files) == 0 {
		out.Files = nil
	}
	if s.Health != nil {
		h := *s.Health
		if h == (HealthCheck{}) {
			out.Health = nil
		} else {
			out.Health = &h
		}
	}
	if s.Once != nil {
		o := *s.Once
		if o.TimeoutSeconds == DefaultOnceTimeout {
			o.TimeoutSeconds = 0
		}
		out.Once = &o
	}
	out.Site = s.Site.Resolved()
	out.Trace = s.Trace.normalized()
	out.WaitFor = slices.Clone(s.WaitFor)
	slices.Sort(out.WaitFor)
	if len(out.WaitFor) == 0 {
		out.WaitFor = nil
	}
	if s.PreDeploy != nil {
		p := *s.PreDeploy
		p.Command = strings.TrimSpace(p.Command)
		if p == (PreDeploy{}) {
			out.PreDeploy = nil
		} else {
			out.PreDeploy = &p
		}
	}
	return out
}

// Hash identifies a spec. It is the SHA-256 of the normalized spec as JSON,
// which sorts map keys, so it does not depend on the agent's version. The
// pre-deploy command is left out, whom the workload waits for, whether the old
// container stops first, and what to do with one that stops answering: they
// change nothing about the containers that serve, so changing them replaces
// none.
func (s Spec) Hash() string {
	hashed := s.Normalized()
	hashed.PreDeploy, hashed.WaitFor, hashed.StopFirst = nil, nil, false
	if hashed.Health != nil {
		hashed.Health.NoRestart = false // Normalized made a copy
		if *hashed.Health == (HealthCheck{}) {
			hashed.Health = nil
		}
	}
	raw, err := json.Marshal(hashed)
	if err != nil {
		panic("workload: marshal spec: " + err.Error()) // only plain types
	}
	sum := sha256.Sum256(append([]byte("dokforge.workload.v1\n"), raw...))
	return hex.EncodeToString(sum[:])
}

// JobEntrypoint is the entrypoint of a command run beside the service, as a
// cron job is, or nil for the image's own. One that is a script of its own,
// sh -c '...', would run the service instead of the command.
func (s Spec) JobEntrypoint() []string {
	if len(s.Entrypoint) > 2 && strings.HasSuffix(s.Entrypoint[0], "sh") && slices.ContainsFunc(s.Entrypoint[1:len(s.Entrypoint)-1], func(arg string) bool {
		return len(arg) > 1 && arg[0] == '-' && arg[1] != '-' && strings.HasSuffix(arg, "c")
	}) {
		return nil
	}
	return s.Entrypoint
}

// HealthTimeout is how long a new container has to pass its health check.
func (s Spec) HealthTimeout() int {
	if s.Health != nil && s.Health.TimeoutSeconds > 0 {
		return s.Health.TimeoutSeconds
	}
	return DefaultHealthTimeout
}

// LeftAlone reports whether the agent leaves the workload to Docker when it
// stops answering or keeps crashing.
func (s Spec) LeftAlone() bool { return s.Health != nil && s.Health.NoRestart }

// PreDeployTimeout is how long the pre-deploy command may run.
func (s Spec) PreDeployTimeout() int {
	if s.PreDeploy != nil && s.PreDeploy.TimeoutSeconds > 0 {
		return s.PreDeploy.TimeoutSeconds
	}
	return DefaultPreDeployTimeout
}

// NormalizeImage adds ":latest" to a reference with neither tag nor digest.
// Docker would otherwise pull every tag of the repository.
func NormalizeImage(ref string) string {
	if strings.Contains(ref, "@") {
		return ref
	}
	last := ref[strings.LastIndex(ref, "/")+1:]
	if strings.Contains(last, ":") {
		return ref
	}
	return ref + ":latest"
}

// ImageRepository is an image without its tag and digest.
func ImageRepository(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		ref = ref[:i]
	}
	return ref
}

// DockerVolumeName is the Docker volume backing a workload volume. The prefix
// keeps workloads away from volumes DokForge did not create.
func DockerVolumeName(name string) string {
	if "dokforge-"+name == ProxyVolume {
		// The volume "data" of a project called "proxy". A dot is in no
		// name people can give.
		return "dokforge-app." + name
	}
	return "dokforge-" + name
}

// ProxyVolume is the Docker volume with the edge proxy's certificates and
// their keys. No service gets it.
const ProxyVolume = "dokforge-proxy-data"

// Proto converts a spec for the desired-state document.
func (s Spec) Proto() *agentv1.Workload {
	w := &agentv1.Workload{
		Name:        s.Name,
		Image:       s.PinnedImage(),
		Command:     slices.Clone(s.Command),
		Entrypoint:  slices.Clone(s.Entrypoint),
		User:        s.User,
		Container:   s.Container.toProto(),
		MemoryBytes: s.MemoryBytes,
		CpuMillis:   s.CPUMillis,

		MemoryReservedBytes: s.MemoryReserved,
		CpuReservedMillis:   s.CPUReserved,

		StopFirst: s.StopFirst,
		Restarted: uint32(s.Restarted),
		Site:      s.Site.toProto(),
		Trace:     s.Trace.toProto(),
	}
	if len(s.Env) > 0 {
		w.Env = make(map[string]string, len(s.Env))
		for k, v := range s.Env {
			w.Env[k] = v
		}
	}
	for _, p := range s.Ports {
		proto := agentv1.Protocol_PROTOCOL_TCP
		if p.Protocol == "udp" {
			proto = agentv1.Protocol_PROTOCOL_UDP
		}
		w.Ports = append(w.Ports, &agentv1.PortMapping{
			HostPort:      uint32(p.HostPort),
			ContainerPort: uint32(p.ContainerPort),
			Protocol:      proto,
			HostIp:        p.HostIP,
		})
	}
	for _, v := range s.Volumes {
		w.Volumes = append(w.Volumes, &agentv1.VolumeMount{Name: v.Name, Path: v.Path, ReadOnly: v.ReadOnly})
	}
	for _, f := range s.Files {
		w.Files = append(w.Files, &agentv1.ConfigFile{Path: f.Path, Variable: f.Variable})
	}
	if h := s.Health; h != nil {
		w.Health = &agentv1.HealthCheck{Path: h.Path, Port: uint32(h.Port), TimeoutSeconds: uint32(h.TimeoutSeconds), NoRestart: h.NoRestart}
	}
	if p := s.PreDeploy; p != nil {
		w.PreDeploy = &agentv1.PreDeploy{Command: p.Command, TimeoutSeconds: uint32(p.TimeoutSeconds)}
	}
	if o := s.Once; o != nil {
		w.Once = &agentv1.Once{Retries: uint32(o.Retries), TimeoutSeconds: uint32(o.TimeoutSeconds)}
	}
	return w
}

// FromProto converts a workload from a desired-state document.
func FromProto(w *agentv1.Workload) Spec {
	s := Spec{
		Name:        w.GetName(),
		Image:       w.GetImage(),
		Command:     slices.Clone(w.GetCommand()),
		Entrypoint:  slices.Clone(w.GetEntrypoint()),
		User:        w.GetUser(),
		Container:   containerFromProto(w.GetContainer()),
		MemoryBytes: w.GetMemoryBytes(),
		CPUMillis:   w.GetCpuMillis(),

		MemoryReserved: w.GetMemoryReservedBytes(),
		CPUReserved:    w.GetCpuReservedMillis(),

		StopFirst: w.GetStopFirst(),
		Restarted: int(w.GetRestarted()),
		Site:      siteFromProto(w.GetSite()),
		Trace:     traceFromProto(w.GetTrace()),
	}
	if len(w.GetEnv()) > 0 {
		s.Env = make(map[string]string, len(w.GetEnv()))
		for k, v := range w.GetEnv() {
			s.Env[k] = v
		}
	}
	for _, p := range w.GetPorts() {
		proto := "tcp"
		if p.GetProtocol() == agentv1.Protocol_PROTOCOL_UDP {
			proto = "udp"
		}
		s.Ports = append(s.Ports, Port{
			HostPort:      int(p.GetHostPort()),
			ContainerPort: int(p.GetContainerPort()),
			Protocol:      proto,
			HostIP:        p.GetHostIp(),
		})
	}
	for _, v := range w.GetVolumes() {
		s.Volumes = append(s.Volumes, Volume{Name: v.GetName(), Path: v.GetPath(), ReadOnly: v.GetReadOnly()})
	}
	for _, f := range w.GetFiles() {
		s.Files = append(s.Files, File{Path: f.GetPath(), Variable: f.GetVariable()})
	}
	if h := w.GetHealth(); h != nil {
		s.Health = &HealthCheck{Path: h.GetPath(), Port: int(h.GetPort()), TimeoutSeconds: int(h.GetTimeoutSeconds()), NoRestart: h.GetNoRestart()}
	}
	if p := w.GetPreDeploy(); p != nil {
		s.PreDeploy = &PreDeploy{Command: p.GetCommand(), TimeoutSeconds: int(p.GetTimeoutSeconds())}
	}
	if o := w.GetOnce(); o != nil {
		s.Once = &Once{Retries: int(o.GetRetries()), TimeoutSeconds: int(o.GetTimeoutSeconds())}
	}
	return s
}

// BuiltImageRegistry is the registry name of images DokForge builds. Nothing
// is served under this name: a node that lacks the image pulls it from the
// registry of the builder that made it and gives it this name. See
// docs/adr/0007-builds-from-git.md and docs/adr/0017-registry.md.
const BuiltImageRegistry = "dokforge.local"

// BuiltImage is the tag of a workload's build: unique to the build, so it pins
// the image as a digest would.
func BuiltImage(workloadName string, build int, commit string) string {
	if len(commit) > 12 {
		commit = commit[:12]
	}
	return fmt.Sprintf("%s/%s:b%d-%s", BuiltImageRegistry, workloadName, build, commit)
}

// IsBuiltImage reports whether ref names an image DokForge built.
func IsBuiltImage(ref string) bool { return strings.HasPrefix(ref, BuiltImageRegistry+"/") }
