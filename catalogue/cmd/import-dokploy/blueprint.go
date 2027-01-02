package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	"go.yaml.in/yaml/v3"

	"github.com/Disdemon/DokForge/catalogue/internal/convert"
	"github.com/Disdemon/DokForge/internal/compose"
)

// blueprint is one of Dokploy's templates: a Compose file, and a
// template.toml with its variables, domains and files.
type blueprint struct {
	Meta struct {
		Name        string            `json:"name"`
		Description string            `json:"description"`
		Logo        string            `json:"logo"`
		Links       map[string]string `json:"links"`
		Tags        []string          `json:"tags"`
	}
	Variables map[string]string
	// Env are the variables the Compose file reads, in order.
	Env   [][2]string
	Web   []web
	Files map[string]string // by path under ../files
	doc   *yaml.Node
}

type web struct {
	Service string `toml:"serviceName"`
	Port    any    `toml:"port"`
	Host    string `toml:"host"`
	Path    string `toml:"path"`
	Strip   bool   `toml:"stripPath"`
	Inside  string `toml:"internalPath"`
}

func (b *blueprint) load(conf, file []byte) error {
	var c struct {
		Variables map[string]any `toml:"variables"`
		Config    struct {
			Domains []web          `toml:"domains"`
			Env     toml.Primitive `toml:"env"`
			Mounts  []struct {
				Path    string `toml:"filePath"`
				Content string `toml:"content"`
			} `toml:"mounts"`
		} `toml:"config"`
	}
	md, err := toml.Decode(string(conf), &c)
	if err != nil {
		return fmt.Errorf("template.toml: %w", err)
	}
	b.Variables = map[string]string{}
	for k, v := range c.Variables {
		b.Variables[k] = fmt.Sprint(v)
	}
	if md.IsDefined("config", "env") {
		var list []string
		var table map[string]any
		if md.PrimitiveDecode(c.Config.Env, &list) == nil {
			for _, line := range list {
				k, v, ok := strings.Cut(line, "=")
				if k = strings.TrimSpace(k); ok && !strings.HasPrefix(k, "#") {
					b.Env = append(b.Env, [2]string{k, unquote(strings.TrimSpace(v))})
				}
			}
		} else if err := md.PrimitiveDecode(c.Config.Env, &table); err != nil {
			return fmt.Errorf("template.toml: env: %w", err)
		}
		for _, k := range slices.Sorted(maps.Keys(table)) {
			b.Env = append(b.Env, [2]string{k, fmt.Sprint(table[k])})
		}
	}
	b.Web, b.Files = c.Config.Domains, map[string]string{}
	for _, m := range c.Config.Mounts {
		if strings.TrimSpace(m.Content) == "" && (path.Ext(m.Path) == "" || slices.Contains([]string{".gitkeep", "empty.txt"}, path.Base(m.Path))) {
			continue // a folder, or what keeps one
		}
		b.Files[strings.TrimPrefix(path.Clean("/"+strings.TrimPrefix(m.Path, "../files")), "/")] = m.Content
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(file, &doc); err != nil || len(doc.Content) == 0 {
		return fmt.Errorf("docker-compose.yml is not valid YAML: %v", err)
	}
	b.doc = doc.Content[0]
	return nil
}

func unquote(s string) string {
	if len(s) > 1 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
		return s[1 : len(s)-1]
	}
	return s
}

// services calls f with each service of the Compose file.
func (b *blueprint) services(f func(name string, body *yaml.Node)) {
	all := convert.MapValue(b.doc, "services")
	if all == nil {
		return
	}
	for i := 0; i+1 < len(all.Content); i += 2 {
		if all.Content[i+1].Kind == yaml.MappingNode {
			f(all.Content[i].Value, all.Content[i+1])
		}
	}
}

// images lists what it runs.
func (b *blueprint) images() []string {
	var out []string
	env := map[string]string{}
	for _, kv := range b.Env {
		env[kv[0]] = kv[1]
	}
	b.services(func(_ string, body *yaml.Node) {
		if n := convert.MapValue(body, "image"); n != nil {
			out = append(out, imageOf(n.Value, env))
		}
	})
	return out
}

