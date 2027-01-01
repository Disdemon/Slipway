// Package convert turns apps described for another tool, once they are
// Compose plans, into DokForge community templates. The importers in
// catalogue/cmd read each tool's own files. See
// docs/adr/0038-community-templates.md.
package convert

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing/fstest"

	"github.com/BurntSushi/toml"
	"go.yaml.in/yaml/v3"

	"github.com/Disdemon/DokForge/internal/compose"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/templates"
)

// Converted is one converted template: its folder name and files.
type Converted struct {
	Name  string
	Files map[string]string
}

// Input is a variable the person deploying gives: one the app requires, or
// one that has no default anywhere.
type Input struct {
	Name     string
	Required bool
	Default  string
}

// A sentinel stands for a value the other tool fills in, such as a password
// it makes or the app's domain, while the Compose file is translated: its
// interpolation leaves a sentinel alone, and Build asks App.Value what each
// one is.
const sentinelPrefix, sentinelSuffix = "ZZDOKFORGEZZ", "ZZEND"

var sentinelRe = regexp.MustCompile(sentinelPrefix + `([A-Z0-9_]+?)` + sentinelSuffix)

// SignedPrefix starts what Value says of a token: jwt:KEY {claims}, with the
// name of the sentinel of the key that signs it.
const SignedPrefix = "jwt:"

// Sentinel is the one of a name in capitals, digits and _.
func Sentinel(name string) string { return sentinelPrefix + name + sentinelSuffix }

// InputSentinel is the one of a value the person deploying gives.
func InputSentinel(name string) string { return Sentinel("INPUT_" + name) }

// Kind is what a value the other tool fills in is.
type Kind int

const (
	// Domain is a domain, whose ID Value gives.
	Domain Kind = iota
	// Address is a domain with https:// before it.
	Address
	// Literal is a fixed text.
	Literal
	// Secret is made when the app is deployed: KIND:LENGTH, as in a
	// template.toml's [generate].
	Secret
)

// Web is an address the app answers at.
type Web struct {
	// ID names the domain: two with the same ID are the same domain.
	ID string
	// Prefix, such as "api.", makes it a subdomain of it.
	Prefix  string
	Service string // the Compose service that answers
	Port    int
	// Path, such as /api, is the part of the domain it answers; empty means
	// all of it that no path takes. Strip keeps Path from it.
	Path  string
	Strip bool
}

// App is an app to convert.
type App struct {
	// Name is its folder in the catalogue, and its main service's name.
	Name                                  string
	Title, Description, Category, Website string
	Tags                                  []string
	// Source credits where it comes from; Origin is what that is called in
	// its notes.
	Source, Origin string
	// Port, if known, is its main service's.
	Port int
	Web  []Web
	// Optional names settings it reads that the converted app leaves out.
	Optional []string
	Inputs   []Input
	Plans    []compose.Plan
	// PreDeploy are the commands of Jobs, by service.
	PreDeploy map[string]string
	// After is what a service waits for only to start in order, which does
	// not tell it where that is.
	After map[string][]string
	// Value says what a sentinel's name stands for.
	Value func(name string) (Kind, string, error)
}

// MapValue is the value of a key of a YAML mapping, or nil.
func MapValue(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

// DeleteKey takes a key out of a YAML mapping.
func DeleteKey(n *yaml.Node, key string) {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			n.Content = append(n.Content[:i], n.Content[i+2:]...)
			return
		}
	}
}

// Relax takes out of a Compose service what changes little about how an app
// runs: the server's time zone, more shared memory than Docker's 64 MB, which
// a database wants for large queries only, a name for its host, when it keeps
// no files under it, and that the image is for x86 only. A folder beside the
// file, which starts empty, becomes a volume.
func Relax(body *yaml.Node) {
	image := ""
	if n := MapValue(body, "image"); n != nil {
		image = n.Value
	}
	// GitLab does not start with less.
	if !strings.Contains(image, "gitlab") {
		DeleteKey(body, "shm_size")
	}
	if text(body, "platform") == "linux/amd64" {
		DeleteKey(body, "platform")
	}
	n := MapValue(body, "volumes")
	if n == nil {
		DeleteKey(body, "hostname")
	}
	if n == nil || n.Kind != yaml.SequenceNode {
		return
	}
	for _, v := range n.Content {
		if m := folderRe.FindStringSubmatch(v.Value); m != nil {
			v.Value = strings.ReplaceAll(strings.Trim(m[1], "/"), "/", "-") + m[2]
		}
	}
	n.Content = slices.DeleteFunc(n.Content, func(v *yaml.Node) bool {
		source, _, _ := strings.Cut(v.Value, ":")
		return source == "/etc/localtime" || source == "/etc/timezone"
	})
	if len(n.Content) == 0 {
		DeleteKey(body, "volumes")
	}
}

// folderRe is a volume that is a folder beside the file, and not read-only,
// which one that starts empty would not be.
var folderRe = regexp.MustCompile(`^\./([a-z0-9][a-z0-9_/-]*)(:/[^:]*)$`)

// Benign says whether a translation warning still leaves the app as
// the other tool runs it.
func Benign(w string) bool {
	for _, ok := range []string{
		"healthcheck is not supported",
		"dns is not used",
		"runs as ", // a Compose name DokForge spells otherwise; renamed below anyway
		"database DokForge runs and backs up",
		"runs as written, without backups",
		"restart: ",
		"left out: the file gives it 0 replicas",
	} {
		if strings.Contains(w, ok) {
			return true
		}
	}
	return false
}

