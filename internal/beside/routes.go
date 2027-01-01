package beside

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/BurntSushi/toml"
	"go.yaml.in/yaml/v3"

	"github.com/Disdemon/DokForge/internal/docker"
)

// maxRemembered bounds the domains that are remembered as the other
// platform's.
const maxRemembered = 5000

// route is one of the other proxy's.
type route struct {
	// app tells whose it is: the file it is in, or what has the label.
	app   string
	hosts []string
	// match are its patterns of domains.
	match []*regexp.Regexp
	// paths are those it takes; none is all.
	paths []string
	// secure is that it is at the entry point of HTTPS, and plain that it is
	// at that of HTTP and sends nobody on to HTTPS.
	secure, plain bool
}

// theirs is all the other proxy answers.
type theirs struct {
	routes []route
	// more is what DokForge's proxy does not do at all: TCP and UDP.
	more []string
}

// has reports whether the other proxy answers a domain.
func (t theirs) has(domain string) bool {
	return slices.ContainsFunc(t.routes, func(r route) bool { return r.has(domain) })
}

func (r route) has(domain string) bool {
	return slices.Contains(r.hosts, domain) ||
		slices.ContainsFunc(r.match, func(re *regexp.Regexp) bool { return re.MatchString(domain) })
}

// hosts are the domains it names.
func (t theirs) hosts() []string {
	var out []string
	for _, r := range t.routes {
		out = append(out, r.hosts...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// plain reports whether visitors of a domain come without HTTPS only.
func (t theirs) plain(domain string) bool {
	plain := false
	for _, r := range t.routes {
		if r.has(domain) {
			if r.secure {
				return false
			}
			plain = plain || r.plain
		}
	}
	return plain
}

// paths are those of a domain that another app there answers than the one that
// has the domain itself, and that are not among mine.
func (t theirs) paths(domain string, mine []string) []string {
	var main []string
	for _, r := range t.routes {
		if r.has(domain) && len(r.paths) == 0 {
			main = append(main, r.app)
		}
	}
	var out []string
	for _, r := range t.routes {
		if len(main) == 0 || !r.has(domain) || slices.Contains(main, r.app) {
			continue
		}
		for _, p := range r.paths {
			if !slices.Contains(mine, p) {
				out = append(out, domain+p)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

var (
	hostRe       = regexp.MustCompile(`\bHost\(([^)]*)\)`)
	hostRegexpRe = regexp.MustCompile("\\bHostRegexp\\(\\s*([`\"'])(.*?)([`\"'])\\s*\\)")
	pathRe       = regexp.MustCompile(`\b(?:Path|PathPrefix)\(([^)]*)\)`)
	sniRe        = regexp.MustCompile(`\bHostSNI(?:Regexp)?\(([^)]*)\)`)
	nameRe       = regexp.MustCompile("[`\"']([A-Za-z0-9._-]+)[\\\\`\"']")
	quotedRe     = regexp.MustCompile("[`\"']([^`\"']+)[`\"']")
	// bracesRe is a pattern in a rule of Traefik 2: {name:pattern}.
	bracesRe = regexp.MustCompile(`\{(?:[A-Za-z0-9_-]+:)?([^{}]*)\}`)
)

// hostsIn are the domains a rule of Traefik names.
func hostsIn(text string) []string {
	var out []string
	for _, rule := range hostRe.FindAllStringSubmatch(text, -1) {
		for _, n := range nameRe.FindAllStringSubmatch(rule[1], -1) {
			out = append(out, strings.ToLower(n[1]))
		}
	}
	return out
}

// patternsIn are the patterns of domains a rule has, without those that take
// every domain: that is how a platform answers what it does not know.
func patternsIn(rule string) []*regexp.Regexp {
	var out []*regexp.Regexp
	for _, m := range hostRegexpRe.FindAllStringSubmatch(rule, -1) {
		text := m[2]
		if strings.Contains(text, "{") && bracesRe.MatchString(text) && !strings.Contains(text, `\.`) {
			var b strings.Builder
			at := 0
			for _, i := range bracesRe.FindAllStringSubmatchIndex(text, -1) {
				b.WriteString(regexp.QuoteMeta(text[at:i[0]]))
				part := text[i[2]:i[3]]
				if part == "" || !strings.Contains(text[i[0]:i[1]], ":") {
					part = ".+"
				}
				b.WriteString("(?:" + part + ")")
				at = i[1]
			}
			text = "^" + b.String() + regexp.QuoteMeta(text[at:]) + "$"
		}
		re, err := regexp.Compile("(?i)" + text)
		if err != nil || re.MatchString("nobody-has-this.dokforge.invalid") && re.MatchString("q7.test") {
			continue
		}
		out = append(out, re)
	}
	return out
}

// add notes a router.
func (t *theirs) add(p Platform, app, rule string, entryPoints, middlewares []string) {
	r := route{app: app, hosts: hostsIn(rule), match: patternsIn(rule)}
	if len(r.hosts) == 0 && len(r.match) == 0 {
		return
	}
	for _, m := range pathRe.FindAllStringSubmatch(rule, -1) {
		for _, q := range quotedRe.FindAllStringSubmatch(m[1], -1) {
			if path := strings.TrimRight(q[1], "/"); path != "" {
				r.paths = append(r.paths, path)
			}
		}
	}
	// Without a name it is at every entry point.
	r.secure = len(entryPoints) == 0 || slices.Contains(entryPoints, p.HTTPS)
	r.plain = slices.Contains(entryPoints, p.HTTP) &&
		!slices.ContainsFunc(middlewares, func(m string) bool { return strings.Contains(strings.ToLower(m), "https") })
	t.routes = append(t.routes, r)
}

// also notes a router that is not for HTTP.
func (t *theirs) also(kind, name, rule string) {
	text := kind + " " + name
	if m := sniRe.FindStringSubmatch(rule); m != nil {
		for _, q := range quotedRe.FindAllStringSubmatch(m[1], -1) {
			if q[1] != "*" {
				text += " (" + q[1] + ")"
			}
		}
	}
	if !slices.Contains(t.more, text) {
		t.more = append(t.more, text)
	}
}

// dynamic is a file of Traefik's.
type dynamic struct {
	HTTP struct {
		Routers map[string]struct {
			Rule        string   `yaml:"rule" toml:"rule"`
			EntryPoints []string `yaml:"entryPoints" toml:"entryPoints"`
			Middlewares []string `yaml:"middlewares" toml:"middlewares"`
		} `yaml:"routers" toml:"routers"`
	} `yaml:"http" toml:"http"`
	TCP, UDP struct {
		Routers map[string]struct {
			Rule string `yaml:"rule" toml:"rule"`
		} `yaml:"routers" toml:"routers"`
	}
}

// file notes what a file of the other proxy's has.
func (t *theirs) file(p Platform, name string, raw []byte) {
	var d dynamic
	var err error
	if strings.HasSuffix(name, ".toml") {
		err = toml.Unmarshal(raw, &d)
	} else {
		err = yaml.Unmarshal(raw, &d)
	}
	if err != nil || len(d.HTTP.Routers) == 0 {
		// A template, or something only Traefik understands: then at least
		// the domains.
		if hosts := hostsIn(string(raw)); len(hosts) > 0 {
			t.routes = append(t.routes, route{app: name, hosts: hosts, match: patternsIn(string(raw)), secure: true})
		}
	}
	for _, r := range d.HTTP.Routers {
		t.add(p, name, r.Rule, r.EntryPoints, r.Middlewares)
	}
	for n, r := range d.TCP.Routers {
		t.also("TCP", n, r.Rule)
	}
	for n := range d.UDP.Routers {
		t.also("UDP", n, "")
	}
}

// labels notes what the labels of a container or a swarm service say.
func (t *theirs) labels(p Platform, app string, labels map[string]string) {
	type router struct {
		rule       string
		entry, mid []string
	}
	routers := map[string]*router{}
	for k, v := range labels {
		k = strings.ToLower(k)
		if rest, ok := strings.CutPrefix(k, "traefik.tcp.routers."); ok && strings.HasSuffix(rest, ".rule") {
			t.also("TCP", strings.TrimSuffix(rest, ".rule"), v)
		}
		if rest, ok := strings.CutPrefix(k, "traefik.udp.routers."); ok {
			name, _, _ := strings.Cut(rest, ".")
			t.also("UDP", name, "")
		}
		rest, ok := strings.CutPrefix(k, "traefik.http.routers.")
		if !ok {
			continue
		}
		name, what, _ := strings.Cut(rest, ".")
		r := routers[name]
		if r == nil {
			r = &router{}
			routers[name] = r
		}
		list := strings.FieldsFunc(v, func(c rune) bool { return c == ',' || c == ' ' })
		switch what {
		case "rule":
			r.rule = v
		case "entrypoints":
			r.entry = list
		case "middlewares":
			r.mid = list
		}
	}
	for _, r := range routers {
		t.add(p, app, r.rule, r.entry, r.mid)
	}
}

// maxTheirs is the largest file of the other platform that is read.
const maxTheirs = 16 << 20

var errOdd = errors.New("not an ordinary file, or too large")

// readTheirs reads a file of the other platform, whose folder every user of
// the server may be able to write to. What is not an ordinary file, such as a
// pipe or a device, would never end, and is refused.
func readTheirs(name string) ([]byte, error) {
	f, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > maxTheirs {
		return nil, fmt.Errorf("%s: %w", name, errOdd)
	}
	return io.ReadAll(io.LimitReader(f, maxTheirs))
}

// theirs are the routes of the other platform's proxy: those in its files, and
// those in the labels of what runs there. What is stopped counts: it may be
// back any moment, and somebody may have stopped it for a last copy.
func (m *Manager) theirs(ctx context.Context) (theirs, error) {
	var out theirs
	dir := m.path(m.Platform.Dir)
	err := filepath.WalkDir(dir, func(name string, e fs.DirEntry, err error) error {
		if errors.Is(err, os.ErrNotExist) && name != dir {
			return nil // it went meanwhile
		}
		if err != nil {
			return err
		}
		ext := strings.ToLower(filepath.Ext(name))
		if e.IsDir() || e.Name() == fileName || ext != ".yml" && ext != ".yaml" && ext != ".toml" {
			return nil
		}
		raw, err := readTheirs(name)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, errOdd) {
			return nil
		}
		if err != nil {
			return err
		}
		out.file(m.Platform, name, raw)
		return nil
	})
	if err != nil {
		return theirs{}, fmt.Errorf("read the folder of %s's proxy: %w", m.Title(), err)
	}
	list, err := m.Docker.ListAllContainers(ctx)
	if err != nil {
		return theirs{}, err
	}
	for _, c := range list {
		if !ours(c) {
			app := c.Name()
			if p := c.Labels[composeProject]; p != "" {
				app = p + "/" + c.Labels[composeService]
			}
			out.labels(m.Platform, app, c.Labels)
		}
	}
	services, err := m.Docker.SwarmServices(ctx)
	if err != nil {
		return theirs{}, err
	}
	for _, s := range services {
		out.labels(m.Platform, s.Spec.Name, s.Spec.Labels)
	}
	slices.Sort(out.more)
	return out, nil
}

// ours reports whether a container is DokForge's.
func ours(c docker.Container) bool {
	return c.Labels["dokforge.managed"] != "" || strings.HasPrefix(c.Name(), "dokforge-")
}

// remember notes the domains the other platform has, and returns all it ever
// had. Such a domain stays there until somebody switches it: an app that is
// gone for a moment, or was stopped to copy its data, must not send its
// visitors to a copy that is not finished.
func (m *Manager) remember(hosts []string) map[string]bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]bool{}
	for _, h := range m.state.Theirs {
		out[h] = true
	}
	before := len(out)
	for _, h := range hosts {
		if len(out) < maxRemembered {
			out[h] = true
		}
	}
	if len(out) == before {
		return out
	}
	m.state.Theirs = m.state.Theirs[:0]
	for h := range out {
		m.state.Theirs = append(m.state.Theirs, h)
	}
	slices.Sort(m.state.Theirs)
	if err := m.save(); err != nil {
		m.Log.Warn("the other platform's domains are not remembered", "err", err)
	}
	return out
}