var imageVarRe = regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z0-9_]*)(?::?-([^}]*))?\}?`)

// imageOf fills an image's version in from the variables.
func imageOf(image string, env map[string]string) string {
	return imageVarRe.ReplaceAllStringFunc(image, func(m string) string {
		sm := imageVarRe.FindStringSubmatch(m)
		if env[sm[1]] != "" {
			return env[sm[1]]
		}
		return sm[2]
	})
}

// reader fills in Dokploy's ${...}: its helpers, such as ${password:32}, and
// a blueprint's own variables. What is made when the app is deployed becomes
// a sentinel.
type reader struct {
	b       *blueprint
	done    map[string]string
	doing   map[string]bool
	secrets map[string]string // sentinel name -> kind:length
	domains map[string]bool
	inputs  []convert.Input
}

// helpers are the values Dokploy makes that DokForge can too.
var helpers = []string{"domain", "password", "base64", "hash", "email", "username"}

var refRe = regexp.MustCompile(`\$\{([a-zA-Z_][a-zA-Z0-9_]*)(?::([^}]*))?\}`)

// fill resolves the references in a text. key names what it is the value of,
// after which new secrets are called. strict fails on what it does not know,
// which a file's own ${...} may be.
func (r *reader) fill(key, text string, strict bool) (string, error) {
	var firstErr error
	fail := func(format string, args ...any) string {
		if firstErr == nil {
			firstErr = fmt.Errorf(format, args...)
		}
		return ""
	}
	out := refRe.ReplaceAllStringFunc(text, func(m string) string {
		sm := refRe.FindStringSubmatch(m)
		name, arg := sm[1], sm[2]
		// password = "${password}" is the helper, not itself.
		if _, ok := r.b.Variables[name]; ok && arg == "" && !(r.doing[name] && slices.Contains(helpers, name)) {
			v, err := r.variable(name)
			if err != nil {
				return fail("%v", err)
			}
			return v
		}
		length := func(def int) int {
			if n, err := strconv.Atoi(arg); err == nil && n > 0 && n < 1000 {
				return n
			}
			return def
		}
		secret := func(spec string) string {
			id := sentinelName(key)
			for i := 2; r.secrets[id] != ""; i++ {
				id = sentinelName(key) + "_" + strconv.Itoa(i)
			}
			r.secrets[id] = spec
			return convert.Sentinel("GEN_" + id)
		}
		switch name {
		case "domain":
			id := sentinelName(key)
			for i := 2; r.domains[id]; i++ {
				id = sentinelName(key) + "_" + strconv.Itoa(i)
			}
			r.domains[id] = true
			return convert.Sentinel("DOMAIN_" + id)
		case "password":
			return secret("alnum:" + strconv.Itoa(length(32)))
		case "base64":
			return secret("base64:" + strconv.Itoa(length(32)))
		case "hash":
			n := length(8)
			if n%2 != 0 {
				return fail("makes a key of %d hex digits, and DokForge makes them in twos", n)
			}
			return secret("hex:" + strconv.Itoa(n/2))
		case "email":
			if !slices.ContainsFunc(r.inputs, func(in convert.Input) bool { return in.Name == "ADMIN_EMAIL" }) {
				r.inputs = append(r.inputs, convert.Input{Name: "ADMIN_EMAIL", Required: true})
			}
			return convert.InputSentinel("ADMIN_EMAIL")
		case "username":
			return "admin"
		case "uuid":
			return secret("uuid")
		case "jwt":
			spec, err := r.signed(arg)
			if err != nil {
				return fail("%v", err)
			}
			return secret(spec)
		case "timestamp", "timestamps", "timestampms", "randomPort":
			return fail("needs a %s, which DokForge does not make", name)
		}
		if strict {
			return fail("uses ${%s}, which it does not say the value of", name)
		}
		return m
	})
	return out, firstErr
}

var timeRe = regexp.MustCompile(`\$\{timestamps?(ms)?(:[^}]*)?\}`)

// signed says how a token is made from ${jwt:KEY:CLAIMS}, the names of two
// variables. DokForge sets when it was made and ends itself.
func (r *reader) signed(arg string) (string, error) {
	keyName, claimsName, _ := strings.Cut(arg, ":")
	if r.b.Variables[keyName] == "" || r.b.Variables[claimsName] == "" {
		return "", errors.New("needs a jwt that does not say what it is signed with")
	}
	key, err := r.variable(keyName)
	if err != nil {
		return "", err
	}
	m := genRe.FindStringSubmatch(key)
	var claims map[string]any
	if err := json.Unmarshal([]byte(timeRe.ReplaceAllString(r.b.Variables[claimsName], "0")), &claims); err != nil || m == nil {
		return "", errors.New("needs a jwt that DokForge cannot make")
	}
	delete(claims, "iat")
	delete(claims, "exp")
	text, err := json.Marshal(claims)
	return convert.SignedPrefix + m[1] + " " + string(text), err
}

var genRe = regexp.MustCompile(`^` + convert.Sentinel(`(GEN_[A-Z0-9_]+?)`) + `$`)

func (r *reader) variable(name string) (string, error) {
	if v, ok := r.done[name]; ok {
		return v, nil
	}
	if r.doing[name] {
		return "", fmt.Errorf("variable %s refers to itself", name)
	}
	r.doing[name] = true
	v, err := r.fill(name, r.b.Variables[name], true)
	if err != nil {
		return "", err
	}
	r.done[name] = v
	return v, nil
}

var notSentinelRe = regexp.MustCompile(`[^A-Z0-9]+`)

func sentinelName(key string) string {
	return strings.Trim(notSentinelRe.ReplaceAllString(strings.ToUpper(key), "_"), "_")
}

var (
	domainRe = convert.Sentinel(`DOMAIN_[A-Z0-9_]+?`)
	// Dokploy serves an app without TLS until told otherwise, so its files
	// say http; DokForge always has a certificate.
	plainRe    = regexp.MustCompile(`\b(http|ws)://((?:[a-z0-9-]+\.)*` + domainRe + `)`)
	withPortRe = regexp.MustCompile(domainRe + `:[0-9]`)
	hostRe     = regexp.MustCompile(`^((?:[a-z0-9-]+\.)*)` + convert.Sentinel(`DOMAIN_([A-Z0-9_]+?)`) + `$`)
)

