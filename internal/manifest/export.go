package manifest

import (
	"cmp"
	"fmt"
	"iter"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// Export writes the services of an environment as a dokforge.toml that
// makes them again. Secret values are never written, only their names;
// what a service gets by default, such as a database's variables, is left
// out.
func Export(project, env string, services []state.Service) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "# The %s environment of %s, written by dok export.\n", cmp.Or(env, state.DefaultEnvironment), project)
	b.WriteString("# Apply it with dok up; see docs/adr/0020-dokforge-toml.md.\n")
	fmt.Fprintf(&b, "project = %s\n", quote(project))
	b.Write(ExportServices(services))
	return []byte(b.String())
}

// ExportServices is the part of Export that says nothing of the project the
// services are in.
func ExportServices(services []state.Service) []byte {
	var b strings.Builder
	services = slices.Clone(services)
	slices.SortFunc(services, func(a, c state.Service) int { return strings.Compare(a.Name, c.Name) })
	for _, s := range services {
		if s.Database == nil {
			writeService(&b, s)
		}
	}
	for _, s := range services {
		if s.Database != nil {
			writeDatabase(&b, s)
		}
	}
	return []byte(b.String())
}

func writeService(b *strings.Builder, s state.Service) {
	fmt.Fprintf(b, "\n[services.%s]\n", key(s.Name))
	switch {
	case s.Git != nil && s.Git.Uploaded():
		// DokForge keeps the archive, not the folder's name: name the
		// folder after the service, as dok eject does.
		fmt.Fprintf(b, "# Uploaded with dok up: put its source in ./%s, next to this file.\n", s.Name)
		fmt.Fprintf(b, "build = %s\n", quote(s.Name))
	case s.Git != nil:
		g := s.Git
		fmt.Fprintf(b, "git = { repository = %s, branch = %s", quote(g.Repository), quote(g.Branch))
		if g.Context != "" {
			fmt.Fprintf(b, ", context = %s", quote(g.Context))
		}
		b.WriteString(" }\n")
	default:
		fmt.Fprintf(b, "image = %s\n", quote(s.Spec.Image))
	}
	if s.Git != nil {
		if g := s.Git; g.Dockerfile != "" && g.Dockerfile != "Dockerfile" {
			fmt.Fprintf(b, "dockerfile = %s\n", quote(g.Dockerfile))
		}
		if s.Git.Builder != "" {
			fmt.Fprintf(b, "builder = %s\n", quote(s.Git.Builder))
		}
		if len(s.Git.Watch) > 0 {
			fmt.Fprintf(b, "watch = %s\n", list(s.Git.Watch))
		}
		if s.Git.Waits() {
			b.WriteString("wait_for_ci = true\n")
			if s.Git.CITimeoutSeconds != 0 {
				fmt.Fprintf(b, "ci_timeout = %s\n", quote(shortDuration(s.Git.CITimeout())))
			}
			if s.Git.CIMinWaitSeconds != 0 {
				fmt.Fprintf(b, "ci_min_wait = %s\n", quote(shortDuration(s.Git.CIMinWait())))
			}
		}
	}
	if len(s.Spec.Command) > 0 {
		fmt.Fprintf(b, "command = %s\n", list(s.Spec.Command))
	}
	if len(s.Spec.Entrypoint) > 0 {
		fmt.Fprintf(b, "entrypoint = %s\n", list(s.Spec.Entrypoint))
	}
	if s.Spec.User != "" {
		fmt.Fprintf(b, "user = %s\n", quote(s.Spec.User))
	}
	exportContainer(b, s.Spec.Container)
	if len(s.Domains) > 0 {
		var ds []string
		for _, d := range s.Domains {
			if d.Port != 0 && d.Port != state.DefaultDomainPort {
				ds = append(ds, d.Host+":"+strconv.Itoa(d.Port))
			} else {
				ds = append(ds, d.Host)
			}
		}
		fmt.Fprintf(b, "domains = %s\n", list(ds))
		var proxied, noCache []string
		for _, d := range s.Domains {
			if d.Proxied {
				proxied = append(proxied, d.Host)
			}
			if d.NoCache {
				noCache = append(noCache, d.Host)
			}
		}
		if len(proxied) > 0 {
			fmt.Fprintf(b, "proxied = %s\n", list(proxied))
		}
		if len(noCache) > 0 {
			fmt.Fprintf(b, "no_cache = %s\n", list(noCache))
		}
	}
	if len(s.Spec.Ports) > 0 {
		var ps []string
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
			ps = append(ps, v)
		}
		fmt.Fprintf(b, "ports = %s\n", list(ps))
	}
	if len(s.Spec.Volumes) > 0 {
		var vs []string
		for _, v := range s.Spec.Volumes {
			x := v.Name + ":" + v.Path
			if v.ReadOnly {
				x += ":ro"
			}
			vs = append(vs, x)
		}
		fmt.Fprintf(b, "volumes = %s\n", list(vs))
	}
	if len(s.Spec.Files) > 0 {
		var fs []string
		for _, f := range s.Spec.Files {
			fs = append(fs, quote(f.Path)+" = "+quote(f.Variable))
		}
		fmt.Fprintf(b, "files = { %s }\n", strings.Join(fs, ", "))
	}
	if a := s.Autoscale; a != nil {
		fmt.Fprintf(b, "autoscale = { min = %d, max = %d", a.Min, a.Max)
		if a.CPUPercent > 0 {
			fmt.Fprintf(b, ", cpu = %d", a.CPUPercent)
		}
		if a.RequestsPerMinute > 0 {
			fmt.Fprintf(b, ", requests = %d", a.RequestsPerMinute)
		}
		b.WriteString(" }\n")
	} else if s.Replicas > 1 {
		fmt.Fprintf(b, "replicas = %d\n", s.Replicas)
	}
	if s.SleepAfter > 0 && s.Autoscale == nil {
		fmt.Fprintf(b, "sleep_after = \"%dm\"\n", s.SleepAfter)
	}
	writeLimits(b, s)
	if p := s.Spec.PreDeploy; p != nil {
		fmt.Fprintf(b, "pre_deploy = %s\n", quote(p.Command))
		if p.TimeoutSeconds != 0 {
			fmt.Fprintf(b, "pre_deploy_timeout = \"%ds\"\n", p.TimeoutSeconds)
		}
	}
	if o := s.Spec.Once; o != nil {
		b.WriteString("run_once = true\n")
		if o.TimeoutSeconds != 0 {
			fmt.Fprintf(b, "run_once_timeout = \"%ds\"\n", o.TimeoutSeconds)
		}
		if o.Retries != 0 {
			fmt.Fprintf(b, "run_once_retries = %d\n", o.Retries)
		}
	}
	if site := s.Spec.Site; site != nil {
		b.WriteString("site = true\n")
		if site.Folder != "" {
			fmt.Fprintf(b, "site_folder = %s\n", quote(site.Folder))
		}
		if site.Fallback != "" {
			fmt.Fprintf(b, "site_fallback = %s\n", quote(site.Fallback))
		}
	}
	if t := s.Spec.Trace; t != nil {
		b.WriteString("trace = true\n")
		if t.Language != "" {
			fmt.Fprintf(b, "trace_language = %s\n", quote(t.Language))
		}
		if t.OneIn() > 1 {
			fmt.Fprintf(b, "trace_every = %d\n", t.Every)
		}
	}
	if s.Spec.StopFirst {
		b.WriteString("stop_first = true\n")
	}
	if len(s.Spec.WaitFor) > 0 {
		fmt.Fprintf(b, "wait_for = %s\n", list(s.Spec.WaitFor))
	}
	if len(s.SecretKeys) > 0 {
		fmt.Fprintf(b, "secrets = %s\n", list(slices.Sorted(slices.Values(s.SecretKeys))))
	}
	if s.Git != nil {
		for _, l := range []struct {
			key   string
			scope state.BuildScope
		}{{"build_env", state.ScopeBuild}, {"build_only", state.ScopeBuildOnly}} {
			var names []string
			for _, name := range slices.Sorted(maps.Keys(s.BuildVars)) {
				if s.BuildVars[name] == l.scope {
					names = append(names, name)
				}
			}
			if len(names) > 0 {
				fmt.Fprintf(b, "%s = %s\n", l.key, list(names))
			}
		}
	}
	writeDomainRules(b, s)
	writeEnv(b, "services", s.Name, s.Spec.Env)
	if h := s.Spec.Health; h != nil {
		fmt.Fprintf(b, "\n[services.%s.health]\n", key(s.Name))
		if h.Path != "" {
			fmt.Fprintf(b, "path = %s\n", quote(h.Path))
		}
		if h.Port != 0 {
			fmt.Fprintf(b, "port = %d\n", h.Port)
		}
		if h.TimeoutSeconds != 0 {
			fmt.Fprintf(b, "timeout = \"%ds\"\n", h.TimeoutSeconds)
		}
		if h.NoRestart {
			b.WriteString("restart = false\n")
		}
	}
}

