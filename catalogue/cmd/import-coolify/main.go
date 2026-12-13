// Command import-coolify converts Coolify's Compose templates
// (https://github.com/coollabsio/coolify/tree/main/templates/compose,
// Apache-2.0) into Slipway community templates: a template.toml and a
// slipway.toml per app, in catalogue/templates. Each one it writes loads
// as Slipway checks every template; the rest are listed in a report with
// the reason. See docs/adr/0038-community-templates.md.
//
//	go run ./catalogue/cmd/import-coolify -from ../coolify/templates/compose -out catalogue/templates
package main

import (
	"bytes"
	"cmp"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing/fstest"

	"github.com/BurntSushi/toml"
	"go.yaml.in/yaml/v3"

	"github.com/Disdemon/Slipway/internal/compose"
	"github.com/Disdemon/Slipway/internal/state"
	"github.com/Disdemon/Slipway/templates"
)

// Source is the credit every converted template carries.
const Source = "Converted from Coolify's templates (Apache-2.0), github.com/coollabsio/coolify"

func main() {
	from := flag.String("from", "", "Coolify's templates/compose folder")
	out := flag.String("out", "catalogue/templates", "where to write the templates")
	report := flag.String("report", "catalogue/import-report.md", "where to write what was left out and why")
	flag.Parse()
	if *from == "" {
		fmt.Fprintln(os.Stderr, "usage: import-coolify -from coolify/templates/compose [-out catalogue/templates]")
		os.Exit(2)
	}
	entries, err := os.ReadDir(*from)
	if err != nil {
		fail(err)
	}
	verified, err := templates.All()
	if err != nil {
		fail(err)
	}
	var skipped []string
	written := 0
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".yaml")
		if !ok {
			name, ok = strings.CutSuffix(e.Name(), ".yml")
		}
		if !ok || e.IsDir() {
			continue
		}
		src, err := os.ReadFile(filepath.Join(*from, e.Name()))
		if err != nil {
			fail(err)
		}
		files, err := Convert(name, src)
		if err == nil && slices.ContainsFunc(verified, func(t templates.Template) bool { return t.Name == files.Name }) {
			err = errors.New("Slipway has a verified template of it")
		}
		if err != nil {
			skipped = append(skipped, fmt.Sprintf("- %s: %v", name, err))
			continue
		}
		dir := filepath.Join(*out, files.Name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fail(err)
		}
		for f, content := range files.Files {
			if err := os.WriteFile(filepath.Join(dir, f), []byte(content), 0o644); err != nil {
				fail(err)
			}
		}
		written++
	}
	var r bytes.Buffer
	fmt.Fprintf(&r, "# Coolify import report\n\nWritten by `go run ./catalogue/cmd/import-coolify`. %d templates converted, %d left out:\n\n",
		written, len(skipped))
	r.WriteString(strings.Join(skipped, "\n"))
	r.WriteString("\n")
	if err := os.WriteFile(*report, r.Bytes(), 0o644); err != nil {
		fail(err)
	}
	fmt.Printf("%d converted, %d left out (see %s)\n", written, len(skipped), *report)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

// Converted is one converted template: its folder name and files.
type Converted struct {
	Name  string
	Files map[string]string
}

// header is what a Coolify template says about itself in its first
// comments.
type header struct {
	documentation, slogan, category, logo string
	tags                                  []string
	port                                  int
	ignore                                bool
}

func readHeader(src []byte) header {
	var h header
	for _, line := range strings.Split(string(src), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "#") {
			if line != "" {
				break
			}
			continue
		}
		k, v, ok := strings.Cut(strings.TrimSpace(strings.TrimPrefix(line, "#")), ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "documentation":
			h.documentation, _, _ = strings.Cut(v, " ")
		case "slogan":
			h.slogan = v
		case "category":
			h.category = v
		case "tags":
			for _, t := range strings.Split(v, ",") {
				h.tags = append(h.tags, strings.TrimSpace(t))
			}
		case "logo":
			h.logo = v
		case "port":
			h.port, _ = strconv.Atoi(v)
		case "ignore":
			h.ignore = v == "true"
		}
	}
	return h
}

