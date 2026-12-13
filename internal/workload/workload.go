// Package workload defines a workload spec, the container a node should run,
// as slipd stores it and slip-agent applies it. See
// docs/adr/0003-running-workloads-with-docker.md.
package workload

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path"
	"regexp"
	"slices"
	"strings"

	agentv1 "github.com/Disdemon/Slipway/gen/go/slipway/agent/v1"
)

// Spec is one workload.
type Spec struct {
	Name        string            `json:"name"`
	Image       string            `json:"image"`
	Command     []string          `json:"command,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	Ports       []Port            `json:"ports,omitempty"`
	Volumes     []Volume          `json:"volumes,omitempty"`
	MemoryBytes int64             `json:"memory_bytes,omitempty"`
	CPUMillis   int64             `json:"cpu_millis,omitempty"`
	// Health decides when a new container may take traffic. Nil means the
	// defaults in docs/adr/0006-health-gated-deploys-and-rollback.md.
	Health *HealthCheck `json:"health,omitempty"`
	// PreDeploy is a command run before a new version rolls out, such as a
	// database migration. Nil means none. See
	// docs/adr/0048-pre-deploy-command.md.
	PreDeploy *PreDeploy `json:"pre_deploy,omitempty"`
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
)

var (
	nameRe   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	volumeRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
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
	if len(s.Command) > maxCommand {
		add("command has more than %d arguments", maxCommand)
	}
	for _, arg := range s.Command {
		if strings.ContainsRune(arg, 0) {
			add("command contains a NUL byte")
			break
		}
	}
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
	if s.MemoryBytes != 0 && s.MemoryBytes < minMemory {
		add("memory limit must be at least 6 MiB")
	}
	if s.MemoryBytes < 0 || s.CPUMillis < 0 || s.CPUMillis > maxCPUMillis {
		add("resource limits are out of range")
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
	out.Image = NormalizeImage(s.Image)
	if len(s.Command) == 0 {
		out.Command = nil
	}
	if len(s.Env) == 0 {
		out.Env = nil
	}
	out.Ports = nil
	for _, p := range s.Ports {
		p.Protocol = protocol(p.Protocol)
		out.Ports = append(out.Ports, p)
	}
	out.Volumes = slices.Clone(s.Volumes)
	if len(out.Volumes) == 0 {
		out.Volumes = nil
	}
	if s.Health != nil {
		h := *s.Health
		if h == (HealthCheck{}) {
			out.Health = nil
		} else {
			out.Health = &h
		}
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
// pre-deploy command is left out: it changes nothing about the containers
// that serve, so changing it replaces none.
func (s Spec) Hash() string {
	hashed := s.Normalized()
	hashed.PreDeploy = nil
	raw, err := json.Marshal(hashed)
	if err != nil {
		panic("workload: marshal spec: " + err.Error()) // only plain types
	}
	sum := sha256.Sum256(append([]byte("slipway.workload.v1\n"), raw...))
	return hex.EncodeToString(sum[:])
}

// HealthTimeout is how long a new container has to pass its health check.
func (s Spec) HealthTimeout() int {
	if s.Health != nil && s.Health.TimeoutSeconds > 0 {
		return s.Health.TimeoutSeconds
	}
	return DefaultHealthTimeout
}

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

// DockerVolumeName is the Docker volume backing a workload volume. The prefix
// keeps workloads away from volumes Slipway did not create.
func DockerVolumeName(name string) string { return "slipway-" + name }

// Proto converts a spec for the desired-state document.
func (s Spec) Proto() *agentv1.Workload {
	w := &agentv1.Workload{
		Name:        s.Name,
		Image:       s.Image,
		Command:     slices.Clone(s.Command),
		MemoryBytes: s.MemoryBytes,
		CpuMillis:   s.CPUMillis,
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
	if h := s.Health; h != nil {
		w.Health = &agentv1.HealthCheck{Path: h.Path, Port: uint32(h.Port), TimeoutSeconds: uint32(h.TimeoutSeconds)}
	}
	if p := s.PreDeploy; p != nil {
		w.PreDeploy = &agentv1.PreDeploy{Command: p.Command, TimeoutSeconds: uint32(p.TimeoutSeconds)}
	}
	return w
}

// FromProto converts a workload from a desired-state document.
func FromProto(w *agentv1.Workload) Spec {
	s := Spec{
		Name:        w.GetName(),
		Image:       w.GetImage(),
		Command:     slices.Clone(w.GetCommand()),
		MemoryBytes: w.GetMemoryBytes(),
		CPUMillis:   w.GetCpuMillis(),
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
	if h := w.GetHealth(); h != nil {
		s.Health = &HealthCheck{Path: h.GetPath(), Port: int(h.GetPort()), TimeoutSeconds: int(h.GetTimeoutSeconds())}
	}
	if p := w.GetPreDeploy(); p != nil {
		s.PreDeploy = &PreDeploy{Command: p.GetCommand(), TimeoutSeconds: int(p.GetTimeoutSeconds())}
	}
	return s
}

// BuiltImageRegistry is the registry name of images Slipway builds. Nothing
// is served under this name: a node that lacks the image pulls it from the
// registry of the builder that made it and gives it this name. See
// docs/adr/0007-builds-from-git.md and docs/adr/0017-registry.md.
const BuiltImageRegistry = "slipway.local"

// BuiltImage is the tag of a workload's build: unique to the build, so it pins
// the image as a digest would.
func BuiltImage(workloadName string, build int, commit string) string {
	if len(commit) > 12 {
		commit = commit[:12]
	}
	return fmt.Sprintf("%s/%s:b%d-%s", BuiltImageRegistry, workloadName, build, commit)
}

// IsBuiltImage reports whether ref names an image Slipway built.
func IsBuiltImage(ref string) bool { return strings.HasPrefix(ref, BuiltImageRegistry+"/") }