// file is a dokforge.toml as the converter writes it.
type file struct {
	Services  map[string]*service  `toml:"services,omitempty"`
	Databases map[string]*database `toml:"databases,omitempty"`
}

type service struct {
	Image      string            `toml:"image"`
	Entrypoint []string          `toml:"entrypoint,omitempty"`
	Command    []string          `toml:"command,omitempty"`
	User       string            `toml:"user,omitempty"`
	WorkDir    string            `toml:"work_dir,omitempty"`
	Hostname   string            `toml:"hostname,omitempty"`
	Hosts      map[string]string `toml:"hosts,omitempty"`
	Limits     map[string]string `toml:"limits,omitempty"`
	NoNew      bool              `toml:"no_new_privileges,omitempty"`
	Drop       []string          `toml:"drop_capabilities,omitempty"`
	Keep       []string          `toml:"keep_capabilities,omitempty"`
	Domains    []string          `toml:"domains,omitempty"`
	Rules      map[string]*rules `toml:"domain_rules,omitempty"`
	Volumes    []string          `toml:"volumes,omitempty"`
	Secrets    []string          `toml:"secrets,omitempty"`
	Memory     string            `toml:"memory,omitempty"`
	Files      map[string]string `toml:"files,omitempty"`
	PreDeploy  string            `toml:"pre_deploy,omitempty"`
	RunOnce    bool              `toml:"run_once,omitempty"`
	Retries    int               `toml:"run_once_retries,omitzero"`
	WaitFor    []string          `toml:"wait_for,omitempty"`
	Health     *health           `toml:"health,omitempty"`
	Env        map[string]string `toml:"env,omitempty"`
}

type health struct {
	Path    string `toml:"path,omitempty"`
	Port    int    `toml:"port,omitzero"`
	Timeout string `toml:"timeout"`
}

type rules struct {
	Paths []pathRoute `toml:"paths"`
}

