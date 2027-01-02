package movein

import (
	"cmp"
	"fmt"
	"maps"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Disdemon/DokForge/internal/compose"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/internal/workload"
)

// app is an app as the readers found it.
type app struct {
	spec     workload.Spec
	git      *state.GitSource
	vars     []variable
	files    []file
	replicas int
}

// variable is one of an app's. Build is set for one its builds get, and
// BuildOnly for one its container does not. Instead is the value to use when
// something it refers to does not come along.
type variable struct {
	key, value, instead string
	build, buildOnly    bool
}

type file struct{ path, content string }

// database is a database as the readers found it.
type database struct {
	state.Database
	spec workload.Spec
	vars map[string]string
	// passwords are its secrets.
	passwords map[string]string
	// instead are the values to use when something the variables refer to
	// does not come along.
	instead map[string]string
}

// Service is a service to make.
type Service struct {
	Spec     workload.Spec
	Options  state.ServiceOptions
	Replicas int
}

// Place is a service here that others knew by another name.
type Place struct {
	Service string
	// Passwords are its secrets, for what has their values written out.
	Passwords map[string]string
}

// Place is how the others will reach the item, for one that is one service.
func (it *Item) Place() Place {
	p := Place{Service: it.Service}
	if it.database != nil {
		p.Passwords = it.database.passwords
	}
	return p
}

// Image and Git are what an app runs.
func (it *Item) Git() *state.GitSource {
	if it.app == nil || it.app.git == nil {
		return nil
	}
	g := *it.app.git
	return &g
}

// Recreate is the service to make of an app or a database. Places are those it
// can reach, by the names it knows them by.
func (it *Item) Recreate(places map[string]Place) Service {
	if it.database != nil {
		db := it.database.Database
		spec := it.database.spec
		spec.Name = it.Service
		spec.Env = map[string]string{}
		for k, v := range it.database.vars {
			spec.Env[k] = it.settle(v, it.database.instead[k], places)
		}
		return Service{Spec: spec, Replicas: 1,
			Options: state.ServiceOptions{Database: &db, InitialSecrets: maps.Clone(it.database.passwords)}}
	}
	a := it.app
	out := Service{Spec: a.spec, Replicas: max(a.replicas, 1), Options: state.ServiceOptions{Git: it.Git(), InitialSecrets: map[string]string{}}}
	out.Spec.Name = it.Service
	out.Spec.Env = map[string]string{}
	values := map[string]string{}
	for _, v := range a.vars {
		values[v.key] = it.settle(v.value, v.instead, places)
	}
	values = rewrite(values, places)
	scopes := map[string]state.BuildScope{}
	for _, v := range a.vars {
		if Secret(v.key, values[v.key]) {
			out.Options.InitialSecrets[v.key] = values[v.key]
		} else {
			out.Spec.Env[v.key] = values[v.key]
		}
		switch {
		case a.git == nil || state.ValidBuildName(v.key) != nil:
		case v.buildOnly:
			scopes[v.key] = state.ScopeBuildOnly
		case v.build:
			scopes[v.key] = state.ScopeBuild
		}
	}
	if a.git != nil {
		out.Options.BuildVars = scopes
	}
	for _, f := range a.files {
		key := workload.FileVariable(f.path)
		for i := 2; ; i++ {
			_, plain := out.Spec.Env[key]
			_, secret := out.Options.InitialSecrets[key]
			if !plain && !secret {
				break
			}
			key = fmt.Sprintf("%s_%d", workload.FileVariable(f.path), i)
		}
		content := rewrite(map[string]string{key: f.content}, places)[key]
		if secretTextRe.MatchString(content) {
			out.Options.InitialSecrets[key] = content
		} else {
			out.Spec.Env[key] = content
		}
		out.Spec.Files = append(out.Spec.Files, workload.File{Path: f.path, Variable: key})
	}
	if len(out.Spec.Volumes) > 0 {
		out.Replicas = 1
	}
	return out
}

// byID starts what an item is known by when references name it by its ID,
// among the names others reach it by.
const byID = "id:"

var byIDRe = regexp.MustCompile(`\$\{\{id:([A-Za-z0-9_-]+)\.([A-Za-z_][A-Za-z0-9_]*)\}\}`)