// writeDomainRules writes each domain's rules. Basic auth users are named;
// their passwords, kept only as hashes, are never written.
func writeDomainRules(b *strings.Builder, s state.Service) {
	for _, d := range s.Domains {
		r := d.Rules
		if r.Empty() {
			continue
		}
		fmt.Fprintf(b, "\n[services.%s.domain_rules.%s]\n", key(s.Name), key(d.Host))
		if len(r.Paths) > 0 {
			b.WriteString("paths = [\n")
			for _, p := range r.Paths {
				fmt.Fprintf(b, "  { path = %s, ", quote(p.Path))
				if p.Service != "" {
					fmt.Fprintf(b, "service = %s, ", quote(p.Service))
				}
				fmt.Fprintf(b, "port = %d", p.Port)
				if p.Strip {
					b.WriteString(", strip = true")
				}
				b.WriteString(" },\n")
			}
			b.WriteString("]\n")
		}
		if len(r.Redirects) > 0 {
			b.WriteString("redirects = [\n")
			for _, x := range r.Redirects {
				fmt.Fprintf(b, "  { from = %s, to = %s, status = %d },\n", quote(x.From), quote(x.To), x.Status)
			}
			b.WriteString("]\n")
		}
		if len(r.BasicAuth) > 0 {
			users := make([]string, len(r.BasicAuth))
			for i, u := range r.BasicAuth {
				users[i] = u.Username
			}
			b.WriteString("# Passwords are not exported: set them in the service's Domains tab.\n")
			fmt.Fprintf(b, "basic_auth = %s\n", list(users))
		}
		headers := map[string][]string{}
		for _, h := range r.Headers {
			if h.Action == state.HeaderRemove {
				headers[h.Action] = append(headers[h.Action], h.Name)
			} else {
				headers[h.Action] = append(headers[h.Action], key(h.Name)+" = "+quote(h.Value))
			}
		}
		for _, x := range []struct{ key, action string }{{"set_headers", state.HeaderSet}, {"add_headers", state.HeaderAdd}} {
			if pairs := headers[x.action]; len(pairs) > 0 {
				fmt.Fprintf(b, "%s = { %s }\n", x.key, strings.Join(pairs, ", "))
			}
		}
		if names := headers[state.HeaderRemove]; len(names) > 0 {
			fmt.Fprintf(b, "remove_headers = %s\n", list(names))
		}
	}
}

