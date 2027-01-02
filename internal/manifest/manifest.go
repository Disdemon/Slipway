// Package manifest reads and writes dokforge.toml, the file that describes
// the services of one environment of a project. See
// docs/adr/0020-dokforge-toml.md.
package manifest

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/Disdemon/DokForge/internal/pathfilter"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// FileName is the name of the file.
const FileName = "dokforge.toml"

// MaxFileSize bounds the file.
const MaxFileSize = 1 << 20

// File is a dokforge.toml.
type File struct {
	// Project, if set, is the project the file is for.
	Project   string              `toml:"project"`
	Services  map[string]Service  `toml:"services"`
	Databases map[string]Database `toml:"databases"`
}

// Service is a service the file runs: from an image, built from a folder,
// or built from a git repository.
type Service struct {
	Image string `toml:"image"`
	// Build is a folder to build: next to the file in its repository, or
	// uploaded by dok up.
	Build string `toml:"build"`
	Git   *Git   `toml:"git"`
	// Dockerfile and Builder say how Build or Git is built.
	Dockerfile string `toml:"dockerfile"`
	Builder    string `toml:"builder"`
	// Watch are the paths, from the repository's root, a push must change to
	// build the service; "!" paths do not count. Left out, the service keeps
	// what it has; empty watches everything.
	Watch []string `toml:"watch"`
	// WaitForCI holds a pushed commit's build until the git host reports
	// every check of it succeeded, and CITimeout is how long that may take,
	// such as "30m". CIMinWait is the least to wait after a push for checks
	// to report, such as "5m". Left out, the service keeps what it has.
	WaitForCI *bool  `toml:"wait_for_ci"`
	CITimeout string `toml:"ci_timeout"`
	CIMinWait string `toml:"ci_min_wait"`

	Command []string `toml:"command"`
	// Entrypoint replaces the image's, with command as its arguments, and
	// User is who the container runs as, user[:group].
	Entrypoint []string `toml:"entrypoint"`
	User       string   `toml:"user"`
	// WorkDir is the folder the program starts in, and Hostname what the
	// container calls itself. Hosts are names only it knows, with an IP
	// address each, or host-gateway for its server. Limits are a process's,
	// such as nofile: a number, or "soft:hard".
	WorkDir  string            `toml:"work_dir"`
	Hostname string            `toml:"hostname"`
	Hosts    map[string]string `toml:"hosts"`
	Limits   map[string]any    `toml:"limits"`
	// NoNewPrivileges and DropCapabilities take rights from the container;
	// KeepCapabilities are those it keeps when all are dropped.
	NoNewPrivileges  bool              `toml:"no_new_privileges"`
	DropCapabilities []string          `toml:"drop_capabilities"`
	KeepCapabilities []string          `toml:"keep_capabilities"`
	Env              map[string]string `toml:"env"`
	// Secrets names the secrets the service needs. Their values are set
	// with dok env set --secret, never in the file.
	Secrets []string `toml:"secrets"`
	// BuildEnv names the variables and secrets the build gets as well as
	// the container, and BuildOnly those only the build gets. With either,
	// they are all the build gets.
	BuildEnv  []string `toml:"build_env"`
	BuildOnly []string `toml:"build_only"`
	// Domains are host or host:port.
	Domains []string `toml:"domains"`
	// Proxied names the domains whose DNS records, when DokForge manages
	// them in Cloudflare, go through Cloudflare's proxy.
	Proxied []string `toml:"proxied"`
	// NoCache names the domains Cloudflare is asked to store nothing of.
	NoCache []string `toml:"no_cache"`
	// DomainRules are the redirects, basic auth, response headers and paths
	// of domains. A domain's table replaces its rules, so an empty one removes
	// them; a domain without a table keeps what it has.
	DomainRules map[string]DomainRules `toml:"domain_rules"`
	// Ports are host:container, with an optional address in front and
	// /udp after.
	Ports []string `toml:"ports"`
	// Volumes are name:/path, with :ro after for read-only.
	Volumes []string `toml:"volumes"`
	// Files are text files written into the container before it starts: the
	// path of each, and the variable or secret that holds its content.
	Files  map[string]string `toml:"files"`
	Memory string            `toml:"memory"`
	CPUs   float64           `toml:"cpus"`
	// ReserveMemory and ReserveCPUs are kept for it on its server.
	ReserveMemory string  `toml:"reserve_memory"`
	ReserveCPUs   float64 `toml:"reserve_cpus"`
	Node          string  `toml:"node"`
	Health        *Health `toml:"health"`
	// PreDeploy is a command run once per deploy, before the new version
	// gets traffic, such as a database migration; PreDeployTimeout is how
	// long it may run, such as "20m".
	PreDeploy        string `toml:"pre_deploy"`
	PreDeployTimeout string `toml:"pre_deploy_timeout"`
	// Replicas is how many copies of the service run, each on its own
	// server while there are enough; 1 when not set.
	Replicas int `toml:"replicas"`
	// Autoscale has their number follow how busy the service is instead.
	// Left out, the service keeps what it has, unless replicas is set.
	Autoscale *Autoscale `toml:"autoscale"`
	// SleepAfter puts the service to sleep after this long without a
	// visitor, such as "15m"; "never" turns that off.
	SleepAfter string `toml:"sleep_after"`
	// RunOnce has the service run once per deploy and stop, such as one
	// that fills a database. RunOnceTimeout is how long it may take, such as
	// "2h", and RunOnceRetries how many times it is started again after it
	// failed. Left out, the service keeps what it has.
	RunOnce        *bool  `toml:"run_once"`
	RunOnceTimeout string `toml:"run_once_timeout"`
	RunOnceRetries int    `toml:"run_once_retries"`
	// Site has the edge proxy serve the service as a website of files only,
	// without a container. SiteFolder is the folder of the app that holds it,
	// and SiteFallback what an address without a file gets: index for
	// index.html, not_found for 404.html; both may be left out for what the
	// build found. Left out, the service keeps what it has.
	Site         *bool  `toml:"site"`
	SiteFolder   string `toml:"site_folder"`
	SiteFallback string `toml:"site_fallback"`
	// Trace has what the app does for each request recorded, for the Traces
	// page. TraceLanguage is node, python, java or dotnet, or own for an app
	// that sends its traces itself; left out, the server looks at the image.
	// TraceEvery records one request in so many: 1, 4, 16, 64 or 256.
	Trace         *bool  `toml:"trace"`
	TraceLanguage string `toml:"trace_language"`
	TraceEvery    int    `toml:"trace_every"`
	// WaitFor names the services whose deploys must have ended well before
	// a new version of this one starts. Left out, it keeps what it has.
	WaitFor []string `toml:"wait_for"`
	// StopFirst has the old version stop before the new one starts, so that
	// two never run at once. Left out, it keeps what it has.
	StopFirst *bool `toml:"stop_first"`
}