// refer is a reference to a variable of the item with that ID, whose name here
// is not known yet.
func refer(id, key string) string { return "${{" + byID + id + "." + key + "}}" }

// settle has the references by ID in a value name the services here. When one
// of them does not come along, it is the other value.
func (it *Item) settle(v, instead string, places map[string]Place) string {
	missing := false
	v = byIDRe.ReplaceAllStringFunc(v, func(ref string) string {
		m := byIDRe.FindStringSubmatch(ref)
		if m[1] == it.ID {
			return reference(it.Service, m[2])
		}
		p, ok := places[byID+m[1]]
		if !ok {
			missing = true
			return ""
		}
		return reference(p.Service, m[2])
	})
	if missing {
		return instead
	}
	return v
}

// Stack is a Compose item's file and variables, with the places it reaches.
func (it *Item) Stack(places map[string]Place) Compose {
	c := *it.Compose
	c.Variables = rewrite(c.Variables, places)
	c.Content = rewriteOne(c.Content, places, nil)
	return c
}

var (
	secretNameRe = regexp.MustCompile(`(?i)(SECRET|PASSWORD|PASSWD|PASSPHRASE|TOKEN|PRIVATE|CREDENTIAL|SALT|API_?KEY|ACCESS_?KEY|(^|_)(KEY|PASS|PWD|DSN)$)`)
	// publicNameRe are those a frontend puts in its pages.
	publicNameRe = regexp.MustCompile(`^(NEXT_PUBLIC|NUXT_PUBLIC|PUBLIC|VITE|REACT_APP|GATSBY|EXPO_PUBLIC)_`)
	// signedInRe is a URL with a password written out.
	signedInRe   = regexp.MustCompile(`://[^/\s:@]*:[^@\s$][^@\s]*@`)
	secretTextRe = regexp.MustCompile(`(?i)(password|passwd|secret|token|api_?key|private key)["']?\s*[-:=]|://[^/\s:@]*:[^@\s$][^@\s]*@`)
)

// Secret reports whether a variable is one to keep secret: the old platforms
// do not say.
func Secret(key, value string) bool {
	if publicNameRe.MatchString(key) || strings.TrimSpace(value) == "" {
		return false
	}
	if signedInRe.MatchString(value) || strings.Contains(value, "PRIVATE KEY-----") {
		return true
	}
	if state.HasReference(value) || value == "true" || value == "false" {
		return false // the secret is where it refers to
	}
	if _, err := strconv.Atoi(value); err == nil && len(value) < 6 {
		return false // TOKEN_LIFETIME=3600
	}
	return secretNameRe.MatchString(key)
}

// rewrite has values reach what they name where it is now: a service's old
// host name becomes a reference to its new one, and its password a reference
// to its secret.
func rewrite(values map[string]string, places map[string]Place) map[string]string {
	out := map[string]string{}
	used := map[string]bool{}
	for k, v := range values {
		out[k] = rewriteOne(v, places, used)
	}
	// A password in a variable of its own belongs to a database the app
	// uses, unless two have the same.
	keys := map[string]string{}
	for host := range used {
		for key, pw := range places[host].Passwords {
			ref := reference(places[host].Service, key)
			if was, ok := keys[pw]; ok && was != ref {
				if strings.Contains(key, "ROOT") {
					continue
				}
				if !strings.Contains(was, "ROOT") {
					ref = ""
				}
			}
			keys[pw] = ref
		}
	}
	for k, v := range out {
		if ref := keys[v]; len(v) >= minPassword && ref != "" {
			out[k] = ref
		}
	}
	return out
}

// minPassword is how long one must be to be looked for in text.
const minPassword = 8

func reference(service, key string) string { return "${{" + service + "." + key + "}}" }