// A domain a Coolify template asks for: SERVICE_URL_<ID>_<PORT> or
// SERVICE_FQDN_<ID>_<PORT> declared in a service's environment.
type domainDecl struct {
	id      string // ID, as in the variable
	service string // the Compose service that declares it
	port    int
	input   string // the template input it becomes
}

var (
	declRe = regexp.MustCompile(`^SERVICE_(?:URL|FQDN)_([A-Z0-9_]+?)(?:_(\d+))?$`)
	// Coolify's generated values: SERVICE_<KIND>_<ID>.
	magicRe  = regexp.MustCompile(`^SERVICE_(URL|FQDN|USER|PASSWORD_64|PASSWORD|HEX_64|HEX_32|HEX_128|BASE64_64|BASE64_128|BASE64|REALBASE64_64|REALBASE64_128|REALBASE64)_([A-Z0-9_]+)$`)
	plainVar = regexp.MustCompile(`^\$\{?([A-Za-z_][A-Za-z0-9_]*)\}?$`)
	// ${VAR:-default} or ${VAR-default}, whose default other uses share.
	defaultRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*):?-([^}$]*)\}`)
)

// inputVar is a variable the person deploying gives: one the template
// requires (${VAR:?}) or uses with no default anywhere.
type inputVar struct {
	name     string
	required bool
}

// sentinel stands for a Coolify variable while the Compose file is
// translated, so its interpolation leaves it alone.
const sentinelPrefix, sentinelSuffix = "ZZSLIPWAYZZ", "ZZEND"

var sentinelRe = regexp.MustCompile(sentinelPrefix + `([A-Z0-9_]+?)` + sentinelSuffix)

// Convert turns one Coolify template into a Slipway one.
func Convert(file string, src []byte) (Converted, error) {
	h := readHeader(src)
	if h.ignore {
		return Converted{}, errors.New("marked ignore in Coolify")
	}
	tpl := compose.ServiceName(file)
	if !state.ValidStackName(tpl) {
		return Converted{}, fmt.Errorf("%q is not a stack name", tpl)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil || len(doc.Content) == 0 {
		return Converted{}, fmt.Errorf("not valid YAML: %v", err)
	}
	// Coolify's variables belong to the whole template: a default given
	// in one service applies wherever the variable is used.
	defaults := map[string]string{}
	for _, m := range defaultRe.FindAllStringSubmatch(string(src), -1) {
		if _, ok := defaults[m[1]]; !ok && !strings.HasPrefix(m[1], "SERVICE_") {
			defaults[m[1]] = m[2]
		}
	}
	decls, optional, err := prepare(doc.Content[0], h.port, defaults)
	if err != nil {
		return Converted{}, err
	}
	if len(decls) == 0 {
		return Converted{}, errors.New("has no web address (SERVICE_URL_...): Slipway templates answer at a domain")
	}
	text, err := yaml.Marshal(doc.Content[0])
	if err != nil {
		return Converted{}, err
	}
	text, inputs, err := sentinels(text, defaults)
	if err != nil {
		return Converted{}, err
	}
	f, err := compose.Load(text, defaults)
	if err != nil {
		return Converted{}, err
	}
	plans, warnings := compose.Translate(f, compose.Source{})
	for _, w := range warnings {
		if !benign(w) {
			return Converted{}, errors.New(w)
		}
	}
	return build(tpl, h, decls, optional, inputs, plans)
}

// prepare edits a template's YAML before it is translated: it takes out
// the domains it declares and Coolify's own keys, and variables that are
// only an unset ${VAR}, which the person deploying can add later.
func prepare(root *yaml.Node, headerPort int, defaults map[string]string) ([]domainDecl, []string, error) {
	services := mapValue(root, "services")
	if services == nil || services.Kind != yaml.MappingNode {
		return nil, nil, errors.New("has no services")
	}
	var decls []domainDecl
	optional := map[string]bool{}
	for i := 0; i+1 < len(services.Content); i += 2 {
		svc, body := services.Content[i].Value, services.Content[i+1]
		if body.Kind != yaml.MappingNode {
			continue
		}
		deleteKey(body, "exclude_from_hc")
		env := mapValue(body, "environment")
		if env == nil {
			continue
		}
		keep := func(key, value string, hasValue bool) (bool, error) {
			if m := declRe.FindStringSubmatch(key); m != nil && (!hasValue || value == "" || value == "/") {
				port, _ := strconv.Atoi(m[2])
				if port == 0 {
					port = cmp.Or(headerPort, 80)
				}
				decls = append(decls, domainDecl{id: m[1], service: svc, port: port})
				return false, nil
			} else if m != nil {
				return false, fmt.Errorf("serves %s at a path (%s), which Slipway domains do not have", key, value)
			}
			if pm := plainVar.FindStringSubmatch(value); pm != nil && !strings.HasPrefix(pm[1], "SERVICE_") {
				if _, ok := defaults[pm[1]]; !ok {
					optional[key] = true
					return false, nil
				}
			}
			if !hasValue && !strings.HasPrefix(key, "SERVICE_") {
				// A bare name passes the variable from Coolify's shell.
				if _, ok := defaults[key]; ok {
					return true, nil
				}
				optional[key] = true
				return false, nil
			}
			return true, nil
		}
		switch env.Kind {
		case yaml.SequenceNode:
			var kept []*yaml.Node
			for _, n := range env.Content {
				k, v, has := strings.Cut(n.Value, "=")
				ok, err := keep(strings.TrimSpace(k), strings.TrimSpace(v), has)
				if err != nil {
					return nil, nil, err
				}
				if ok {
					kept = append(kept, n)
				}
			}
			env.Content = kept
		case yaml.MappingNode:
			var kept []*yaml.Node
			for j := 0; j+1 < len(env.Content); j += 2 {
				k, v := env.Content[j].Value, env.Content[j+1]
				ok, err := keep(k, v.Value, v.Tag != "!!null" && v.Value != "")
				if err != nil {
					return nil, nil, err
				}
				if ok {
					kept = append(kept, env.Content[j], v)
				}
			}
			env.Content = kept
		}
	}
	return decls, slices.Sorted(maps.Keys(optional)), nil
}

func mapValue(n *yaml.Node, key string) *yaml.Node {
	if n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

func deleteKey(n *yaml.Node, key string) {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			n.Content = append(n.Content[:i], n.Content[i+2:]...)
			return
		}
	}
}

// sentinels replaces each use of a Coolify variable ($SERVICE_X, ${SERVICE_X}
// or ${SERVICE_X:-default}) with a sentinel, and each use of a variable with
// no default anywhere, or a required one (${VAR:?}), with an input's
// sentinel. $$ stays a literal $.
func sentinels(text []byte, defaults map[string]string) ([]byte, []inputVar, error) {
	var inputs []inputVar
	addInput := func(name string, required bool) {
		for i := range inputs {
			if inputs[i].name == name {
				inputs[i].required = inputs[i].required || required
				return
			}
		}
		inputs = append(inputs, inputVar{name: name, required: required})
	}
	var out bytes.Buffer
	s := string(text)
	for i := 0; i < len(s); i++ {
		if s[i] != '$' {
			out.WriteByte(s[i])
			continue
		}
		if i+1 < len(s) && s[i+1] == '$' {
			out.WriteString("$$")
			i++
			continue
		}
		rest := s[i+1:]
		braced := strings.HasPrefix(rest, "{")
		if braced {
			rest = rest[1:]
		}
		j := 0
		for j < len(rest) && (rest[j] == '_' || rest[j] >= 'A' && rest[j] <= 'Z' || rest[j] >= '0' && rest[j] <= '9') {
			j++
		}
		name := rest[:j]
		if name == "" || name[0] >= '0' && name[0] <= '9' {
			out.WriteByte('$')
			continue
		}
		end := i + 1 + j
		modifier := ""
		if braced {
			close := strings.IndexByte(rest[j:], '}')
			if close < 0 {
				return nil, nil, fmt.Errorf("${%s is not closed", name)
			}
			modifier = rest[j : j+close]
			end = i + 2 + j + close + 1
		}
		switch {
		case strings.HasPrefix(name, "SERVICE_"):
			out.WriteString(sentinelPrefix + name + sentinelSuffix)
		case strings.HasPrefix(modifier, ":?") || strings.HasPrefix(modifier, "?"):
			addInput(name, true)
			out.WriteString(sentinelPrefix + "INPUT_" + name + sentinelSuffix)
		case modifier == "":
			if _, ok := defaults[name]; ok {
				out.WriteString(s[i:end]) // interpolated from the shared default
				break
			}
			addInput(name, false)
			out.WriteString(sentinelPrefix + "INPUT_" + name + sentinelSuffix)
		default:
			out.WriteString(s[i:end]) // ${VAR:-default}: interpolated
		}
		i = end - 1
	}
	return out.Bytes(), inputs, nil
}

// benign says whether a translation warning still leaves the app as
// Coolify runs it.
func benign(w string) bool {
	for _, ok := range []string{
		"healthcheck is not supported",
		"depends_on",
		"runs as ", // a Compose name Slipway spells otherwise; renamed below anyway
		"database Slipway runs and backs up",
		"runs as written, without backups",
		"restart: ",
	} {
		if strings.Contains(w, ok) {
			return true
		}
	}
	return false
}

// file is a slipway.toml as the converter writes it.
type file struct {
	Services  map[string]*service  `toml:"services,omitempty"`
	Databases map[string]*database `toml:"databases,omitempty"`
}

type service struct {
	Image   string            `toml:"image"`
	Command []string          `toml:"command,omitempty"`
	Domains []string          `toml:"domains,omitempty"`
	Volumes []string          `toml:"volumes,omitempty"`
	Secrets []string          `toml:"secrets,omitempty"`
	Memory  string            `toml:"memory,omitempty"`
	Env     map[string]string `toml:"env,omitempty"`
}

type database struct {
	Engine  string            `toml:"engine"`
	Version string            `toml:"version,omitempty"`
	Env     map[string]string `toml:"env,omitempty"`
}

type meta struct {
	Title       string                       `toml:"title"`
	Description string                       `toml:"description"`
	Category    string                       `toml:"category"`
	Website     string                       `toml:"website"`
	Tags        []string                     `toml:"tags,omitempty"`
	Source      string                       `toml:"source"`
	Inputs      []templates.Input            `toml:"inputs,omitempty"`
	Generate    map[string]map[string]string `toml:"generate,omitempty"`
	Show        []string                     `toml:"show,omitempty"`
	Notes       string                       `toml:"notes"`
	Check       templates.Check              `toml:"check"`
}

func build(tpl string, h header, decls []domainDecl, optional []string, inputs []inputVar, plans []compose.Plan) (Converted, error) {
	byFrom := map[string]*compose.Plan{}
	for i := range plans {
		byFrom[plans[i].From] = &plans[i]
	}
	// The main service is the one whose domain is the template's own, or
	// the first that has one.
	main := decls[0].service
	for _, d := range decls {
		if compose.ServiceName(d.service) == tpl || (h.port != 0 && d.port == h.port && compose.ServiceName(main) != tpl) {
			main = d.service
		}
	}
	// Services are named after the template, so two apps' services do not
	// clash in one environment.
	names := map[string]string{}
	taken := func(n string) bool { return slices.Contains(slices.Collect(maps.Values(names)), n) }
	for _, p := range plans {
		n := tpl
		if p.From != main {
			n = compose.ServiceName(p.From)
			if n != tpl && !strings.HasPrefix(n, tpl+"-") {
				n = tpl + "-" + n
			}
			// A long name is shortened: a database to -db, -db2 and so on.
			if p.Database != nil && !state.ValidServiceName(n) {
				n = tpl + "-db"
				for i := 2; taken(n); i++ {
					n = tpl + "-db" + strconv.Itoa(i)
				}
			}
		}
		if !state.ValidServiceName(n) {
			return Converted{}, fmt.Errorf("service %s would be named %s, which is too long", p.From, n)
		}
		if taken(n) {
			return Converted{}, fmt.Errorf("two services would be named %s", n)
		}
		names[p.From] = n
	}
	for _, d := range decls {
		if byFrom[d.service] == nil {
			return Converted{}, fmt.Errorf("service %s, which has its web address, was left out", d.service)
		}
	}

	// Inputs: domain for the main service, another for each other one.
	m := meta{Source: Source, Generate: map[string]map[string]string{}}
	inputOf := map[string]string{} // ID -> input key
	domains := map[string][]string{}
	for i := range decls {
		d := &decls[i]
		key := "domain"
		if d.service != main {
			key = strings.ReplaceAll(names[d.service], "-", "_") + "_domain"
			if len(key) > 32 {
				return Converted{}, fmt.Errorf("input %s is too long", key)
			}
		}
		if prev, ok := inputOf[d.id]; ok && prev != key {
			return Converted{}, fmt.Errorf("SERVICE_URL_%s is declared by two services", d.id)
		}
		d.input, inputOf[d.id] = key, key
		host := "{{" + key + "}}"
		if d.port != 80 {
			host += ":" + strconv.Itoa(d.port)
		}
		if !slices.Contains(domains[d.service], host) {
			domains[d.service] = append(domains[d.service], host)
		}
		if key != "domain" && !slices.ContainsFunc(m.Inputs, func(in templates.Input) bool { return in.Key == key }) {
			m.Inputs = append(m.Inputs, templates.Input{Key: key, Label: "Domain for " + names[d.service], Kind: "domain",
				Hint: "Another domain pointed at your servers."})
		}
	}
	if len(domains[main]) > 1 {
		return Converted{}, errors.New("its main service has more than one web address")
	}

	// Variables the template needs from the person deploying it.
	inputKeys := map[string]string{}
	for _, in := range inputs {
		key := strings.ToLower(in.name)
		if !regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`).MatchString(key) || key == "domain" {
			return Converted{}, fmt.Errorf("variable %s cannot be an input", in.name)
		}
		kind := "text"
		if strings.Contains(key, "email") {
			kind = "email"
		}
		inputKeys[in.name] = key
		m.Inputs = append(m.Inputs, templates.Input{Key: key, Label: in.name, Kind: kind, Optional: !in.required,
			Hint: map[bool]string{true: "Required by the app.", false: "Optional: leave it empty if you do not use it."}[in.required]})
	}

	// What each Coolify variable becomes: a database's own password, a
	// fixed user name, a domain, or a secret generated on the first
	// service that uses it, which the others refer to.
	values := map[string]string{}
	for _, p := range plans {
		if p.Database == nil {
			continue
		}
		for k, v := range p.Secrets {
			if sm := sentinelRe.FindStringSubmatch(v); sm != nil && sm[0] == v {
				values[sm[1]] = "${{" + names[p.From] + "." + k + "}}"
			} else if v != "" && !sentinelRe.MatchString(v) {
				for _, q := range plans {
					for _, ev := range q.Spec.Env {
						if q.From != p.From && strings.Contains(ev, v) {
							return Converted{}, fmt.Errorf("%s's password is written into the file, and %s uses it", p.From, q.From)
						}
					}
				}
			}
		}
	}
	order := slices.Clone(plans)
	slices.SortStableFunc(order, func(a, b compose.Plan) int {
		switch {
		case a.From == main && b.From != main:
			return -1
		case b.From == main && a.From != main:
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	secretsOf := map[string][]string{}
	resolve := func(p compose.Plan, key, v string) (string, error) {
		var err error
		out := sentinelRe.ReplaceAllStringFunc(v, func(s string) string {
			name := sentinelRe.FindStringSubmatch(s)[1]
			if got, ok := values[name]; ok {
				return got
			}
			if v, ok := strings.CutPrefix(name, "INPUT_"); ok {
				return "{{" + inputKeys[v] + "}}"
			}
			mm := magicRe.FindStringSubmatch(name)
			if mm == nil {
				err = fmt.Errorf("uses %s, which Slipway does not make", name)
				return ""
			}
			kind, id := mm[1], mm[2]
			switch kind {
			case "URL", "FQDN":
				id = strings.TrimRight(regexp.MustCompile(`_\d+$`).ReplaceAllString(id, ""), "_")
				in, ok := inputOf[id]
				if !ok {
					err = fmt.Errorf("uses SERVICE_%s_%s, which no service declares", kind, id)
					return ""
				}
				if kind == "URL" {
					return "https://{{" + in + "}}"
				}
				return "{{" + in + "}}"
			case "USER":
				u := strings.ToLower(regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(id, ""))
				if u == "" || u == "root" || u[0] >= '0' && u[0] <= '9' {
					u = "app"
				}
				values[name] = u
				return u
			}
			spec := map[string]string{
				"PASSWORD": "alnum:32", "PASSWORD_64": "alnum:64", "HEX_32": "hex:16", "HEX_64": "hex:32", "HEX_128": "hex:64",
				"BASE64": "base64:24", "BASE64_64": "base64:48", "BASE64_128": "base64:96",
				"REALBASE64": "base64:24", "REALBASE64_64": "base64:48", "REALBASE64_128": "base64:96",
			}[kind]
			// The first service using it keeps it as a secret: under the
			// variable's own name when that is all its value, otherwise
			// under the Coolify name without SERVICE_.
			owner := names[p.From]
			secret := strings.TrimPrefix(name, "SERVICE_")
			if s == v && key != "" {
				secret = key
			}
			if p.Database != nil {
				err = fmt.Errorf("database %s uses %s for something other than its password", p.From, name)
				return ""
			}
			if m.Generate[owner] == nil {
				m.Generate[owner] = map[string]string{}
			}
			m.Generate[owner][secret] = spec
			secretsOf[owner] = append(secretsOf[owner], secret)
			values[name] = "${{" + owner + "." + secret + "}}"
			if secret == key {
				return "" // the variable is the secret itself
			}
			return values[name]
		})
		return out, err
	}

	var f file
	f.Services, f.Databases = map[string]*service{}, map[string]*database{}
	for _, p := range order {
		n := names[p.From]
		env := map[string]string{}
		for _, k := range slices.Sorted(maps.Keys(p.Spec.Env)) {
			v, err := resolve(p, k, p.Spec.Env[k])
			if err != nil {
				return Converted{}, fmt.Errorf("%s: %w", p.From, err)
			}
			if v == "" && sentinelRe.MatchString(p.Spec.Env[k]) && slices.Contains(secretsOf[n], k) {
				continue // became a secret
			}
			env[k] = rewriteHosts(k, v, names)
		}
		if p.Database != nil {
			d := &database{Engine: p.Database.Engine, Version: p.Database.Version}
			if len(env) > 0 {
				d.Env = env
			}
			f.Databases[n] = d
			continue
		}
		s := &service{Image: p.Spec.Image, Domains: domains[p.From]}
		if s.Image == "" {
			return Converted{}, fmt.Errorf("%s has no image", p.From)
		}
		if sentinelRe.MatchString(s.Image) {
			return Converted{}, fmt.Errorf("%s's image is chosen by a variable", p.From)
		}
		for _, a := range p.Spec.Command {
			v, err := resolve(p, "", a)
			if err != nil {
				return Converted{}, fmt.Errorf("%s: %w", p.From, err)
			}
			v = rewriteHosts("", v, names)
			if strings.Contains(v, "${{") || strings.Contains(v, "{{") {
				return Converted{}, fmt.Errorf("%s's command uses another service's address or a generated value, which Slipway fills into variables only", p.From)
			}
			s.Command = append(s.Command, v)
		}
		if len(p.Spec.Ports) > 0 {
			return Converted{}, fmt.Errorf("%s publishes a port on its server, which could clash with another app's", p.From)
		}
		for _, v := range p.Spec.Volumes {
			vol := strings.TrimPrefix(strings.TrimPrefix(v.Name, compose.ServiceName(p.From)+"-"), tpl+"-")
			vol = n + "-" + cmp.Or(vol, "data")
			if !state.ValidServiceName(vol) {
				vol = n + "-data"
				for i := 2; slices.ContainsFunc(s.Volumes, func(e string) bool { return strings.HasPrefix(e, vol+":") }); i++ {
					vol = n + "-data" + strconv.Itoa(i)
				}
			}
			entry := vol + ":" + v.Path
			if v.ReadOnly {
				entry += ":ro"
			}
			s.Volumes = append(s.Volumes, entry)
		}
		if p.Spec.MemoryBytes > 0 {
			s.Memory = strconv.FormatInt(p.Spec.MemoryBytes>>20, 10) + "m"
		}
		if len(env) > 0 {
			s.Env = env
		}
		f.Services[n] = s
	}
	for n, keys := range secretsOf {
		slices.Sort(keys)
		f.Services[n].Secrets = slices.Compact(keys)
		for _, k := range f.Services[n].Secrets {
			if strings.Contains(k, "PASSWORD") && !strings.Contains(k, "DB") && !strings.Contains(k, "DATABASE") {
				m.Show = append(m.Show, n+"."+k)
			}
		}
	}
	slices.Sort(m.Show)
	if len(f.Databases) == 0 {
		f.Databases = nil
	}

	m.Title = title(tpl)
	m.Description = cmp.Or(h.slogan, m.Title)
	if len(m.Description) > 400 {
		m.Description = m.Description[:397] + "..."
	}
	m.Category = categoryOf(h.category)
	m.Website = h.documentation
	if !strings.HasPrefix(m.Website, "https://") {
		return Converted{}, fmt.Errorf("its documentation link %q is not https", m.Website)
	}
	for _, t := range h.tags {
		t = strings.Trim(regexp.MustCompile(`[^a-z0-9-]+`).ReplaceAllString(strings.ToLower(t), "-"), "-")
		if t != "" && len(t) <= 24 && !slices.Contains(m.Tags, t) && len(m.Tags) < 12 {
			m.Tags = append(m.Tags, t)
		}
	}
	notes := []string{"A community template converted from Coolify's catalogue; Slipway has not deploy-tested it."}
	notes = append(notes, "Open https://{{domain}} once it is running.")
	if len(optional) > 0 {
		notes = append(notes, "Optional settings it reads, which you can add on the Variables tab: "+strings.Join(optional, ", ")+".")
	}
	m.Notes = strings.Join(notes, "\n")
	m.Check = templates.Check{Path: "/"}

	var mt, st bytes.Buffer
	if err := toml.NewEncoder(&mt).Encode(m); err != nil {
		return Converted{}, err
	}
	st.WriteString("# " + m.Title + ": " + Source + ".\n\n")
	if err := toml.NewEncoder(&st).Encode(f); err != nil {
		return Converted{}, err
	}
	out := Converted{Name: tpl, Files: map[string]string{"template.toml": mt.String(), "slipway.toml": st.String()}}
	// It must load as every template does.
	fsys := fstest.MapFS{}
	for k, v := range out.Files {
		fsys[tpl+"/"+k] = &fstest.MapFile{Data: []byte(v)}
	}
	if _, err := templates.Load(fsys); err != nil {
		return Converted{}, err
	}
	return out, nil
}

// rewriteHosts points the Compose names of other services in a value at
// their Slipway names: a value that is only a name, for a variable whose
// name says it is a host, and a name in an address, as in @db:5432 or
// //db/.
func rewriteHosts(key, v string, names map[string]string) string {
	hostKey := regexp.MustCompile(`(?i)(host|hostname|server|addr|address|endpoint)$`).MatchString(key)
	for _, old := range slices.Sorted(maps.Keys(names)) {
		n := names[old]
		if old == n {
			continue
		}
		ref := "${{" + n + "." + state.VarPrivateHost + "}}"
		if v == old {
			if hostKey {
				v = ref
			}
			continue
		}
		// In an address only: //name, @name, or name:port.
		q := regexp.QuoteMeta(old)
		re := regexp.MustCompile(`(//|@)` + q + `(:[0-9]|/|$|[,;\s"')?])|(^|[=,;\s"'(])` + q + `(:[0-9])`)
		v = re.ReplaceAllString(v, "${1}${3}"+strings.ReplaceAll(ref, "$", "$$")+"${2}${4}")
	}
	return v
}

func title(name string) string {
	words := strings.Split(name, "-")
	for i, w := range words {
		if w != "" {
			words[i] = strings.ToUpper(w[:1]) + w[1:]
		}
	}
	return strings.Join(words, " ")
}

// categoryOf maps Coolify's category to the gallery's: the verified
// templates' categories, and a few more. The first of a list is used.
func categoryOf(c string) string {
	c, _, _ = strings.Cut(strings.ToLower(strings.TrimSpace(c)), ",")
	switch c {
	case "ai", "mcp":
		return "AI"
	case "cms":
		return "CMS"
	case "devtools", "developer-tools", "development", "git", "api", "backend":
		return "Development"
	case "auth", "security":
		return "Security"
	case "messaging", "communication", "helpdesk":
		return "Communication"
	case "email", "mail":
		return "Email"
	case "rss", "media":
		return "Media"
	case "database":
		return "Database"
	case "proxy", "monitoring":
		return "Monitoring"
	case "analytics", "automation", "finance", "health", "productivity", "search", "storage":
		return strings.ToUpper(c[:1]) + c[1:]
	case "documentation":
		return "Productivity"
	}
	return "Other"
}