func secure(s string) string { return plainRe.ReplaceAllString(s, "${1}s://${2}") }

// convert turns the blueprint into a DokForge template.
func (b *blueprint) convert(name string, pin func(string) (string, error)) (convert.Converted, error) {
	none := convert.Converted{}
	name = compose.ServiceName(name)
	r := &reader{b: b, done: map[string]string{}, doing: map[string]bool{}, secrets: map[string]string{}, domains: map[string]bool{}}

	env := map[string]string{}
	for _, kv := range b.Env {
		v, err := r.fill(kv[0], kv[1], false)
		if err != nil {
			return none, err
		}
		env[kv[0]] = secure(v)
	}
	// A variable may refer to one before it, as in a .env file.
	for _, kv := range b.Env {
		env[kv[0]] = refRe.ReplaceAllStringFunc(env[kv[0]], func(m string) string {
			if v, ok := env[refRe.FindStringSubmatch(m)[1]]; ok {
				return v
			}
			return m
		})
	}
	files := map[string]string{}
	for p, content := range b.Files {
		v, err := r.fill(path.Base(p), content, false)
		if err != nil {
			return none, err
		}
		files[p] = secure(v)
	}

	var pages []convert.Web
	for _, w := range b.Web {
		host, err := r.fill(w.Service+"_domain", w.Host, true)
		if err != nil {
			return none, err
		}
		if w.Inside != "" && w.Inside != "/" {
			return none, fmt.Errorf("answers a path of its domain under another one (%s), which DokForge domains do not", w.Inside)
		}
		if host == "" {
			if host, err = r.fill(w.Service+"_domain", "${domain}", true); err != nil {
				return none, err
			}
		}
		m := hostRe.FindStringSubmatch(host)
		if m == nil {
			return none, fmt.Errorf("its web address %q is not one DokForge can ask for", w.Host)
		}
		port, err := strconv.Atoi(fmt.Sprint(w.Port))
		if err != nil || port < 1 || port > 65535 {
			return none, fmt.Errorf("its port %v is not a number", w.Port)
		}
		pages = append(pages, convert.Web{ID: m[2], Prefix: m[1], Service: w.Service, Port: port,
			Path: strings.TrimSuffix(w.Path, "/"), Strip: w.Strip && strings.Trim(w.Path, "/") != ""})
	}

	convert.Fix(name, b.doc)
	before, after := convert.Jobs(b.doc)
	var prepErr error
	shared, seen := map[string]bool{}, map[string]string{}
	b.services(func(service string, body *yaml.Node) {
		for _, source := range folders(body) {
			shared[source] = shared[source] || seen[source] != "" && seen[source] != service
			seen[source] = service
		}
	})
	b.services(func(service string, body *yaml.Node) {
		if err := prepare(service, body, shared, env, files, pages, pin); err != nil && prepErr == nil {
			prepErr = fmt.Errorf("%s: %w", service, err)
		}
	})
	if prepErr != nil {
		return none, prepErr
	}
	text, err := yaml.Marshal(b.doc)
	if err != nil {
		return none, err
	}
	f, err := compose.Load(text, env)
	if err != nil {
		return none, err
	}
	plans, warnings := compose.Translate(f, compose.Source{Dir: "code", ReadFile: func(p string) ([]byte, error) {
		if v, ok := files[strings.TrimPrefix(p, "files/")]; ok && strings.HasPrefix(p, "files/") {
			return []byte(v), nil
		}
		if p == "code/.env" {
			var out strings.Builder
			for _, kv := range b.Env {
				fmt.Fprintf(&out, "%s='%s'\n", kv[0], strings.ReplaceAll(env[kv[0]], "'", `\'`))
			}
			return []byte(out.String()), nil
		}
		return nil, errors.New("is not in the template")
	}})
	for _, w := range warnings {
		// An unset variable is empty there too.
		if !convert.Benign(w) && !strings.HasSuffix(w, "is not set: it was left empty") {
			return none, errors.New(w)
		}
	}
	for _, p := range plans {
		for _, k := range slices.Sorted(maps.Keys(p.Spec.Env)) {
			v := p.Spec.Env[k]
			p.Spec.Env[k] = secure(v)
			if withPortRe.MatchString(v) {
				return none, fmt.Errorf("%s: %s is its web address with a port, and DokForge serves it at 443 only", p.From, k)
			}
		}
	}
	return convert.Build(convert.App{
		Name: name, Title: titleOf(name, b.Meta.Name), Description: about(b.Meta.Description), Category: category(b.Meta.Tags),
		Website: website(b.Meta.Links), Tags: b.Meta.Tags, Source: Source, Origin: "Dokploy's templates",
		Web: pages, Inputs: r.inputs, Plans: plans, PreDeploy: before, After: after,
		Value: func(name string) (convert.Kind, string, error) {
			if id, ok := strings.CutPrefix(name, "DOMAIN_"); ok {
				if !slices.ContainsFunc(pages, func(w convert.Web) bool { return w.ID == id }) {
					id = pages[0].ID // no page of its own, as in admin@${domain}
				}
				return convert.Domain, id, nil
			}
			if spec, ok := r.secrets[strings.TrimPrefix(name, "GEN_")]; ok {
				return convert.Secret, spec, nil
			}
			return 0, "", fmt.Errorf("uses %s, which it does not say the value of", name)
		},
	})
}