func rewriteOne(v string, places map[string]Place, used map[string]bool) string {
	// The longest first: one name can be the start of another.
	hosts := slices.SortedFunc(maps.Keys(places), func(a, b string) int {
		return cmp.Or(cmp.Compare(len(b), len(a)), strings.Compare(a, b))
	})
	for _, host := range hosts {
		p := places[host]
		next, found := replaceHost(v, host, reference(p.Service, state.VarPrivateHost))
		if !found {
			continue
		}
		v = next
		if used != nil {
			used[host] = true
		}
		for _, key := range slices.Sorted(maps.Keys(p.Passwords)) {
			if pw := p.Passwords[key]; len(pw) >= minPassword && pw == url.QueryEscape(pw) {
				v = strings.ReplaceAll(v, ":"+pw+"@", ":"+reference(p.Service, key)+"@")
			}
		}
	}
	return v
}

func hostChar(c byte) bool {
	return c == '-' || c == '_' || c == '.' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// replaceHost replaces a host name where it stands on its own. One that could
// be a plain word, such as postgres, counts only where a host must be.
func replaceHost(s, host, with string) (string, bool) {
	if host == "" {
		return s, false
	}
	word := !strings.Contains(host, ".") && (len(host) < 10 || !strings.ContainsAny(host, "-0123456789"))
	var b strings.Builder
	found := false
	for {
		i := strings.Index(s, host)
		if i < 0 {
			break
		}
		end := i + len(host)
		ok := (i == 0 || !hostChar(s[i-1])) && (end == len(s) || !hostChar(s[end]) || s[end] == '.' && (end+1 == len(s) || s[end+1] == ' '))
		if ok && word {
			at := strings.IndexAny(s[end:], "@/ ")
			ok = i > 0 && s[i-1] == '@' || i >= 2 && s[i-2:i] == "//" && (at < 0 || s[end+at] != '@')
		}
		b.WriteString(s[:i])
		if ok {
			b.WriteString(with)
			found = true
		} else {
			b.WriteString(host)
		}
		s = s[end:]
	}
	b.WriteString(s)
	return b.String(), found
}

// parseEnv reads variables as the platforms keep them: KEY=VALUE lines, where
// a value in quotes can go over several.
func parseEnv(text string) []variable {
	var out []variable
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" || line[0] == '#' {
			continue
		}
		k, v, ok := strings.Cut(strings.TrimPrefix(line, "export "), "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if !ok || k == "" || strings.ContainsAny(k, " \t\"'") {
			continue
		}
		if v != "" && strings.ContainsRune("\"'`", rune(v[0])) {
			q, from := v[:1], i
			whole := v[1:]
			end := closing(whole, q)
			for end < 0 && i+1 < len(lines) {
				i++
				whole += "\n" + lines[i]
				end = closing(whole, q)
			}
			if end >= 0 {
				if v = whole[:end]; q == `"` {
					v = strings.NewReplacer(`\n`, "\n", `\r`, "\r", `\"`, `"`, `\\`, `\`).Replace(v)
				}
			} else {
				i = from // a quote that never ends is part of the value
			}
		} else if j := strings.Index(v, " #"); j >= 0 {
			v = strings.TrimSpace(v[:j])
		}
		out = slices.DeleteFunc(out, func(o variable) bool { return o.key == k }) // the last one counts
		out = append(out, variable{key: k, value: v})
	}
	return out
}

func closing(s, q string) int {
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && q == `"` {
			i++
		} else if s[i:i+1] == q {
			return i
		}
	}
	return -1
}

func varMap(vars []variable) map[string]string {
	out := map[string]string{}
	for _, v := range vars {
		out[v.key] = v.value
	}
	return out
}

// repository is an https address of any the platforms allow, and whether it
// was one for an SSH key.
func repository(s string) (string, bool) {
	s = strings.TrimSpace(s)
	ssh := false
	if rest, ok := strings.CutPrefix(s, "ssh://"); ok {
		ssh = true
		if u, err := url.Parse("ssh://" + rest); err == nil {
			s = "https://" + u.Hostname() + u.Path
		}
	} else if user, rest, ok := strings.Cut(s, "@"); ok && !strings.Contains(user, "/") {
		if host, p, ok := strings.Cut(rest, ":"); ok {
			ssh = true
			s = "https://" + host + "/" + strings.TrimPrefix(p, "/")
		}
	}
	return s, ssh
}

// folder is a path in a repository as DokForge writes it.
func folder(s string) string {
	s = strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(s)), "/")
	return s
}