// DomainRules are what the edge proxy does for a domain beyond routing it.
type DomainRules struct {
	// Paths lead to other services of the environment.
	Paths     []PathRoute `toml:"paths"`
	Redirects []Redirect  `toml:"redirects"`
	// BasicAuth names the users. Their passwords are set in the dashboard,
	// never in the file; a user without one cannot sign in.
	BasicAuth     []string          `toml:"basic_auth"`
	SetHeaders    map[string]string `toml:"set_headers"`
	AddHeaders    map[string]string `toml:"add_headers"`
	RemoveHeaders []string          `toml:"remove_headers"`
}

// Redirect sends requests for some of a domain's paths elsewhere.
type Redirect struct {
	From   string `toml:"from"`
	To     string `toml:"to"`
	Status int    `toml:"status"`
}

// PathRoute sends a path of a domain, and everything under it, to another
// service.
type PathRoute struct {
	Path string `toml:"path"`
	// Service answers; left out, it is the domain's own, at another port.
	Service string `toml:"service"`
	Port    int    `toml:"port"`
	// Strip removes path from what the service is asked for.
	Strip bool `toml:"strip"`
}

// Rules are the table's rules.
func (d DomainRules) Rules() *state.EdgeRules {
	out := &state.EdgeRules{}
	for _, p := range d.Paths {
		out.Paths = append(out.Paths, state.PathRoute{Path: p.Path, Service: p.Service, Port: p.Port, Strip: p.Strip})
	}
	for _, r := range d.Redirects {
		out.Redirects = append(out.Redirects, state.Redirect{From: r.From, To: r.To, Status: r.Status})
	}
	for _, u := range d.BasicAuth {
		out.BasicAuth = append(out.BasicAuth, state.BasicAuthUser{Username: u})
	}
	for _, x := range []struct {
		action  string
		headers map[string]string
	}{{state.HeaderSet, d.SetHeaders}, {state.HeaderAdd, d.AddHeaders}} {
		for _, name := range slices.Sorted(maps.Keys(x.headers)) {
			out.Headers = append(out.Headers, state.HeaderRule{Action: x.action, Name: name, Value: x.headers[name]})
		}
	}
	for _, name := range d.RemoveHeaders {
		out.Headers = append(out.Headers, state.HeaderRule{Action: state.HeaderRemove, Name: name})
	}
	return out
}