type pathRoute struct {
	Path    string `toml:"path"`
	Service string `toml:"service"`
	Port    int    `toml:"port"`
	Strip   bool   `toml:"strip,omitempty"`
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

// moved are images their makers publish somewhere else now, or under another
// tag. Checked 2026-12-23.
var moved = map[string]string{
	// On Linux 6.19 and newer these stop at once, or crash after a minute:
	// https://www.mongodb.com/docs/manual/administration/production-notes/
	"mongo:8.0.29":                          "mongo:8.0.40",
	"percona/percona-server-mongodb:8.3.13": "percona/percona-server-mongodb:8.3.18",
	"gcr.io/zenika-hub/alpine-chrome:124":   "zenika/alpine-chrome:124",
	"dbeaver/cloudbeaver:26":                "dbeaver/cloudbeaver:26.3",
}

// oldMongo is a MongoDB with that same trouble.
var oldMongo = regexp.MustCompile(`^8\.0\.([0-9]|[12][0-9]|3[0-6])$`)

// madeBefore5 is a MongoDB without mongosh, which DokForge sets a database up
// with. They are no longer mended either.
var madeBefore5 = regexp.MustCompile(`^[1-4](\.|$)`)

// untalkative are ports that take connections and answer no plain request,
// as they speak WebSocket only, by image: a connection is what shows that
// they run.
var untalkative = map[string]int{"klausenschaefersinho/quant-ux-websocket": 8086, "hivemq/hivemq-ce": 8000, "eclipse-mosquitto": 9001}

// ports are where an app answers, where its file has another port. Checked
// 2026-12-27.
var ports = map[string]int{"answer": 80, "chevereto": 8080, "coralproject": 5000, "drawnix": 80, "grimoire": 3210}

// pages are a page to ask an app for, where its first one is no answer.
var pages = map[string]string{"mockserver": "/mockserver/dashboard"}

// raised are limits an image sets itself, which it may not where Docker's
// own are lower.
var raised = map[string]map[string]string{"supabase/supavisor": {"nofile": "100000"}}

// asked are settings an app does not start without and only the person
// deploying it knows, that its file leaves empty or has an example of; with
// what to suggest, where any address will do to start.
var asked = map[string][]string{
	"anubis":                   {"TARGET=http://app:3000"},
	"barrage":                  {"DELUGE_URL=http://deluge:8112"},
	"discord-tickets":          {"DISCORD_SECRET", "DISCORD_TOKEN", "SUPER"},
	"instantdb":                {"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"},
	"kuukura":                  {"VAULT_OIDC_CLIENT_ID", "VAULT_OIDC_CLIENT_SECRET"},
	"librechat":                {"RAG_OPENAI_API_KEY"},
	"openclaw":                 {"ANTHROPIC_API_KEY"},
	"reelsaw":                  {"OPENAI_API_KEY"},
	"systemprompt":             {"ANTHROPIC_API_KEY"},
	"unleash-without-database": {"DATABASE_URL"},
}

// own are secrets an app's file has written out, the same for everybody:
// or in another shape than the app takes: here everybody gets their own.
// Checked 2026-12-27.
var own = map[string]map[string]string{
	"cap":          {"DATABASE_ENCRYPTION_KEY": "hex:32"},
	"crawl4ai":     {"CRAWL4AI_API_TOKEN": "alnum:48"},
	"homebox":      {"HBOX_AUTH_API_KEY_PEPPER": "alnum:48"},
	"movary":       {"APPLICATION_SECRET": "hex:32"},
	"orbit":        {"ORBIT_APP_KEY": "base64:32"},
	"stack-auth":   {"CLICKHOUSE_PASSWORD": "alnum:32", "STACK_CLICKHOUSE_EXTERNAL_PASSWORD": "alnum:32", "CRON_SECRET": "alnum:48"},
	"karakeep":     {"NEXTAUTH_SECRET": "alnum:48"},
	"libredesk":    {"LIBREDESK_APP__ENCRYPTION_KEY": "alnum:32"},
	"librechat":    {"CREDS_KEY": "hex:32", "CREDS_IV": "hex:16"},
	"healthchecks": {"SECRET_KEY": "alnum:50"},
}

// secretRe matches the inputs that are keys and passwords, and addresses that
// hold one. The ID of an access key is not secret, and goes with one that is.
var secretRe = regexp.MustCompile(`(^|_)(SECRET|TOKEN|PASSWORD|PASS|KEY|DATABASE_URL)(_|$)`)

func isSecret(input string) bool {
	return secretRe.MatchString(input) && !strings.HasSuffix(input, "_ID")
}

// setUp are apps whose file does not say that a service waits for the step
// that sets the app up.
var setUp = map[string][2]string{"affine": {"affine", "affine-migration"}}

// ownPrisma runs the Prisma in the image, where the file downloads the
// newest, which knows other commands.
var ownPrisma = map[string][]string{"hoppscotch/hoppscotch": {"pnpm", "exec"}}

// mended are texts in an app's commands and in the files it comes with, and
// what they have to be. Checked 2026-12-27.
var mended = map[string][][2]string{
	"bluesky-pds": {{"node --enable-source-maps index.js", "node --enable-source-maps index.ts"}},
	// Frappe's server for live updates asks for these two since 16.53.
	"erpnext-v16": {{"bench set-config -gp socketio_port", "bench set-config -g webserver_host erpnext-v16-backend; bench set-config -gp webserver_port 8000; bench set-config -gp socketio_port"}},
	"frappe-lms":  {{"bench set-config -gp socketio_port", "bench set-config -g webserver_host frappe-lms-backend; bench set-config -gp webserver_port 8000; bench set-config -gp socketio_port"}},
	// Docker fills an empty volume with what the image has there, which
	// this step, the first to use it, keeps from happening.
	"puppetflow": {{"touch /framework/database.sqlite", "mkdir -p /framework/app /framework/logs /framework/framework/cache/data /framework/framework/sessions /framework/framework/views && touch /framework/database.sqlite"}},
	// The name each part tells the others to find it at.
	"seaweedfs": {{"-ip=filer", "-ip=seaweedfs"}, {"-ip=master", "-ip=seaweedfs-master"}},
	// DokForge's own passwords for databases have other letters too.
	"silentsuite": {{"'' | *[!0-9a-f]*)", "'')"}},
}

// startTime is how long the first page of an app may take: many set up
// their database first.
const startTime = "5m"

// repository is an image without its version.
func repository(image string) string {
	repo, _, _ := strings.Cut(strings.TrimPrefix(image, "docker.io/"), "@")
	if i := strings.LastIndex(repo, ":"); i > strings.LastIndex(repo, "/") {
		repo = repo[:i]
	}
	return repo
}

// gone are images nobody can download any more, so an app that runs one
// cannot start. Checked 2026-12-23.
var gone = []string{"minio/minio", "ghcr.io/keyzori/keyzori", "ghcr.io/moltbot/clawdbot", "codeberg.org/poketube/poke"}

// Build writes an app's template, and checks that it loads. Services are
// deployed one after another, so two may not refer to each other: when the
// app needs its database's address and the database the app's password, the
// database keeps the password; and when two need each other's address, they
// use plain names, which their network answers too.
func Build(app App) (Converted, error) {
	c, err := build(app, false, false)
	if errors.Is(err, templates.ErrWaits) {
		c, err = build(app, true, false)
	}
	if errors.Is(err, templates.ErrWaits) {
		c, err = build(app, true, true)
	}
	if errors.Is(err, templates.ErrWaits) {
		// Two that tell of each other: only what must be done first is
		// waited for, not what must answer first.
		once := map[string]bool{}
		for _, p := range app.Plans {
			once[p.Name] = p.Spec.Once != nil
		}
		for i := range app.Plans {
			w := &app.Plans[i].Spec.WaitFor
			*w = slices.DeleteFunc(slices.Clone(*w), func(n string) bool { return !once[n] })
		}
		c, err = build(app, true, true)
	}
	return c, err
}

func build(app App, usedFirst, plainHosts bool) (Converted, error) {
	tpl, web, plans := app.Name, app.Web, app.Plans
	for i := range plans {
		image := &plans[i].Spec.Image
		if to := moved[*image]; to != "" {
			*image = to
		}
		if repo := repository(*image); slices.Contains(gone, repo) {
			return Converted{}, fmt.Errorf("its image %s is not public any more", repo)
		}
		if c, run := plans[i].Spec.Command, ownPrisma[repository(*image)]; run != nil && len(c) > 2 && c[0] == "pnpx" && c[1] == "prisma" {
			plans[i].Spec.Command = append(slices.Clone(run), c[1:]...)
		}
		for _, to := range mended[tpl] {
			mend := func(v string) string {
				// Build may come here more than once.
				if strings.Contains(v, to[1]) {
					return v
				}
				return strings.ReplaceAll(v, to[0], to[1])
			}
			c := slices.Clone(plans[i].Spec.Command)
			for j := range c {
				c[j] = mend(c[j])
			}
			plans[i].Spec.Command = c
			for k, v := range plans[i].Spec.Env {
				plans[i].Spec.Env[k] = mend(v)
			}
		}
		for _, k := range asked[tpl] {
			k, example, _ := strings.Cut(k, "=")
			// An importer may have left it out for having no value. Build may
			// come here more than once, and has it then.
			if _, ok := plans[i].Spec.Env[k]; ok || plans[i].Name == tpl && !slices.ContainsFunc(plans, func(p compose.Plan) bool { _, has := p.Spec.Env[k]; return has }) {
				if plans[i].Spec.Env == nil {
					plans[i].Spec.Env = map[string]string{}
				}
				plans[i].Spec.Env[k] = InputSentinel(k)
				if in := (Input{Name: k, Required: true, Default: example}); !slices.Contains(app.Inputs, in) {
					app.Inputs = append(slices.Clone(app.Inputs), in)
				}
			}
		}
	}
	if !state.ValidStackName(tpl) {
		return Converted{}, fmt.Errorf("%q is not a stack name", tpl)
	}
	if len(web) == 0 {
		return Converted{}, errors.New("has no web address: DokForge templates answer at a domain")
	}
	web = whole(plain(web))
	if port := ports[tpl]; port != 0 {
		for i := range web {
			web[i].Port = port
		}
	}
	byFrom := map[string]*compose.Plan{}
	for i := range plans {
		byFrom[plans[i].From] = &plans[i]
	}
	// The main service is the one whose domain is the template's own, or
	// the first that has one.
	main := web[0].Service
	for _, w := range web {
		if compose.ServiceName(w.Service) == tpl || (app.Port != 0 && w.Port == app.Port && compose.ServiceName(main) != tpl) {
			main = w.Service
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
	for _, w := range web {
		if byFrom[w.Service] == nil {
			return Converted{}, fmt.Errorf("service %s, which has its web address, was left out", w.Service)
		}
	}

	// Inputs: domain for the main service, another for each other one.
	m := meta{Source: app.Source, Generate: map[string]map[string]string{}}
	inputOf := map[string]string{} // ID -> input key
	domains := map[string][]string{}
	at := map[string]Web{}                  // host -> where it goes
	paths := map[string]map[string]*rules{} // service and host -> its paths
	// The app opens at the domain the file names first, where the main
	// service answers there too.
	first := app.Web[0].ID
	if !slices.ContainsFunc(web, func(w Web) bool { return w.ID == first && w.Service == main }) {
		first = ""
	}
	slices.SortStableFunc(web, func(a, b Web) int {
		// The main service's first, whole domains before parts of them.
		return cmp.Or(cmp.Compare(btoi(a.ID != first), btoi(b.ID != first)),
			cmp.Compare(btoi(a.Path != ""), btoi(b.Path != "")), cmp.Compare(btoi(a.Service != main), btoi(b.Service != main)),
			cmp.Compare(btoi(a.Prefix != ""), btoi(b.Prefix != "")))
	})
	for _, w := range web {
		key, ok := inputOf[w.ID]
		if !ok {
			key = "domain"
			if len(inputOf) > 0 {
				key = strings.ReplaceAll(names[w.Service], "-", "_") + "_domain"
				for i := 2; slices.Contains(slices.Collect(maps.Values(inputOf)), key); i++ {
					key = strings.ReplaceAll(names[w.Service], "-", "_") + "_domain" + strconv.Itoa(i)
				}
				if len(key) > 32 || key[0] < 'a' {
					return Converted{}, fmt.Errorf("input %s is not a name an input can have", key)
				}
				m.Inputs = append(m.Inputs, templates.Input{Key: key, Label: "Domain for " + names[w.Service], Kind: "domain",
					Hint: "Another domain pointed at your servers."})
			}
			inputOf[w.ID] = key
		}
		host := w.Prefix + "{{" + key + "}}"
		if w.Path != "" {
			owner := at[host]
			if owner.Service == w.Service && owner.Port == w.Port && !w.Strip {
				continue // it answers everything there
			}
			if paths[owner.Service] == nil {
				paths[owner.Service] = map[string]*rules{}
			}
			r := paths[owner.Service][host]
			if r == nil {
				r = &rules{}
				paths[owner.Service][host] = r
			}
			if to := (pathRoute{Path: w.Path, Service: names[w.Service], Port: w.Port, Strip: w.Strip}); !slices.Contains(r.Paths, to) {
				r.Paths = append(r.Paths, to)
			}
			continue
		}
		if prev, ok := at[host]; ok {
			if prev == w {
				continue
			}
			return Converted{}, errors.New("one of its web addresses goes to two places")
		}
		at[host] = w
		if w.Port != 80 {
			host += ":" + strconv.Itoa(w.Port)
		}
		domains[w.Service] = append(domains[w.Service], host)
	}

	// Variables the template needs from the person deploying it.
	inputKeys := map[string]string{}
	for _, in := range app.Inputs {
		if own[tpl][in.Name] != "" {
			continue
		}
		key := strings.ToLower(in.Name)
		if !regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`).MatchString(key) || key == "domain" {
			return Converted{}, fmt.Errorf("variable %s cannot be an input", in.Name)
		}
		kind := "text"
		if strings.Contains(key, "email") {
			kind = "email"
		}
		if isSecret(in.Name) {
			kind = templates.KindSecret
		}
		inputKeys[in.Name] = key
		m.Inputs = append(m.Inputs, templates.Input{Key: key, Label: in.Name, Kind: kind, Default: in.Default, Optional: !in.Required,
			Hint: map[bool]string{true: "Required by the app.", false: "Optional: leave it empty if you do not use it."}[in.Required]})
	}

	// What each sentinel becomes: a database's own password, a
	// fixed user name, a domain, or a secret generated on the first
	// service that uses it, which the others refer to.
	values := map[string]string{}
	atHost := map[string][][2]string{} // a password's sentinel -> its databases' hosts, and their passwords
	for _, p := range plans {
		if p.Database == nil {
			continue
		}
		for _, k := range passwordOrder(p.Secrets, plans) {
			v := p.Secrets[k]
			if sm := sentinelRe.FindStringSubmatch(v); sm != nil && sm[0] == v {
				values[sm[1]] = "${{" + names[p.From] + "." + k + "}}"
				atHost[v] = append(atHost[v], [2]string{"@" + p.From + ":", values[sm[1]]})
			} else if v != "" && !sentinelRe.MatchString(v) {
				// One written into the file: DokForge makes its own, which
				// those that have it as a password refer to.
				ref := "${{" + names[p.From] + "." + k + "}}"
				for _, q := range plans {
					found, other := false, false
					for _, ek := range slices.Sorted(maps.Keys(q.Spec.Env)) {
						if q.Database != nil || !strings.Contains(q.Spec.Env[ek], v) {
							continue
						}
						if to, ok := refer(ek, q.Spec.Env[ek], v, ref); ok {
							q.Spec.Env[ek], found = to, true
						} else {
							other = true
						}
					}
					if other && !found {
						return Converted{}, fmt.Errorf("%s's password is written into the file, and %s uses it", p.From, q.From)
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
	if usedFirst {
		order = leavesFirst(order, plainHosts)
	}
	secretsOf := map[string][]string{}
	var signed [][2]string // the tokens among the secrets
	resolve := func(p compose.Plan, key, v string) (string, error) {
		var err error
		// Two databases that share a password have one each in DokForge: an
		// address has the one of the database it names.
		for sentinel, dbs := range atHost {
			for _, db := range dbs {
				v = strings.ReplaceAll(v, sentinel+db[0], db[1]+db[0])
			}
		}
		out := sentinelRe.ReplaceAllStringFunc(v, func(s string) string {
			name := sentinelRe.FindStringSubmatch(s)[1]
			if got, ok := values[name]; ok {
				return got
			}
			// kind is Secret for an input that is one: it goes where those
			// made for the app do.
			var kind Kind = Secret
			var spec string
			input, typed := strings.CutPrefix(name, "INPUT_")
			switch {
			case typed && !isSecret(input):
				return "{{" + inputKeys[input] + "}}"
			case typed:
				spec = "input:" + inputKeys[input]
			default:
				var verr error
				if kind, spec, verr = app.Value(name); verr != nil {
					err = verr
					return ""
				}
			}
			switch kind {
			case Domain, Address:
				in, ok := inputOf[spec]
				if !ok {
					err = fmt.Errorf("uses the address %s, which no service has", spec)
					return ""
				}
				if kind == Address {
					return "https://{{" + in + "}}"
				}
				return "{{" + in + "}}"
			case Literal:
				values[name] = spec
				return spec
			}
			// The first service using it keeps it as a secret: under the
			// variable's own name when that is all its value, otherwise
			// under the name the other tool has for it.
			owner := names[p.From]
			secret := strings.TrimPrefix(strings.TrimPrefix(name, "SERVICE_"), "INPUT_")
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
			if strings.HasPrefix(spec, SignedPrefix) {
				signed = append(signed, [2]string{owner, secret})
			}
			secretsOf[owner] = append(secretsOf[owner], secret)
			values[name] = "${{" + owner + "." + secret + "}}"
			if secret == key {
				return "" // the variable is the secret itself
			}
			return values[name]
		})
		return out, err
	}

	mounts := map[string]int{} // volume -> services that mount it
	for _, p := range plans {
		seen := map[string]bool{}
		for _, v := range p.Spec.Volumes {
			if !seen[v.Name] {
				seen[v.Name] = true
				mounts[v.Name]++
			}
		}
	}
	var f file
	f.Services, f.Databases = map[string]*service{}, map[string]*database{}
	for _, p := range order {
		n := names[p.From]
		env := map[string]string{}
		for _, k := range slices.Sorted(maps.Keys(p.Spec.Env)) {
			if p.Database != nil && !databaseKeyRe.MatchString(k) {
				continue // the app's own settings, given to every service
			}
			if spec := own[tpl][k]; spec != "" {
				if m.Generate[n] == nil {
					m.Generate[n] = map[string]string{}
				}
				m.Generate[n][k] = spec
				secretsOf[n] = append(secretsOf[n], k)
				continue
			}
			v, err := resolve(p, k, p.Spec.Env[k])
			if err != nil {
				return Converted{}, fmt.Errorf("%s: %w", p.From, err)
			}
			if v == "" && sentinelRe.MatchString(p.Spec.Env[k]) && slices.Contains(secretsOf[n], k) {
				continue // became a secret
			}
			env[k] = rewriteHosts(k, v, names, plainHosts)
		}
		if p.Database != nil {
			d := &database{Engine: p.Database.Engine, Version: p.Database.Version}
			if d.Engine == "mongodb" && oldMongo.MatchString(d.Version) {
				d.Version = "8.0.40"
			}
			if d.Engine == "mongodb" && madeBefore5.MatchString(d.Version) {
				d.Version = "7.0"
			}
			if len(env) > 0 {
				d.Env = env
			}
			f.Databases[n] = d
			continue
		}
		s := &service{Image: p.Spec.Image, Domains: domains[p.From], Rules: paths[p.From]}
		if s.Image == "" {
			return Converted{}, fmt.Errorf("%s has no image", p.From)
		}
		if sentinelRe.MatchString(s.Image) {
			return Converted{}, fmt.Errorf("%s's image is chosen by a variable", p.From)
		}
		s.User = p.Spec.User
		if c := p.Spec.Container; c != nil {
			if text := strings.Join(c.Lines(), " "); sentinelRe.MatchString(text) {
				return Converted{}, fmt.Errorf("%s's container settings use a variable", p.From)
			}
			s.WorkDir, s.Hostname, s.Hosts, s.NoNew, s.Drop, s.Keep = c.WorkDir, c.Hostname, c.Hosts, c.NoNewPrivileges, c.DropCapabilities, c.KeepCapabilities
			for name, l := range c.Limits {
				if s.Limits == nil {
					s.Limits = map[string]string{}
				}
				s.Limits[name] = l.String()
			}
		}
		if s.Limits == nil {
			s.Limits = raised[repository(s.Image)]
		}
		if len(s.Domains) > 0 {
			s.Health = &health{Port: untalkative[repository(s.Image)], Timeout: startTime}
			if n == tpl {
				s.Health.Path = pages[tpl]
			}
		}
		for _, line := range []struct {
			args []string
			to   *[]string
		}{{p.Spec.Entrypoint, &s.Entrypoint}, {p.Spec.Command, &s.Command}} {
			for _, a := range line.args {
				v, err := resolve(p, "", a)
				if err != nil {
					return Converted{}, fmt.Errorf("%s: %w", p.From, err)
				}
				*line.to = append(*line.to, rewriteHosts("", v, names, true))
			}
			if shell := s.Entrypoint; line.to == &s.Command && len(shell) == 2 && len(s.Command) == 1 {
				// A shell, and its script beside it.
				whole := append(slices.Clone(shell), s.Command[0])
				if throughVariables(&whole, env, n) == nil && len(whole) == 3 {
					s.Command[0] = whole[2]
				}
			}
			if err := throughVariables(line.to, env, n); err != nil {
				return Converted{}, fmt.Errorf("%s's command uses a generated value, which DokForge fills into variables only", p.From)
			}
		}
		if len(p.Spec.Ports) > 0 {
			return Converted{}, fmt.Errorf("%s publishes a port on its server, which could clash with another app's", p.From)
		}
		for _, v := range p.Spec.Volumes {
			vol := strings.TrimPrefix(strings.TrimPrefix(v.Name, compose.ServiceName(p.From)+"-"), tpl+"-")
			vol = n + "-" + cmp.Or(vol, "data")
			if mounts[v.Name] > 1 {
				// One that services share is named after the template.
				vol = tpl + "-" + strings.TrimPrefix(v.Name, tpl+"-")
				if !state.ValidServiceName(vol) {
					return Converted{}, fmt.Errorf("the volume %s its services share has too long a name", v.Name)
				}
			}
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
			if !slices.Contains(s.Volumes, entry) { // a file may list one twice
				s.Volumes = append(s.Volumes, entry)
			}
		}
		for _, file := range p.Spec.Files {
			if s.Files == nil {
				s.Files = map[string]string{}
			}
			s.Files[file.Path] = file.Variable
		}
		s.PreDeploy = app.PreDeploy[p.From]
		if o := p.Spec.Once; o != nil {
			s.RunOnce, s.Retries = true, o.Retries
		}
		for _, other := range p.Spec.WaitFor {
			for from, name := range names {
				if compose.ServiceName(from) == other {
					s.WaitFor = append(s.WaitFor, name)
				}
			}
		}
		if w := setUp[tpl]; w[0] == n && !slices.Contains(s.WaitFor, w[1]) {
			s.WaitFor = append(s.WaitFor, w[1])
		}
		slices.Sort(s.WaitFor)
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
			if strings.HasPrefix(m.Generate[n][k], "input:") {
				continue // whoever typed it knows it
			}
			if strings.Contains(k, "PASSWORD") && !strings.Contains(k, "DB") && !strings.Contains(k, "DATABASE") && !storeRe.MatchString(k) {
				m.Show = append(m.Show, n+"."+k)
			}
		}
	}
	slices.Sort(m.Show)
	if len(f.Databases) == 0 {
		f.Databases = nil
	}

	// A token is signed with a key that some service keeps.
	for _, at := range signed {
		spec := m.Generate[at[0]][at[1]]
		key, claims, _ := strings.Cut(strings.TrimPrefix(spec, SignedPrefix), " ")
		by := strings.TrimSuffix(strings.TrimPrefix(values[key], "${{"), "}}")
		if owner, name, ok := strings.Cut(by, "."); !ok || m.Generate[owner][name] == "" {
			return Converted{}, fmt.Errorf("%s's %s is signed with a key that no service has", at[0], at[1])
		}
		m.Generate[at[0]][at[1]] = SignedPrefix + by + " " + claims
	}

	m.Title = cmp.Or(app.Title, Title(tpl))
	m.Description = cmp.Or(app.Description, m.Title)
	if r := []rune(m.Description); len(r) > 300 {
		m.Description = string(r[:297]) + "..."
	}
	m.Category = app.Category
	m.Website = app.Website
	if !strings.HasPrefix(m.Website, "https://") {
		return Converted{}, fmt.Errorf("its website %q is not https", m.Website)
	}
	for _, t := range app.Tags {
		t = strings.Trim(tagCharRe.ReplaceAllString(strings.ToLower(t), "-"), "-")
		if t != "" && len(t) <= 24 && !slices.Contains(m.Tags, t) && len(m.Tags) < 12 {
			m.Tags = append(m.Tags, t)
		}
	}
	notes := []string{"A community template converted from " + app.Origin + "; DokForge has not deploy-tested it."}
	open := "{{domain}}"
	if _, ok := at[open]; !ok && len(domains[main]) > 0 {
		open, _, _ = strings.Cut(domains[main][0], ":") // a part of the domain, as app.{{domain}}
	}
	notes = append(notes, "Open https://"+open+" once it is running.")
	if len(app.Optional) > 0 {
		notes = append(notes, "Optional settings it reads, which you can add on the Variables tab: "+strings.Join(app.Optional, ", ")+".")
	}
	m.Notes = strings.Join(notes, "\n")
	m.Check = templates.Check{Path: cmp.Or(pages[tpl], "/")}
	if h := f.Services[names[main]].Health; h != nil && h.Port != 0 {
		m.Check.Status = 502 // what the edge proxy says for an app that answers no plain request
	}

	var mt, st bytes.Buffer
	if err := toml.NewEncoder(&mt).Encode(m); err != nil {
		return Converted{}, err
	}
	st.WriteString("# " + m.Title + ": " + app.Source + ".\n\n")
	if err := toml.NewEncoder(&st).Encode(f); err != nil {
		return Converted{}, err
	}
	out := Converted{Name: tpl, Files: map[string]string{"template.toml": mt.String(), "dokforge.toml": st.String()}}
	// It must load as every template does.
	fsys := fstest.MapFS{}
	for k, v := range out.Files {
		fsys[tpl+"/"+k] = &fstest.MapFile{Data: []byte(v)}
	}
	loaded, err := templates.Load(fsys)
	if err != nil {
		return Converted{}, err
	}
	for from, on := range app.After {
		if s := f.Services[names[from]]; s != nil {
			s.WaitFor = slices.DeleteFunc(s.WaitFor, func(n string) bool {
				return slices.ContainsFunc(on, func(d string) bool { return names[d] == n })
			})
		}
	}
	if len(app.After) > 0 {
		st.Reset()
		if err := toml.NewEncoder(&st).Encode(f); err != nil {
			return Converted{}, err
		}
		fsys[tpl+"/dokforge.toml"] = &fstest.MapFile{Data: st.Bytes()}
		if loaded, err = templates.Load(fsys); err != nil {
			return Converted{}, err
		}
	}
	return out, reachable(loaded[0].Parts)
}

var databaseKeyRe = regexp.MustCompile(`^(PG|POSTGRES|MYSQL|MARIADB|MONGO|REDIS|TZ$)`)

var storeRe = regexp.MustCompile(`(?i)(postgres|postgis|mysql|mariadb|mongo|redis|valkey|keydb|dragonfly|rabbitmq|elasticsearch|opensearch|clickhouse|meilisearch|typesense|minio)`)

// reachable makes sure every part but the ones people open is told of by
// another, or tells of one, as a worker does. A database nothing names was
// found by the name Compose gave it, and has another one here.
func reachable(parts []templates.Part) error {
	used := map[string]bool{}
	for _, p := range parts {
		for _, u := range p.Uses {
			used[u] = true
		}
	}
	for _, p := range parts {
		if p.Port == 0 && !used[p.Name] && !p.Once && (p.Engine != "" || len(p.Uses) == 0 || storeRe.MatchString(p.Image)) {
			return fmt.Errorf("nothing in it says where %s is", p.Name)
		}
	}
	return nil
}

// refer replaces a password in a variable's value with a reference to it:
// where it is all the value of one named like a password, or the password in
// an address. Another variable may have the same text as its user.
func refer(key, value, password, ref string) (string, bool) {
	if value == password {
		return ref, passwordKeyRe.MatchString(key)
	}
	in := regexp.MustCompile(`(://[^:/@\s]*:|(?i:password)=)` + regexp.QuoteMeta(password) + `(@|[;&\s]|$)`)
	return in.ReplaceAllString(value, "${1}"+strings.ReplaceAll(ref, "$", "$$")+"${2}"), in.MatchString(value)
}

var passwordKeyRe = regexp.MustCompile(`(?i)pass|pwd`)

var fillRe = regexp.MustCompile(`\$\{\{([a-z0-9-]+)\.([A-Za-z0-9_]+)\}\}|\{\{([a-z0-9_]+)\}\}`)

// throughVariables lets a shell read what DokForge fills in, which it does in
// variables only: in a script, or a store's command, whose image passes one
// on as it is.
func throughVariables(args *[]string, env map[string]string, service string) error {
	if !slices.ContainsFunc(*args, fillRe.MatchString) {
		return nil
	}
	a := *args
	script := len(a) == 3 && strings.HasSuffix(a[0], "sh") && strings.HasPrefix(a[1], "-") && strings.HasSuffix(a[1], "c")
	if !script && !slices.Contains([]string{"redis-server", "valkey-server"}, a[0]) {
		return errors.New("not a script")
	}
	var err error
	read := func(s string, open func(before string) bool) string {
		out, last := "", 0
		for _, m := range fillRe.FindAllStringSubmatchIndex(s, -1) {
			group := func(i int) string {
				if m[i] < 0 {
					return ""
				}
				return s[m[i]:m[i+1]]
			}
			name, value := group(4), s[m[0]:m[1]]
			if name == "" {
				name = "DOKFORGE_INPUT_" + strings.ToUpper(group(6))
			}
			if had, ok := env[name]; ok && had != value || !open(s[:m[0]]) {
				err = errors.New("cannot be read there")
			}
			if group(2) != service {
				env[name] = value
			}
			out += s[last:m[0]] + "${" + name + "}"
			last = m[1]
		}
		return out + s[last:]
	}
	if script {
		a[2] = read(a[2], func(before string) bool { return strings.Count(before, "'")%2 == 0 })
		return err
	}
	line := "exec"
	for _, arg := range a {
		if fillRe.MatchString(arg) && !strings.ContainsAny(fillRe.ReplaceAllString(arg, ""), "\"$`\\") {
			line += ` "` + read(arg, func(string) bool { return true }) + `"`
		} else {
			line += " '" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
		}
	}
	*args = []string{"sh", "-c", line}
	return err
}

// passwordOrder lists a database's passwords with the one to use last. The
// other tool may give root and the app's user the same password, where
// DokForge makes two: it is the app's user's, unless something signs in as
// root.
func passwordOrder(secrets map[string]string, plans []compose.Plan) []string {
	asRoot := func(v string) bool {
		return slices.ContainsFunc(plans, func(p compose.Plan) bool {
			user, password := false, false
			for k, e := range p.Spec.Env {
				if strings.Contains(e, "root:"+v+"@") {
					return true
				}
				user = user || (e == "root" && strings.Contains(strings.ToUpper(k), "USER"))
				password = password || e == v
			}
			return p.Database == nil && user && password
		})
	}
	last := func(k string) int {
		return btoi(strings.Contains(k, "ROOT") == asRoot(secrets[k]))
	}
	return slices.SortedFunc(maps.Keys(secrets), func(a, b string) int {
		return cmp.Or(cmp.Compare(last(a), last(b)), strings.Compare(a, b))
	})
}

var tagCharRe = regexp.MustCompile(`[^a-z0-9-]+`)

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// leavesFirst puts what others wait for, or need the address of, before
// them. Plain addresses need nothing first.
func leavesFirst(plans []compose.Plan, plainHosts bool) []compose.Plan {
	var out []compose.Plan
	seen := map[string]bool{}
	var visit func(p compose.Plan)
	visit = func(p compose.Plan) {
		if seen[p.From] {
			return
		}
		seen[p.From] = true
		for _, q := range plans {
			if slices.Contains(p.Spec.WaitFor, compose.ServiceName(q.From)) {
				visit(q)
			}
			if plainHosts {
				continue
			}
			for k, v := range p.Spec.Env {
				if q.From != p.From && rewriteHosts(k, v, map[string]string{q.From: "another-name"}, false) != v {
					visit(q)
					break
				}
			}
		}
		out = append(out, p)
	}
	for _, p := range plans {
		visit(p)
	}
	return out
}

// rewriteHosts points the Compose names of other services in a value at
// their DokForge names: a value that is only a name, for a variable whose
// name says it is a host, and a name in an address, as in @db:5432 or
// //db/. Plain ones are the name itself, not a reference to it.
func rewriteHosts(key, v string, names map[string]string, plain bool) string {
	hostKey := regexp.MustCompile(`(?i)(host|hostname|server|addr|address|endpoint)$|_DB_(POSTGRES|MYSQL)$`).MatchString(key)
	for _, old := range slices.Sorted(maps.Keys(names)) {
		n := names[old]
		if old == n {
			continue
		}
		ref := "${{" + n + "." + state.VarPrivateHost + "}}"
		if plain {
			ref = n
		}
		if v == old {
			if hostKey {
				v = ref
			}
			continue
		}
		// In an address only: //name, @name, or name:port.
		q := regexp.QuoteMeta(old)
		// In a configuration file, a line of its own: address: name, or
		// host = "name", or <host>name</host>.
		line := regexp.MustCompile(`(?m)(\b(?:address|host|hostname)(?: *[:=] *["']?|>))` + q + `(["']?\s*$|</host)`)
		v = line.ReplaceAllString(v, "${1}"+strings.ReplaceAll(ref, "$", "$$")+"${2}")
		re := regexp.MustCompile(`(//|@)` + q + `(:[0-9]|/|$|[,;\s"')?])|(^|[=,;\s"'(])` + q + `(:[0-9])`)
		v = re.ReplaceAllString(v, "${1}${3}"+strings.ReplaceAll(ref, "$", "$$")+"${2}${4}")
	}
	return v
}

// Category maps another tool's category or tag to the gallery's: the verified
// templates' categories, and a few more. The first of a list is used.
func Category(c string) string {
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

// plain leaves out the addresses of a service's encrypted port when it has one
// for plain HTTP too, which is how the edge proxy talks to apps.
func plain(web []Web) []Web {
	encrypted := func(w Web) bool { return w.Port == 443 || w.Port == 8443 || w.Port == 9443 }
	return slices.DeleteFunc(slices.Clone(web), func(w Web) bool {
		return encrypted(w) && slices.ContainsFunc(web, func(o Web) bool { return o.Service == w.Service && !encrypted(o) })
	})
}

// whole makes sure each domain has a service that answers all of it: where
// only paths of it have one, as when an app says at which page it opens, that
// is the service of the first.
func whole(web []Web) []Web {
	out := slices.Clone(web)
	for i, w := range out {
		if w.Path != "" && !slices.ContainsFunc(out, func(o Web) bool { return o.ID == w.ID && o.Prefix == w.Prefix && o.Path == "" }) {
			out[i].Path, out[i].Strip = "", false
		}
	}
	return out
}