// Keys that change nothing about how the app runs here: DokForge has its own
// networks, names and log limits, and starts and stops containers itself.
var dropped = []string{"expose", "networks", "container_name", "labels", "logging", "stop_grace_period", "stop_signal", "init", "hostname",
	"tmpfs", "ulimits", "platform", "pull_policy", "stdin_open", "tty", "oom_score_adj",
	"read_only", "cap_drop"}

// prepare edits a service of the Compose file before it is translated.
func prepare(service string, body *yaml.Node, shared map[string]bool, env, files map[string]string, pages []convert.Web, pin func(string) (string, error)) error {
	for _, k := range dropped {
		convert.DeleteKey(body, k)
	}
	convert.Relax(body)
	// A name alone passes on the variable of the .env file.
	if n := convert.MapValue(body, "environment"); n != nil {
		for i, v := range n.Content {
			switch {
			case n.Kind == yaml.SequenceNode && !strings.Contains(v.Value, "="):
				v.Value += "=" + strings.ReplaceAll(env[v.Value], "$", "$$")
			case n.Kind == yaml.MappingNode && i%2 == 1 && v.Tag == "!!null":
				*v = yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: strings.ReplaceAll(env[n.Content[i-1].Value], "$", "$$")}
			}
		}
	}
	if n := convert.MapValue(body, "image"); n != nil {
		image, err := pin(imageOf(n.Value, env))
		if err != nil {
			return err
		}
		n.Value = image
	}
	if n := convert.MapValue(body, "security_opt"); n != nil && !slices.ContainsFunc(n.Content, func(v *yaml.Node) bool {
		return !strings.HasPrefix(v.Value, "no-new-privileges")
	}) {
		convert.DeleteKey(body, "security_opt")
	}
	if n := convert.MapValue(body, "ports"); n != nil && n.Kind == yaml.SequenceNode {
		n.Content = slices.DeleteFunc(n.Content, func(v *yaml.Node) bool {
			parts := strings.Split(strings.TrimSuffix(v.Value, "/tcp"), ":")
			inside, err := strconv.Atoi(parts[len(parts)-1])
			// One without a host port is only reachable from inside, and
			// the web address's port is reached through the domain.
			return err == nil && (len(parts) == 1 ||
				slices.ContainsFunc(pages, func(w convert.Web) bool { return w.Service == service && w.Port == inside }))
		})
		if len(n.Content) == 0 {
			convert.DeleteKey(body, "ports")
		}
	}
	n := convert.MapValue(body, "volumes")
	if n == nil || n.Kind != yaml.SequenceNode {
		return nil
	}
	// A folder that services share is one volume, named after it.
	volume := func(source, target string) string {
		if shared[path.Clean(source)] {
			return compose.ServiceName(strings.Trim(path.Base(source), "."))
		}
		return compose.ServiceName(service + "-" + strings.Trim(path.Base(target), "."))
	}
	var kept []*yaml.Node
	for _, v := range n.Content {
		source, rest, ok := strings.Cut(v.Value, ":")
		if v.Kind == yaml.ScalarNode && ok && (strings.HasPrefix(source, "/opt/") || strings.HasPrefix(source, "/srv/")) {
			// The app's own folder on the server: a volume keeps it as well.
			target, _, _ := strings.Cut(rest, ":")
			kept = append(kept, scalar(v, volume(source, target)+":"+target))
			continue
		}
		if v.Kind != yaml.ScalarNode || !ok || !strings.HasPrefix(source, ".") {
			kept = append(kept, v)
			continue
		}
		target, mode, _ := strings.Cut(rest, ":")
		inside, ours := strings.CutPrefix(path.Clean("code/"+source), "files")
		inside = strings.TrimPrefix(inside, "/")
		if _, isFile := files[inside]; ours && isFile {
			kept = append(kept, scalar(v, source+":"+target+":ro"))
			continue
		}
		// A folder: each file the template puts in it, or, with none, a
		// place where the app keeps things.
		var in []string
		for p := range files {
			if ours && (inside == "" || strings.HasPrefix(p, inside+"/")) {
				in = append(in, p)
			}
		}
		slices.Sort(in)
		for _, p := range in {
			kept = append(kept, scalar(v, "../files/"+p+":"+path.Join(target, strings.TrimPrefix(p, inside))+":ro"))
		}
		if len(in) == 0 {
			if path.Ext(target) != "" {
				return fmt.Errorf("mounts %s, a file the template does not have", source)
			}
			if mode == "ro" {
				return fmt.Errorf("mounts %s, a folder the template does not have", source)
			}
			kept = append(kept, scalar(v, volume(source, target)+":"+target))
		}
	}
	n.Content = kept
	return nil
}