// Git is a repository to build from.
type Git struct {
	Repository string `toml:"repository"`
	Branch     string `toml:"branch"`
	// Context is the folder in the repository to build.
	Context string `toml:"context"`
}

// Health is how a new container is checked before it takes traffic.
type Health struct {
	Path    string `toml:"path"`
	Port    int    `toml:"port"`
	Timeout string `toml:"timeout"`
	// Restart is false to leave an app that stops answering or keeps
	// crashing alone.
	Restart *bool `toml:"restart"`
}

// Database is a database DokForge runs and backs up.
type Database struct {
	Engine  string `toml:"engine"`
	Version string `toml:"version"`
	// Domains are for file storage only.
	Domains       []string          `toml:"domains"`
	Backup        string            `toml:"backup"`
	Keep          int               `toml:"keep"`
	Env           map[string]string `toml:"env"`
	Memory        string            `toml:"memory"`
	CPUs          float64           `toml:"cpus"`
	ReserveMemory string            `toml:"reserve_memory"`
	ReserveCPUs   float64           `toml:"reserve_cpus"`
	Node          string            `toml:"node"`
}

// Load reads a dokforge.toml and checks it. Every problem is an error,
// keys it does not know among them, so a typo is caught rather than
// ignored.
func Load(content []byte) (*File, error) {
	if len(content) > MaxFileSize {
		return nil, fmt.Errorf("the file is larger than %d bytes", MaxFileSize)
	}
	var f File
	md, err := toml.Decode(string(content), &f)
	if err != nil {
		var perr toml.ParseError
		if errors.As(err, &perr) {
			return nil, fmt.Errorf("line %d: %s", perr.Position.Line, perr.Message)
		}
		return nil, err
	}
	if und := md.Undecoded(); len(und) > 0 {
		keys := make([]string, 0, len(und))
		for _, k := range und {
			keys = append(keys, k.String())
		}
		return nil, fmt.Errorf("unknown key %s", strings.Join(keys, ", "))
	}
	var errs []error
	bad := func(name, format string, args ...any) {
		errs = append(errs, fmt.Errorf("%s: %s", name, fmt.Sprintf(format, args...)))
	}
	if f.Project != "" && !state.ValidProjectName(f.Project) {
		bad("project", "%q must be lowercase letters, digits and dashes", f.Project)
	}
	if len(f.Services)+len(f.Databases) == 0 {
		errs = append(errs, errors.New("the file has no services or databases"))
	}
	for _, name := range slices.Sorted(maps.Keys(f.Services)) {
		s := f.Services[name]
		label := "services." + name
		if !state.ValidServiceName(name) {
			bad(label, "service names are lowercase letters, digits and dashes, at most 32 characters")
		}
		if _, ok := f.Databases[name]; ok {
			bad(label, "a database has the same name")
		}
		switch n := btoi(s.Image != "") + btoi(s.Build != "") + btoi(s.Git != nil); {
		case n == 0:
			bad(label, "give it an image, a folder to build, or a git repository")
		case n > 1:
			bad(label, "give it only one of image, build and git")
		}
		if s.Image != "" && (s.Dockerfile != "" || s.Builder != "") {
			bad(label, "dockerfile and builder are for services that are built, not ones that run an image")
		}
		if s.Watch != nil {
			if s.Image != "" {
				bad(label, "watch is for services that are built, not ones that run an image")
			}
			if _, err := pathfilter.Normalize(s.Watch); err != nil {
				bad(label, "%v", err)
			}
		}
		if s.Image != "" && (s.WaitForCI != nil || s.CITimeout != "" || s.CIMinWait != "") {
			bad(label, "wait_for_ci, ci_timeout and ci_min_wait are for services that are built from git, not ones that run an image")
		}
		if s.CIMinWait != "" {
			switch d, err := time.ParseDuration(s.CIMinWait); {
			case err != nil || d < state.MinCIMinWait || d > state.MaxCIMinWait:
				bad(label, "ci_min_wait %q must be a duration from 30s to 1h, such as \"5m\"", s.CIMinWait)
			case s.WaitForCI != nil && !*s.WaitForCI:
				bad(label, "ci_min_wait goes with wait_for_ci = true")
			}
		}
		if s.CITimeout != "" {
			switch d, err := time.ParseDuration(s.CITimeout); {
			case err != nil || d < state.MinCITimeout || d > state.MaxCITimeout:
				bad(label, "ci_timeout %q must be a duration from 1m to 24h, such as \"30m\"", s.CITimeout)
			case s.WaitForCI != nil && !*s.WaitForCI:
				bad(label, "ci_timeout goes with wait_for_ci = true")
			}
		}
		if s.Build != "" {
			if _, err := Folder(s.Build); err != nil {
				bad(label, "%v", err)
			}
		}
		if s.Git != nil {
			if _, err := (state.GitSource{Repository: s.Git.Repository, Branch: s.Git.Branch, Context: s.Git.Context}).Normalized(); err != nil {
				bad(label, "git: %v", err)
			}
		}
		if s.Builder != "" || s.Dockerfile != "" {
			if _, err := (state.GitSource{Repository: state.UploadRepository, Dockerfile: s.Dockerfile, Builder: s.Builder}).Normalized(); err != nil {
				bad(label, "%v", err)
			}
		}
		for _, k := range s.Secrets {
			if _, ok := s.Env[k]; ok {
				bad(label, "%s is both a variable and a secret", k)
			}
		}
		if s.Image != "" && len(s.BuildEnv)+len(s.BuildOnly) > 0 {
			bad(label, "build_env and build_only are for services that are built, not ones that run an image")
		}
		for _, k := range slices.Concat(s.BuildEnv, s.BuildOnly) {
			if err := state.ValidBuildName(k); err != nil {
				bad(label, "%v", err)
			}
		}
		for _, k := range s.BuildOnly {
			if slices.Contains(s.BuildEnv, k) {
				bad(label, "%s is in both build_env and build_only", k)
			}
		}
		ds, err := domains(s.Domains, s.Proxied, s.NoCache)
		if err != nil {
			bad(label, "%v", err)
		}
		for _, host := range slices.Sorted(maps.Keys(s.DomainRules)) {
			if err == nil && !slices.ContainsFunc(ds, func(d state.Domain) bool { return strings.EqualFold(d.Host, host) }) {
				bad(label, "domain_rules: %q is not one of the service's domains", host)
			}
			if _, rerr := s.DomainRules[host].Rules().Normalized(strings.ToLower(host)); rerr != nil {
				bad(label, "domain_rules %s: %v", host, rerr)
			}
		}
		if _, err := ports(s.Ports); err != nil {
			bad(label, "%v", err)
		}
		if _, err := s.container(); err != nil {
			bad(label, "%v", err)
		}
		if _, err := volumes(s.Volumes); err != nil {
			bad(label, "%v", err)
		}
		if _, err := ParseMemory(s.Memory); err != nil {
			bad(label, "%v", err)
		}
		if s.CPUs < 0 {
			bad(label, "cpus must be more than 0")
		}
		if err := checkReserved(s.Memory, s.ReserveMemory, s.CPUs, s.ReserveCPUs); err != nil {
			bad(label, "%v", err)
		}
		if s.Replicas < 0 || s.Replicas > state.MaxReplicas {
			bad(label, "replicas is from 1 to %d", state.MaxReplicas)
		}
		if s.Autoscale != nil {
			if _, err := s.Autoscale.setting(); err != nil {
				bad(label, "autoscale: %v", err)
			}
			switch {
			case s.Replicas > 0:
				bad(label, "autoscale and replicas do not go together: one is a number that follows how busy the service is, the other one that stays")
			case len(s.Volumes) > 0:
				bad(label, "a service with volumes runs one replica, so it has no autoscale: replicas cannot share them")
			case s.SleepAfter != "" && s.SleepAfter != "never":
				bad(label, "sleep_after and autoscale do not go together")
			case s.RunOnce != nil && *s.RunOnce:
				bad(label, "a service with run_once stops when it is done: it has no autoscale")
			}
		}
		if s.Replicas > 1 && len(s.Volumes) > 0 {
			bad(label, "a service with volumes runs one replica: replicas cannot share them")
		}
		if after, err := sleepAfter(s.SleepAfter); err != nil {
			bad(label, "%v", err)
		} else if after != nil && *after != 0 && (s.Replicas > 1 || len(s.Ports) > 0) {
			bad(label, "sleep_after goes with one replica and no published ports: DokForge does not see who uses those")
		}
		if s.Health != nil {
			if _, err := health(s.Health); err != nil {
				bad(label, "%v", err)
			}
		}
		if _, err := preDeploy(s); err != nil {
			bad(label, "%v", err)
		}
		if (s.Trace == nil || !*s.Trace) && (s.TraceLanguage != "" || s.TraceEvery != 0) {
			bad(label, "trace_language and trace_every go with trace = true")
		}
		if err := siteOf(s); err != nil {
			bad(label, "%v", err)
		}
		if once, err := runOnce(s); err != nil {
			bad(label, "%v", err)
		} else if once != nil && (len(s.Domains) > 0 || len(s.Ports) > 0 || s.Replicas > 1 || s.PreDeploy != "") {
			bad(label, "a service with run_once stops when it is done: it has no domains, ports, replicas or pre_deploy")
		}
		for _, other := range s.WaitFor {
			if other == name {
				bad(label, "a service cannot wait_for itself")
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(f.Databases)) {
		d := f.Databases[name]
		label := "databases." + name
		if !state.ValidServiceName(name) {
			bad(label, "database names are lowercase letters, digits and dashes, at most 32 characters")
		}
		db, err := state.Database{Engine: d.Engine, Version: d.Version, Backup: d.Backup, Keep: d.Keep}.Normalized()
		if err != nil {
			bad(label, "%v", err)
		}
		if _, err := domains(d.Domains, nil, nil); err != nil {
			bad(label, "%v", err)
		} else if len(d.Domains) > 0 && !db.KeepsFiles() {
			bad(label, "a database has no domains; only file storage (engine = \"garage\") does")
		}
		if _, err := ParseMemory(d.Memory); err != nil {
			bad(label, "%v", err)
		}
		if d.CPUs < 0 {
			bad(label, "cpus must be more than 0")
		}
		if err := checkReserved(d.Memory, d.ReserveMemory, d.CPUs, d.ReserveCPUs); err != nil {
			bad(label, "%v", err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return &f, nil
}

// Builds returns the folder each service with build is built from,
// relative to the file, for dok up to upload.
func (f *File) Builds() map[string]string {
	out := map[string]string{}
	for name, s := range f.Services {
		if s.Build != "" {
			out[name], _ = Folder(s.Build)
		}
	}
	return out
}

// Folder cleans a build folder: relative to the file, and inside its
// folder. "." is the file's own folder.
func Folder(p string) (string, error) {
	clean := path.Clean(strings.ReplaceAll(p, `\`, "/"))
	if path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") || strings.Contains(p, ":") {
		return "", fmt.Errorf("build %q must be a folder inside the one dokforge.toml is in", p)
	}
	return clean, nil
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func domains(in, proxied, noCache []string) ([]state.Domain, error) {
	var out []state.Domain
	defer func() {
		for i := range out {
			is := func(p string) bool { return strings.EqualFold(p, out[i].Host) }
			out[i].Proxied, out[i].NoCache = slices.ContainsFunc(proxied, is), slices.ContainsFunc(noCache, is)
		}
	}()
	for key, list := range map[string][]string{"proxied": proxied, "no_cache": noCache} {
		for _, p := range list {
			if !slices.ContainsFunc(in, func(d string) bool {
				host, _, _ := strings.Cut(d, ":")
				return strings.EqualFold(strings.TrimSpace(host), p)
			}) {
				return nil, fmt.Errorf("%s %q is not one of the service's domains", key, p)
			}
		}
	}
	for _, d := range in {
		host, port, found := strings.Cut(d, ":")
		dom := state.Domain{Host: strings.ToLower(strings.TrimSpace(host))}
		if found {
			n, err := strconv.Atoi(port)
			if err != nil || n < 1 || n > 65535 {
				return nil, fmt.Errorf("domain %q: the port after : must be a number from 1 to 65535", d)
			}
			dom.Port = n
		}
		if dom.Host == "" {
			return nil, fmt.Errorf("domain %q has no host name", d)
		}
		out = append(out, dom)
	}
	return out, nil
}

var portRe = regexp.MustCompile(`^(?:([0-9.]+|\[[0-9a-fA-F:]+\]):)?([0-9]{1,5}):([0-9]{1,5})(?:/(tcp|udp))?$`)

func ports(in []string) ([]portSpec, error) {
	var out []portSpec
	for _, p := range in {
		m := portRe.FindStringSubmatch(strings.TrimSpace(p))
		if m == nil {
			return nil, fmt.Errorf("port %q must be host:container, such as 8080:80 or 53:53/udp", p)
		}
		host, _ := strconv.Atoi(m[2])
		ctr, _ := strconv.Atoi(m[3])
		if host < 1 || host > 65535 || ctr < 1 || ctr > 65535 {
			return nil, fmt.Errorf("port %q: ports are from 1 to 65535", p)
		}
		out = append(out, portSpec{ip: strings.Trim(m[1], "[]"), host: host, container: ctr, protocol: m[4]})
	}
	return out, nil
}

type portSpec struct {
	ip              string
	host, container int
	protocol        string
}

type volumeSpec struct {
	name, path string
	readOnly   bool
}

func volumes(in []string) ([]volumeSpec, error) {
	var out []volumeSpec
	for _, v := range in {
		parts := strings.Split(v, ":")
		if len(parts) == 3 && parts[2] == "ro" {
			parts = parts[:2]
			out = append(out, volumeSpec{readOnly: true})
		} else {
			out = append(out, volumeSpec{})
		}
		if len(parts) != 2 || !state.ValidServiceName(parts[0]) || !strings.HasPrefix(parts[1], "/") {
			return nil, fmt.Errorf("volume %q must be name:/path, or name:/path:ro; names are lowercase letters, digits and dashes", v)
		}
		out[len(out)-1].name, out[len(out)-1].path = parts[0], parts[1]
	}
	return out, nil
}

// checkReserved checks what is reserved against the limits.
func checkReserved(memory, reserveMemory string, cpus, reserveCPUs float64) error {
	reserved, err := ParseMemory(reserveMemory)
	if err != nil {
		return fmt.Errorf("reserve_%w", err)
	}
	if limit, err := ParseMemory(memory); err == nil && limit > 0 && reserved > limit {
		return errors.New("reserve_memory is more than memory, the limit")
	}
	if reserveCPUs < 0 {
		return errors.New("reserve_cpus must be more than 0")
	}
	if cpus > 0 && reserveCPUs > cpus {
		return errors.New("reserve_cpus is more than cpus, the limit")
	}
	return nil
}

var memoryRe = regexp.MustCompile(`(?i)^([0-9]+(?:\.[0-9]+)?)\s*([kmgt]?)(ib|i|b)?$`)

// ParseMemory reads a size such as 512M or 1.5G, in 1024s as Docker
// counts; "" is 0, no limit.
func ParseMemory(s string) (int64, error) {
	if strings.TrimSpace(s) == "" {
		return 0, nil
	}
	m := memoryRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0, fmt.Errorf("memory %q must be a size such as 512M or 2G", s)
	}
	n, _ := strconv.ParseFloat(m[1], 64)
	shift := strings.Index("kmgt", strings.ToLower(m[2])) + 1
	if m[2] == "" {
		shift = 0
	}
	return int64(math.Round(n * float64(int64(1)<<(10*shift)))), nil
}

// FormatMemory writes a size as ParseMemory reads it.
func FormatMemory(n int64) string {
	for i, unit := range []string{"T", "G", "M", "K"} {
		size := int64(1) << (10 * (4 - i))
		if n >= size && n%size == 0 {
			return strconv.FormatInt(n/size, 10) + unit
		}
	}
	return strconv.FormatInt(n, 10)
}

func health(h *Health) (*healthSpec, error) {
	out := &healthSpec{path: h.Path, port: h.Port, noRestart: h.Restart != nil && !*h.Restart}
	if h.Path != "" && !strings.HasPrefix(h.Path, "/") {
		return nil, fmt.Errorf("health path %q must start with /", h.Path)
	}
	if h.Port < 0 || h.Port > 65535 {
		return nil, fmt.Errorf("health port %d is not from 1 to 65535", h.Port)
	}
	if h.Timeout != "" {
		d, err := time.ParseDuration(h.Timeout)
		if err != nil || d < time.Second || d%time.Second != 0 {
			return nil, fmt.Errorf("health timeout %q must be whole seconds, such as 90s or 2m", h.Timeout)
		}
		out.timeout = int(d / time.Second)
	}
	return out, nil
}

// preDeploy reads a service's pre-deploy command, or nil without one.
// Autoscale is when a service gets more replicas: min and max are how many
// it may have, cpu how many percent of its CPU each should use, and requests
// how many it should get a minute.
type Autoscale struct {
	Min      int `toml:"min"`
	Max      int `toml:"max"`
	CPU      int `toml:"cpu"`
	Requests int `toml:"requests"`
}

func (a Autoscale) setting() (*state.Autoscale, error) {
	out := &state.Autoscale{Min: a.Min, Max: a.Max, CPUPercent: a.CPU, RequestsPerMinute: a.Requests}
	return out, out.Check()
}

// sleepAfter is a service's sleep_after in minutes, 0 for never, or nil when
// the file does not say.
func sleepAfter(s string) (*int, error) {
	if s == "" {
		return nil, nil
	}
	var minutes int
	if s != "never" {
		d, err := time.ParseDuration(s)
		if err != nil || d < time.Minute || d%time.Minute != 0 {
			return nil, fmt.Errorf("sleep_after %q must be whole minutes or hours, such as 15m or 2h, or \"never\"", s)
		}
		minutes = int(d / time.Minute)
	}
	if err := state.CheckSleepAfter(minutes); err != nil {
		return nil, fmt.Errorf("sleep_after: %w", err)
	}
	return &minutes, nil
}

// siteOf checks what the file says about a website without a container.
func siteOf(s Service) error {
	switch {
	case (s.Site == nil || !*s.Site) && (s.SiteFolder != "" || s.SiteFallback != ""):
		return errors.New("site_folder and site_fallback go with site = true")
	case s.SiteFallback != "" && s.SiteFallback != workload.SiteIndex && s.SiteFallback != workload.SiteNotFound:
		return fmt.Errorf("site_fallback %q must be %s or %s", s.SiteFallback, workload.SiteIndex, workload.SiteNotFound)
	}
	return nil
}

func runOnce(s Service) (*workload.Once, error) {
	if s.RunOnce == nil || !*s.RunOnce {
		if s.RunOnceTimeout != "" || s.RunOnceRetries != 0 {
			return nil, errors.New("run_once_timeout and run_once_retries go with run_once = true")
		}
		return nil, nil
	}
	if s.RunOnceRetries < 0 || s.RunOnceRetries > workload.MaxOnceRetries {
		return nil, fmt.Errorf("run_once_retries is from 0 to %d", workload.MaxOnceRetries)
	}
	out := &workload.Once{Retries: s.RunOnceRetries}
	if s.RunOnceTimeout != "" {
		d, err := time.ParseDuration(s.RunOnceTimeout)
		if err != nil || d < time.Second || d%time.Second != 0 || d > workload.MaxOnceTimeout*time.Second {
			return nil, fmt.Errorf("run_once_timeout %q must be whole seconds up to 24h, such as 90s or 2h", s.RunOnceTimeout)
		}
		out.TimeoutSeconds = int(d / time.Second)
	}
	return out, nil
}

func preDeploy(s Service) (*workload.PreDeploy, error) {
	command := strings.TrimSpace(s.PreDeploy)
	if command == "" {
		if s.PreDeployTimeout != "" {
			return nil, errors.New("pre_deploy_timeout goes with pre_deploy")
		}
		return nil, nil
	}
	out := &workload.PreDeploy{Command: command}
	if s.PreDeployTimeout != "" {
		d, err := time.ParseDuration(s.PreDeployTimeout)
		if err != nil || d < time.Second || d%time.Second != 0 || d > workload.MaxPreDeployTimeout*time.Second {
			return nil, fmt.Errorf("pre_deploy_timeout %q must be whole seconds up to 1h, such as 90s or 20m", s.PreDeployTimeout)
		}
		out.TimeoutSeconds = int(d / time.Second)
	}
	return out, nil
}

type healthSpec struct {
	path          string
	port, timeout int
	noRestart     bool
}

// container is the service's container settings, nil without any.
func (s Service) container() (*workload.Container, error) {
	c := &workload.Container{WorkDir: s.WorkDir, Hostname: s.Hostname, Hosts: s.Hosts, NoNewPrivileges: s.NoNewPrivileges,
		DropCapabilities: s.DropCapabilities, KeepCapabilities: s.KeepCapabilities}
	for name, v := range s.Limits {
		l, err := workload.ParseLimit(fmt.Sprint(v))
		if err != nil {
			return nil, fmt.Errorf("limits: %s: %w", name, err)
		}
		if c.Limits == nil {
			c.Limits = map[string]workload.Limit{}
		}
		c.Limits[name] = l
	}
	c = c.Clone()
	return c, c.Validate()
}