// describe is a repository and branch in a few words.
func describe(g *state.GitSource) string {
	repo := strings.TrimSuffix(strings.TrimPrefix(g.Repository, "https://"), ".git")
	if g.Branch != "" {
		repo += ", " + g.Branch
	}
	if g.Context != "" {
		repo += ", " + g.Context
	}
	return repo
}

// nixpacks are the settings of Nixpacks and what Railpack calls them.
var nixpacks = map[string]string{
	"NIXPACKS_INSTALL_CMD":    "RAILPACK_INSTALL_CMD",
	"NIXPACKS_BUILD_CMD":      "RAILPACK_BUILD_CMD",
	"NIXPACKS_START_CMD":      "RAILPACK_START_CMD",
	"NIXPACKS_APT_PKGS":       "RAILPACK_DEPLOY_APT_PACKAGES",
	"NIXPACKS_NODE_VERSION":   "RAILPACK_NODE_VERSION",
	"NIXPACKS_PYTHON_VERSION": "RAILPACK_PYTHON_VERSION",
	"NIXPACKS_GO_VERSION":     "RAILPACK_GO_VERSION",
	"NIXPACKS_RUBY_VERSION":   "RAILPACK_RUBY_VERSION",
	"NIXPACKS_PHP_VERSION":    "RAILPACK_PHP_VERSION",
	"NIXPACKS_SPA_OUTPUT_DIR": "RAILPACK_SPA_OUTPUT_DIR",
}

// railpack makes an app one Railpack builds, with extra settings of its build,
// that answers at port.
func (it *Item) railpack(with string, port int, settings map[string]string) {
	a := it.app
	a.git.Builder = state.BuilderRailpack
	has := func(k string) bool { return slices.ContainsFunc(a.vars, func(v variable) bool { return v.key == k }) }
	var dropped []string
	a.vars = slices.DeleteFunc(a.vars, func(v variable) bool {
		if !strings.HasPrefix(v.key, "NIXPACKS_") {
			return false
		}
		if to := nixpacks[v.key]; to != "" {
			if settings[to] == "" {
				if settings == nil {
					settings = map[string]string{}
				}
				settings[to] = v.value
			}
		} else {
			dropped = append(dropped, v.key)
		}
		return true
	})
	for _, k := range slices.Sorted(maps.Keys(settings)) {
		if settings[k] != "" && !has(k) {
			a.vars = append(a.vars, variable{key: k, value: settings[k], build: true, buildOnly: true})
		}
	}
	if port > 0 && !has("PORT") {
		a.vars = append(a.vars, variable{key: "PORT", value: strconv.Itoa(port)})
	}
	if with != "" {
		it.note("It was built with %s and is built with Railpack here: look at its first build.", with)
	}
	if len(dropped) > 0 {
		it.note("Railpack has nothing like %s.", strings.Join(dropped, ", "))
	}
}

// engineOf is the engine of an official image, and whether DokForge can run
// that version as one of its databases.
func engineOf(engine, image string) (state.Database, bool) {
	repo, tag, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(image, "docker.io/"), "library/"), ":")
	want := map[string]string{state.EngineMongoDB: "mongo"}[engine]
	if repo != cmp.Or(want, engine) || strings.Contains(tag, "@") {
		return state.Database{}, false
	}
	version := tag
	if m := versionRe.FindStringSubmatch(tag); m != nil {
		if version = m[1]; strings.HasPrefix(m[2], "-alpine") {
			version += "-alpine"
		}
	}
	if version == "latest" {
		version = ""
	}
	db, err := state.Database{Engine: engine, Version: version}.Normalized()
	return db, err == nil
}

var versionRe = regexp.MustCompile(`^(\d+(?:\.\d+)*)(-.*)?$`)

