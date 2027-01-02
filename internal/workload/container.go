package workload

import (
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
)

// Container is what few images need of their container beyond the rest of the
// spec. None of it gives the container more rights than Docker's defaults do,
// and it can take some away. See docs/adr/0080-container-settings.md.
type Container struct {
	// WorkDir is the folder the program starts in, instead of the image's.
	WorkDir string `json:"work_dir,omitempty"`
	// Hostname is what the container calls itself. Other services do not
	// find it by that name.
	Hostname string `json:"hostname,omitempty"`
	// Hosts are names only the container knows, with the address of each:
	// an IP address, or HostGateway for its server.
	Hosts map[string]string `json:"hosts,omitempty"`
	// Limits are the kernel's limits of a process, such as nofile, the
	// files it may have open.
	Limits map[string]Limit `json:"limits,omitempty"`
	// NoNewPrivileges keeps the container's programs from gaining rights
	// they did not start with, such as with sudo.
	NoNewPrivileges bool `json:"no_new_privileges,omitempty"`
	// DropCapabilities are rights taken from the container, or ALL, and
	// KeepCapabilities the ones it keeps then.
	DropCapabilities []string `json:"drop_capabilities,omitempty"`
	KeepCapabilities []string `json:"keep_capabilities,omitempty"`
}

// Limit is one of a process's limits: Soft counts, and the process may raise
// it up to Hard. -1 is none.
type Limit struct {
	Soft int64 `json:"soft"`
	Hard int64 `json:"hard"`
}

func (l Limit) String() string {
	if l.Soft == l.Hard {
		return strconv.FormatInt(l.Soft, 10)
	}
	return strconv.FormatInt(l.Soft, 10) + ":" + strconv.FormatInt(l.Hard, 10)
}

// ParseLimit reads 65536, or 1024:65536 as soft:hard.
func ParseLimit(s string) (Limit, error) {
	soft, hard, two := strings.Cut(strings.TrimSpace(s), ":")
	if !two {
		hard = soft
	}
	a, err := strconv.ParseInt(soft, 10, 64)
	b, err2 := strconv.ParseInt(hard, 10, 64)
	if err != nil || err2 != nil {
		return Limit{}, fmt.Errorf("limit %q must be a number, or two as soft:hard", s)
	}
	return Limit{Soft: a, Hard: b}, nil
}

// HostGateway stands for the address of the container's own server.
const HostGateway = "host-gateway"

// defaultCapabilities are those Docker gives a container that asks for none.
var defaultCapabilities = []string{"AUDIT_WRITE", "CHOWN", "DAC_OVERRIDE", "FOWNER", "FSETID", "KILL", "MKNOD",
	"NET_BIND_SERVICE", "NET_RAW", "SETFCAP", "SETGID", "SETPCAP", "SETUID", "SYS_CHROOT"}

// DefaultCapability reports whether every container has a capability, spelled
// with or without CAP_.
func DefaultCapability(name string) bool {
	return slices.Contains(defaultCapabilities, capability(name))
}

func capability(name string) string {
	return strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(name)), "CAP_")
}

// limitNames are the limits an app may set. Those that let it run before
// others, rtprio and nice, are not among them.
var limitNames = []string{"core", "fsize", "memlock", "nofile", "nproc", "stack"}

// KnownLimit reports whether an app may set a limit.
func KnownLimit(name string) bool { return slices.Contains(limitNames, name) }