// folders are the paths on its server a service mounts.
func folders(body *yaml.Node) []string {
	n := convert.MapValue(body, "volumes")
	if n == nil || n.Kind != yaml.SequenceNode {
		return nil
	}
	var out []string
	for _, v := range n.Content {
		if source, _, ok := strings.Cut(v.Value, ":"); ok && strings.HasPrefix(source, ".") || strings.HasPrefix(source, "/") {
			out = append(out, path.Clean(source))
		}
	}
	return out
}

func scalar(like *yaml.Node, value string) *yaml.Node {
	c := *like
	c.Value = value
	return &c
}

var sentenceRe = regexp.MustCompile(`[^.!?]+(?:[.!?]+(?:\S[^.!?]*[.!?]+)*|$)`)

// about is a description without what it says of the tool it was written for.
func about(s string) string {
	var out []string
	for _, sentence := range sentenceRe.FindAllString(strings.Join(strings.Fields(s), " "), -1) {
		if !strings.Contains(strings.ToLower(sentence), "dokploy") {
			out = append(out, strings.TrimSpace(sentence))
		}
	}
	return strings.Join(out, " ")
}

// titleOf is the name a blueprint gives itself, or a better one we know.
func titleOf(name, given string) string {
	if t := convert.Title(name); given == "" || strings.EqualFold(t, given) || name == "affine" {
		return t
	}
	return given
}