func writeDatabase(b *strings.Builder, s state.Service) {
	d := s.Database
	fmt.Fprintf(b, "\n[databases.%s]\n", key(s.Name))
	fmt.Fprintf(b, "engine = %s\n", quote(d.Engine))
	fmt.Fprintf(b, "version = %s\n", quote(d.Version))
	if d.Backup != "" {
		fmt.Fprintf(b, "backup = %s\n", quote(d.Backup))
		if d.Keep != 0 && d.Keep != state.DefaultKeep {
			fmt.Fprintf(b, "keep = %d\n", d.Keep)
		}
	}
	if len(s.Domains) > 0 {
		var hosts []string
		for _, dom := range s.Domains {
			hosts = append(hosts, dom.Host)
		}
		fmt.Fprintf(b, "domains = %s\n", list(hosts))
	}
	writeLimits(b, s)
	defaults := d.DefaultEnv(s.Name)
	env := map[string]string{}
	for k, v := range s.Spec.Env {
		if dv, ok := defaults[k]; !ok || dv != v {
			env[k] = v
		}
	}
	writeEnv(b, "databases", s.Name, env)
}

func writeLimits(b *strings.Builder, s state.Service) {
	if s.Spec.MemoryBytes > 0 {
		fmt.Fprintf(b, "memory = %s\n", quote(FormatMemory(s.Spec.MemoryBytes)))
	}
	if s.Spec.CPUMillis > 0 {
		fmt.Fprintf(b, "cpus = %s\n", strconv.FormatFloat(float64(s.Spec.CPUMillis)/1000, 'f', -1, 64))
	}
	if s.Spec.MemoryReserved > 0 {
		fmt.Fprintf(b, "reserve_memory = %s\n", quote(FormatMemory(s.Spec.MemoryReserved)))
	}
	if s.Spec.CPUReserved > 0 {
		fmt.Fprintf(b, "reserve_cpus = %s\n", strconv.FormatFloat(float64(s.Spec.CPUReserved)/1000, 'f', -1, 64))
	}
	if s.PinnedNode != "" {
		fmt.Fprintf(b, "node = %s\n", quote(s.PinnedNode))
	}
}