var hostnameRe = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)*$`)

// normalized is the settings in one form, nil when there are none.
func (c *Container) normalized() *Container {
	if c == nil {
		return nil
	}
	out := Container{WorkDir: c.WorkDir, Hostname: c.Hostname, NoNewPrivileges: c.NoNewPrivileges}
	if out.WorkDir != "" {
		out.WorkDir = path.Clean(out.WorkDir)
	}
	if len(c.Hosts) > 0 {
		out.Hosts = map[string]string{}
		for name, addr := range c.Hosts {
			out.Hosts[strings.ToLower(name)] = addr
		}
	}
	if len(c.Limits) > 0 {
		out.Limits = maps.Clone(c.Limits)
	}
	caps := func(in []string) []string {
		var all []string
		for _, name := range in {
			all = append(all, capability(name))
		}
		slices.Sort(all)
		return slices.Compact(all)
	}
	out.DropCapabilities, out.KeepCapabilities = caps(c.DropCapabilities), caps(c.KeepCapabilities)
	if slices.Contains(out.DropCapabilities, "ALL") {
		out.DropCapabilities = []string{"ALL"}
	}
	if out.empty() {
		return nil
	}
	return &out
}

func (c *Container) empty() bool {
	return c == nil || c.WorkDir == "" && c.Hostname == "" && !c.NoNewPrivileges &&
		len(c.Hosts)+len(c.Limits)+len(c.DropCapabilities)+len(c.KeepCapabilities) == 0
}

// Clone copies the settings; nil without any.
func (c *Container) Clone() *Container { return c.normalized() }

func (c *Container) validate(add func(format string, args ...any)) {
	c = c.normalized()
	if c == nil {
		return
	}
	if c.WorkDir != "" && (!path.IsAbs(c.WorkDir) || len(c.WorkDir) > 4096 || strings.ContainsRune(c.WorkDir, 0)) {
		add("working directory %q must start with /", c.WorkDir)
	}
	if c.Hostname != "" && (len(c.Hostname) > 63 || !hostnameRe.MatchString(c.Hostname)) {
		add("host name %q must be letters, digits, dashes and dots, at most 63 characters", c.Hostname)
	}
	if len(c.Hosts) > 50 {
		add("more than 50 extra hosts")
	}
	for _, name := range slices.Sorted(maps.Keys(c.Hosts)) {
		if len(name) > 253 || !hostnameRe.MatchString(name) {
			add("extra host %q is not a host name", name)
		}
		if a, err := netip.ParseAddr(c.Hosts[name]); c.Hosts[name] != HostGateway && (err != nil || a.Zone() != "") {
			add("extra host %s: %q must be an IP address, or %s for the server the app runs on", name, c.Hosts[name], HostGateway)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.Limits)) {
		l := c.Limits[name]
		if !KnownLimit(name) {
			add("limit %q must be one of %s", name, strings.Join(limitNames, ", "))
		}
		if l.Soft < -1 || l.Hard < -1 || l.Hard != -1 && (l.Soft == -1 || l.Soft > l.Hard) {
			add("limit %s %s: the first number must be at most the second, and -1 is no limit", name, l)
		}
	}
	for _, name := range c.DropCapabilities {
		if name != "ALL" && !DefaultCapability(name) {
			add("capability %q cannot be dropped: a container has only %s", name, strings.Join(defaultCapabilities, ", "))
		}
	}
	for _, name := range c.KeepCapabilities {
		if !DefaultCapability(name) {
			add("capability %s would give the app more rights than other containers have, which DokForge does not", name)
		}
	}
	if len(c.KeepCapabilities) > 0 && !slices.Contains(c.DropCapabilities, "ALL") {
		add("capabilities to keep need all others to be dropped: drop ALL")
	}
}

func (c *Container) toProto() *agentv1.ContainerSettings {
	if c = c.normalized(); c == nil {
		return nil
	}
	out := &agentv1.ContainerSettings{WorkDir: c.WorkDir, Hostname: c.Hostname, Hosts: c.Hosts, NoNewPrivileges: c.NoNewPrivileges,
		DropCapabilities: c.DropCapabilities, KeepCapabilities: c.KeepCapabilities}
	for name, l := range c.Limits {
		if out.Limits == nil {
			out.Limits = map[string]*agentv1.ProcessLimit{}
		}
		out.Limits[name] = &agentv1.ProcessLimit{Soft: l.Soft, Hard: l.Hard}
	}
	return out
}

func containerFromProto(p *agentv1.ContainerSettings) *Container {
	if p == nil {
		return nil
	}
	c := &Container{WorkDir: p.GetWorkDir(), Hostname: p.GetHostname(), Hosts: p.GetHosts(), NoNewPrivileges: p.GetNoNewPrivileges(),
		DropCapabilities: p.GetDropCapabilities(), KeepCapabilities: p.GetKeepCapabilities()}
	for name, l := range p.GetLimits() {
		if c.Limits == nil {
			c.Limits = map[string]Limit{}
		}
		c.Limits[name] = Limit{Soft: l.GetSoft(), Hard: l.GetHard()}
	}
	return c.normalized()
}

// Lines describe the settings in words, one for each, for lists of changes.
func (c *Container) Lines() []string {
	if c = c.normalized(); c == nil {
		return nil
	}
	var out []string
	if c.WorkDir != "" {
		out = append(out, "starts in "+c.WorkDir)
	}
	if c.Hostname != "" {
		out = append(out, "calls itself "+c.Hostname)
	}
	for _, name := range slices.Sorted(maps.Keys(c.Hosts)) {
		to := c.Hosts[name]
		if to == HostGateway {
			to = "its server"
		}
		out = append(out, name+" is "+to)
	}
	for _, name := range slices.Sorted(maps.Keys(c.Limits)) {
		out = append(out, name+" up to "+c.Limits[name].String())
	}
	if c.NoNewPrivileges {
		out = append(out, "no new privileges")
	}
	if len(c.DropCapabilities) > 0 {
		line := "without the rights " + strings.Join(c.DropCapabilities, ", ")
		if slices.Equal(c.DropCapabilities, []string{"ALL"}) {
			line = "without any special rights"
			if len(c.KeepCapabilities) > 0 {
				line += " but " + strings.Join(c.KeepCapabilities, ", ")
			}
		}
		out = append(out, line)
	}
	return out
}

// Validate checks the settings on their own.
func (c *Container) Validate() error {
	var errs []error
	c.validate(func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) })
	return errors.Join(errs...)
}