func website(links map[string]string) string {
	for _, k := range []string{"website", "github", "docs"} {
		if u := strings.TrimSpace(links[k]); u != "" {
			return strings.Replace(u, "http://", "https://", 1)
		}
	}
	return ""
}

// category is that of the first tag which says one, most telling first.
func category(tags []string) string {
	for _, c := range categories {
		for _, t := range tags {
			if slices.Contains(c.tags, strings.ToLower(strings.TrimSpace(t))) {
				return c.name
			}
		}
	}
	return "Other"
}

var categories = []struct {
	name string
	tags []string
}{
	{"Search", []string{"search-engine", "metasearch"}},
	{"AI", []string{"ai", "llm", "agents", "ai-agents", "mcp", "rag", "chatbot", "machine-learning", "openai", "llms", "ai-gateway", "vector-database"}},
	{"CMS", []string{"cms", "headless-cms", "blog", "blogging", "website", "wordpress", "website-builder", "forum"}},
	{"Analytics", []string{"analytics", "web-analytics", "business-intelligence", "bi", "data-visualization", "surveys", "forms"}},
	{"Monitoring", []string{"monitoring", "observability", "logging", "logs", "uptime", "metrics", "tracing", "alerting", "status-page"}},
	{"Security", []string{"security", "authentication", "auth", "identity", "sso", "password-manager", "passwords", "secrets", "2fa", "encryption", "bot-protection"}},
	{"Email", []string{"email", "newsletter", "smtp", "mail", "email-marketing"}},
	{"Communication", []string{"chat", "messaging", "communication", "support", "helpdesk", "customer-support", "notifications", "video-conferencing", "social", "social-media"}},
	{"Media", []string{"media", "streaming", "video", "music", "photos", "images", "audio", "movies", "tv", "ebooks", "books", "rss", "podcast", "gaming", "games", "torrent", "torrents", "download-manager", "manga", "comics"}},
	{"Automation", []string{"automation", "workflow", "workflows", "low-code", "no-code", "scraping", "crawler", "scheduler", "home-automation", "iot"}},
	{"Database", []string{"database", "databases", "postgres", "postgresql", "mysql", "mongodb", "redis", "sql", "nosql", "cache", "database-management", "backend"}},
	{"Development", []string{"developer-tools", "development", "devops", "git", "api", "ci-cd", "testing", "code", "ide", "devtools", "programming", "message-queue", "queue", "webhooks", "feature-flags", "feature-flag", "localization", "translation", "webserver"}},
	{"Finance", []string{"finance", "budgeting", "invoicing", "accounting", "e-commerce", "ecommerce", "erp", "crm", "business", "payments"}},
	{"Storage", []string{"storage", "file-sharing", "files", "backup", "s3", "cloud", "object-storage", "sync", "file-manager", "cloud-storage", "file-storage", "image-hosting"}},
	{"Networking", []string{"dns", "networking", "vpn", "proxy", "reverse-proxy", "ddos-guard"}},
	{"Productivity", []string{"productivity", "notes", "documentation", "wiki", "knowledge-base", "project-management", "collaboration", "bookmarks", "dashboard", "calendar", "tasks", "documents", "pdf", "kanban", "scheduling", "education", "office", "time-tracking", "management", "tools", "utilities", "homelab", "task-tracking", "hr-management", "form", "survey", "url-shortener", "link-shortener", "diagrams", "visualization",
		"notepad", "asset-tracking", "inventory", "event", "design", "q-and-a", "search"}},
	{"Health", []string{"health", "fitness", "recipes", "food"}},
}