func writeEnv(b *strings.Builder, table, name string, env map[string]string) {
	if len(env) == 0 {
		return
	}
	fmt.Fprintf(b, "\n[%s.%s.env]\n", table, key(name))
	for _, k := range slices.Sorted(maps.Keys(env)) {
		fmt.Fprintf(b, "%s = %s\n", key(k), quote(env[k]))
	}
}

var bareKeyRe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func key(k string) string {
	if bareKeyRe.MatchString(k) {
		return k
	}
	return quote(k)
}

// quote writes a TOML basic string.
func quote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\r':
			b.WriteString(`\r`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func list(items []string) string {
	q := make([]string, len(items))
	for i, s := range items {
		q[i] = quote(s)
	}
	return "[" + strings.Join(q, ", ") + "]"
}

// shortDuration writes 2h rather than 2h0m0s.
func shortDuration(d time.Duration) string {
	v := d.String()
	if strings.HasSuffix(v, "m0s") {
		v = strings.TrimSuffix(v, "0s")
	}
	if strings.HasSuffix(v, "h0m") {
		v = strings.TrimSuffix(v, "0m")
	}
	return v
}

func exportContainer(b *strings.Builder, c *workload.Container) {
	if c == nil {
		return
	}
	for _, x := range []struct{ key, v string }{{"work_dir", c.WorkDir}, {"hostname", c.Hostname}} {
		if x.v != "" {
			fmt.Fprintf(b, "%s = %s\n", x.key, quote(x.v))
		}
	}
	table := func(key string, names iter.Seq[string], value func(string) string) {
		var out []string
		for _, name := range slices.Sorted(names) {
			out = append(out, quote(name)+" = "+value(name))
		}
		if len(out) > 0 {
			fmt.Fprintf(b, "%s = { %s }\n", key, strings.Join(out, ", "))
		}
	}
	table("hosts", maps.Keys(c.Hosts), func(name string) string { return quote(c.Hosts[name]) })
	table("limits", maps.Keys(c.Limits), func(name string) string {
		if l := c.Limits[name]; l.Soft != l.Hard {
			return quote(l.String())
		}
		return c.Limits[name].String()
	})
	if c.NoNewPrivileges {
		b.WriteString("no_new_privileges = true\n")
	}
	if len(c.DropCapabilities) > 0 {
		fmt.Fprintf(b, "drop_capabilities = %s\n", list(c.DropCapabilities))
	}
	if len(c.KeepCapabilities) > 0 {
		fmt.Fprintf(b, "keep_capabilities = %s\n", list(c.KeepCapabilities))
	}
}