// setDatabase makes the item a database of DokForge's, or where that cannot
// be, an app that runs the image as it is.
func (it *Item) setDatabase(engine, image string, spec workload.Spec, vars []variable, plain, passwords map[string]string) {
	env := varMap(vars)
	for k, v := range plain {
		if v != "" {
			env[k] = v
		}
	}
	for k, v := range passwords {
		if delete(env, k); v == "" {
			delete(passwords, k)
		}
	}
	db, ok := engineOf(engine, image)
	it.What = image
	if ok {
		it.database = &database{Database: db, spec: spec, vars: env, passwords: passwords}
		it.Data, it.Engine = []string{db.DataPath()}, engine
		return
	}
	db = state.Database{Engine: engine, Version: "17"}
	it.Kind = KindApp
	it.note("It runs from its own image, without DokForge's backups and data browser: those are for the official images of the versions DokForge knows.")
	a := &app{spec: spec}
	a.spec.Image = image
	for _, k := range slices.Sorted(maps.Keys(env)) {
		a.vars = append(a.vars, variable{key: k, value: env[k]})
	}
	for _, k := range slices.Sorted(maps.Keys(passwords)) {
		a.vars = append(a.vars, variable{key: k, value: passwords[k]})
	}
	if engine == state.EngineRedis && len(a.spec.Command) == 0 && passwords["REDIS_PASSWORD"] != "" {
		a.spec.Command = []string{"sh", "-c", `exec redis-server --appendonly yes --requirepass "$REDIS_PASSWORD"`}
	}
	it.app = a
	it.volume(it.Name+"-data", db.DataPath())
}

// serverFolder gives an app a volume in the place of a folder of the server, if
// that is one of its own.
func (it *Item) serverFolder(source, at string) {
	if !compose.OwnFolder(source, at) {
		it.note("%s is %s of the server there, which stays behind. DokForge gives apps nothing of the server itself: add a file to its config files here, or use a volume.", at, source)
		return
	}
	it.note("%s is the folder %s of the server there. Here it is a volume.", at, source)
	it.volume(path.Base(source), at)
}

// volume gives an app a volume, whose files stay behind.
func (it *Item) volume(name, at string) {
	if at = path.Clean(at); !path.IsAbs(at) || slices.ContainsFunc(it.app.spec.Volumes, func(v workload.Volume) bool { return v.Path == at }) {
		return
	}
	v := compose.ServiceName(name)
	taken := map[string]bool{}
	for _, o := range it.app.spec.Volumes {
		taken[o.Name] = true
	}
	it.app.spec.Volumes = append(it.app.spec.Volumes, workload.Volume{Name: fresh(taken, cmp.Or(v, "data"), 60), Path: at})
	it.Data = append(it.Data, at)
}

// address adds a domain, unless it is one that only leads to the old server.
func (it *Item) address(a Address) {
	a.Host = strings.ToLower(strings.TrimSpace(a.Host))
	if a.Path = strings.TrimSuffix(path.Clean("/"+a.Path), "/"); a.Path == "" {
		a.Strip = false
	}
	switch {
	case a.Host == "":
	case oldHostRe.MatchString(a.Host):
		it.note("%s leads to the old server only, so it stays there.", a.Host)
	case state.ValidateDomain(a.Host) != nil:
		it.note("The address %s stays behind: DokForge takes plain host names.", a.Host)
	default:
		it.Addresses = append(it.Addresses, a)
	}
}

// oldHostRe matches names with an IP address in them, which the platforms
// give out.
var oldHostRe = regexp.MustCompile(`(^|\.)(traefik\.me|sslip\.io|nip\.io)$`)

// schedule adds a scheduled command.
func (it *Item) schedule(j Job) {
	if strings.TrimSpace(j.Command) == "" {
		it.note("The scheduled script %s has to be set up by hand: DokForge runs commands.", j.Name)
		return
	}
	if at, ok := map[string]string{"every_minute": "* * * * *", "hourly": "0 * * * *", "daily": "0 0 * * *", "weekly": "0 0 * * 0",
		"monthly": "0 0 1 * *", "yearly": "0 0 1 1 *"}[strings.TrimPrefix(j.Schedule, "@")]; ok {
		j.Schedule = at
	}
	taken := map[string]bool{}
	for _, o := range it.Jobs {
		if o.Service == j.Service {
			taken[o.Name] = true
		}
	}
	j.Name = fresh(taken, name(j.Name, "job", 40), 40)
	it.Jobs = append(it.Jobs, j)
}
