// Package templates holds DokForge's app templates: each is a folder with a
// dokforge.toml and a template.toml describing it. The verified ones are
// built into dokd and deploy-tested in CI; community ones come from
// catalogues dokd fetches. See docs/adr/0021-templates.md and
// docs/adr/0038-community-templates.md.
package templates

import (
	"cmp"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/Disdemon/DokForge/internal/compose"
	"github.com/Disdemon/DokForge/internal/manifest"
	"github.com/Disdemon/DokForge/internal/state"
)

//go:embed */template.toml */dokforge.toml */logo.svg */logo.png
var files embed.FS

// ErrNotFound means there is no template of that name.
var ErrNotFound = errors.New("no such template")

// Template is one app DokForge can deploy in a step.
type Template struct {
	// Name is the template's folder, and the default name of its stack.
	Name        string `json:"name" toml:"-"`
	Title       string `json:"title" toml:"title"`
	Description string `json:"description" toml:"description"`
	// Category groups templates in the gallery.
	Category string `json:"category" toml:"category"`
	Website  string `json:"website" toml:"website"`
	// Inputs are what the person deploying it gives; domain always.
	Inputs []Input `json:"inputs" toml:"inputs"`
	// Generate names, by service, the secrets made for it when it is
	// deployed, each as KIND:LENGTH (see generate).
	Generate map[string]map[string]string `json:"-" toml:"generate"`
	// Show names the generated secrets the person deploying it needs,
	// such as an admin password, as service.KEY: the deploy shows them
	// once, since DokForge never shows a secret again.
	Show []string `json:"show,omitempty" toml:"show"`
	// Notes say what to do once it is deployed, with {{input}} filled in.
	Notes string `json:"notes" toml:"notes"`
	// Check is what the deploy tests fetch at the domain to know it works.
	Check Check `json:"check" toml:"check"`
	// Tags are words the gallery's search also matches.
	Tags []string `json:"tags,omitempty" toml:"tags"`
	// Source credits where a template came from, such as another
	// project's catalogue, and its licence.
	Source string `json:"source,omitempty" toml:"source"`

	// Tier is verified for the built-in templates, deploy-tested in CI,
	// community for a catalogue's, and own for those people saved from
	// their projects.
	Tier string `json:"tier" toml:"-"`
	// Catalogue names the catalogue a community template came from.
	Catalogue string `json:"catalogue,omitempty" toml:"-"`

	// Made names the secrets made for it when it is deployed, by service.
	Made map[string][]string `json:"made,omitempty" toml:"-"`

	// Saved says where one's own template came from.
	Saved *Saved `json:"saved,omitempty" toml:"-"`

	// Digest is the hash of the template's files, and Tried what starting
	// exactly those files gave, when somebody tried a community one.
	Digest string       `json:"digest,omitempty" toml:"-"`
	Tried  *TrialResult `json:"tried,omitempty" toml:"-"`

	// Needs is the first version of DokForge that can run it as it is, such as
	// v0.6.0, where an older one would get it wrong without noticing.
	Needs string `json:"-" toml:"needs"`
	// Replaces are the digests a tested template had before.
	Replaces []string `json:"-" toml:"-"`

	// Services, Databases and Images are read from its dokforge.toml.
	Services  []string `json:"services" toml:"-"`
	Databases []string `json:"databases" toml:"-"`
	Images    []string `json:"images" toml:"-"`
	// Volumes are the volumes it makes, as name:/path, and Ports the
	// container ports its domains route to, as service:port: shown before
	// a community template deploys.
	Volumes []string `json:"volumes" toml:"-"`
	Ports   []string `json:"ports" toml:"-"`
	// Parts are its services and databases, with what each runs, keeps and
	// uses: what the marketplace draws.
	Parts []Part `json:"parts,omitempty" toml:"-"`
	// File is its dokforge.toml as written, with {{input}} placeholders.
	File string `json:"file" toml:"-"`

	// LogoID is the start of its logo's hash, or empty without one: the
	// address of the logo changes when it does.
	LogoID string `json:"logo,omitempty" toml:"-"`
	Logo   Logo   `json:"-" toml:"-"`
}

// Saved is what a template somebody made of a project was made of.
type Saved struct {
	Project     string    `json:"project"`
	Environment string    `json:"environment"`
	By          string    `json:"by,omitempty"`
	At          time.Time `json:"at"`
}

// Part is one service or database of a template.
type Part struct {
	Name string `json:"name"`
	// Image is a service's, or Repository what it is built from; Engine and
	// Version are a database's.
	Image      string `json:"image,omitempty"`
	Repository string `json:"repository,omitempty"`
	Engine     string `json:"engine,omitempty"`
	Version    string `json:"version,omitempty"`
	// Port is the container port its domain routes to.
	Port    int      `json:"port,omitempty"`
	Volumes []string `json:"volumes,omitempty"`
	// Uses names the parts its variables or command refer to, or it waits
	// for.
	Uses []string `json:"uses,omitempty"`
	// Once is a part that runs once per deploy and stops.
	Once bool `json:"once,omitempty"`
}

// Input is a value the person deploying a template gives.
type Input struct {
	Key   string `json:"key" toml:"key"`
	Label string `json:"label" toml:"label"`
	Hint  string `json:"hint,omitempty" toml:"hint"`
	// Kind is domain, email, text or secret. A secret one goes into the
	// secrets [generate] gives it to as input:KEY, and never into the file.
	Kind     string `json:"kind" toml:"kind"`
	Default  string `json:"default,omitempty" toml:"default"`
	Optional bool   `json:"optional,omitempty" toml:"optional"`
}

// Check is an HTTP request to a deployed template's domain: it answers
// below 400 (or with Status), and its body has Contains.
type Check struct {
	Path     string `json:"path" toml:"path"`
	Status   int    `json:"status,omitempty" toml:"status"`
	Contains string `json:"contains,omitempty" toml:"contains"`
}

// The tiers of templates.
const (
	TierVerified  = "verified"
	TierCommunity = "community"
	TierOwn       = "own"
)

// KindSecret is the kind of an input that is a secret.
const KindSecret = "secret"

// DomainInput is the input every template has: the domain its main
// service answers at.
var DomainInput = Input{Key: "domain", Label: "Domain", Kind: "domain",
	Hint: "Point its DNS record at your servers; DokForge gets the certificate."}

var (
	loadOnce sync.Once
	catalog  []Template
	loadErr  error
)

// All returns every built-in template, sorted by name. A template that
// does not load is a bug caught by the tests, and fails every call.
func All() ([]Template, error) {
	loadOnce.Do(func() {
		catalog, loadErr = Load(files)
		for i := range catalog {
			catalog[i].Tier = TierVerified
		}
	})
	return slices.Clone(catalog), loadErr
}

// Get returns one template.
func Get(name string) (Template, error) {
	all, err := All()
	if err != nil {
		return Template{}, err
	}
	for _, t := range all {
		if t.Name == name {
			return t, nil
		}
	}
	return Template{}, fmt.Errorf("%w %q", ErrNotFound, name)
}

// Load reads the templates in a folder of template folders, each with a
// template.toml and a dokforge.toml, and checks each the same way. It
// returns those that load, sorted by name, and an error for each that
// does not.
func Load(fsys fs.FS) ([]Template, error) {
	dirs, err := fs.Glob(fsys, "*/template.toml")
	if err != nil {
		return nil, err
	}
	var out []Template
	var errs []error
	for _, p := range dirs {
		t, err := loadOne(fsys, path.Dir(p), false)
		if err != nil {
			errs = append(errs, fmt.Errorf("template %s: %w", path.Dir(p), err))
			continue
		}
		out = append(out, t)
	}
	slices.SortFunc(out, func(a, b Template) int { return strings.Compare(a.Name, b.Name) })
	return out, errors.Join(errs...)
}

var (
	inputKeyRe    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	placeholderRe = regexp.MustCompile(`\{\{\s*([a-z][a-z0-9_]*)\s*\}\}`)
	emptyRe       = regexp.MustCompile(`\{\{\s*\}\}`)
	emailRe       = regexp.MustCompile(`^[^@\s"\\]+@[^@\s"\\]+\.[^@\s"\\]+$`)
	needsRe       = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)
	tagRe         = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,23}$`)
)

// loadOne reads and checks one template. One's own may do what a template for
// everybody may not: build from a repository, use an image without a version,
// and have no website or domain.
func loadOne(fsys fs.FS, name string, own bool) (Template, error) {
	meta, err := fs.ReadFile(fsys, path.Join(name, "template.toml"))
	if err != nil {
		return Template{}, err
	}
	var t Template
	md, err := toml.Decode(string(meta), &t)
	if err != nil {
		return Template{}, fmt.Errorf("template.toml: %w", err)
	}
	if extra := md.Undecoded(); len(extra) > 0 {
		return Template{}, fmt.Errorf("template.toml: unknown key %s", extra[0])
	}
	file, err := fs.ReadFile(fsys, path.Join(name, manifest.FileName))
	if err != nil {
		return Template{}, err
	}
	t.Name, t.File = name, string(file)
	t.Digest = filesDigest(map[string]string{"template.toml": string(meta), manifest.FileName: t.File})
	if !own || strings.Contains(t.File, "{{"+DomainInput.Key+"}}") {
		t.Inputs = append([]Input{DomainInput}, t.Inputs...)
	}
	if err := t.validate(own); err != nil {
		return Template{}, err
	}
	// It must render, with example inputs, into a dokforge.toml DokForge
	// runs as it is: no warnings, and every secret it names made.
	example := map[string]string{}
	for _, in := range t.Inputs {
		example[in.Key] = cmpOr(in.Default, exampleOf(in.Kind))
	}
	r, err := t.Render(example)
	if err != nil {
		return Template{}, err
	}
	f, err := manifest.Load([]byte(r.Content))
	if err != nil {
		return Template{}, fmt.Errorf("%s: %w", manifest.FileName, err)
	}
	if f.Project != "" {
		return Template{}, fmt.Errorf("%s names project %s; a template is deployed into any project", manifest.FileName, f.Project)
	}
	plans, warnings := manifest.Translate(f, compose.Source{}, nil)
	if len(warnings) > 0 {
		return Template{}, fmt.Errorf("%s: %s", manifest.FileName, strings.Join(warnings, "; "))
	}
	if err := waits(plans); err != nil {
		return Template{}, err
	}
	t.Parts = partsOf(plans)
	for svc, keys := range t.Generate {
		for k, spec := range keys {
			if strings.HasPrefix(spec, "input:") {
				continue
			}
			if t.Made == nil {
				t.Made = map[string][]string{}
			}
			t.Made[svc] = append(t.Made[svc], k)
		}
		slices.Sort(t.Made[svc])
	}
	for _, p := range plans {
		if p.Database != nil {
			t.Databases = append(t.Databases, p.Name)
			continue
		}
		t.Services = append(t.Services, p.Name)
		if p.Spec.Image != "" {
			t.Images = append(t.Images, p.Spec.Image)
		}
		for _, v := range p.Spec.Volumes {
			t.Volumes = append(t.Volumes, v.Name+":"+v.Path)
		}
		for _, d := range p.Domains {
			t.Ports = append(t.Ports, fmt.Sprintf("%s:%d", p.Name, cmp.Or(d.Port, state.DefaultDomainPort)))
		}
		for _, d := range p.Domains {
			if d.Rules == nil {
				continue
			}
			for _, x := range d.Rules.Paths {
				if i := slices.IndexFunc(plans, func(o compose.Plan) bool { return o.Name == cmp.Or(x.Service, p.Name) }); i < 0 ||
					plans[i].Database != nil || plans[i].Spec.Once != nil {
					return Template{}, fmt.Errorf("%s: path %s leads to %s, which is no service of the file that can be visited", p.Name, x.Path, x.Service)
				}
			}
		}
		if err := pinned(p.Spec.Image); err != nil && !own {
			return Template{}, fmt.Errorf("%s: %w", p.Name, err)
		}
		// Volumes are shared by name within an environment: named after
		// their service, or one of the template they share it with, another
		// app's cannot be this one's.
		for _, v := range p.Spec.Volumes {
			if !slices.ContainsFunc(plans, func(o compose.Plan) bool { return strings.HasPrefix(v.Name, o.Name+"-") }) {
				return Template{}, fmt.Errorf("%s: volume %s must be named %s-..., since volumes are shared by name in an environment", p.Name, v.Name, p.Name)
			}
		}
		for _, k := range p.NeedsSecrets {
			if _, ok := t.Generate[p.Name][k]; !ok {
				return Template{}, fmt.Errorf("%s needs secret %s, which [generate.%s] does not make", p.Name, k, p.Name)
			}
		}
	}
	for svc, keys := range t.Generate {
		i := slices.IndexFunc(plans, func(p compose.Plan) bool { return p.Name == svc })
		if i < 0 {
			return Template{}, fmt.Errorf("[generate.%s] is for a service the file does not have", svc)
		}
		for k := range keys {
			if !slices.Contains(plans[i].NeedsSecrets, k) {
				return Template{}, fmt.Errorf("[generate.%s] makes %s, which is not in the service's secrets", svc, k)
			}
		}
	}
	for _, name := range LogoFiles {
		if raw, err := fs.ReadFile(fsys, path.Join(t.Name, name)); err == nil {
			t.setLogo(name, raw)
			break
		}
	}
	return t, nil
}

func partsOf(plans []compose.Plan) []Part {
	out := make([]Part, 0, len(plans))
	for _, p := range plans {
		part := Part{Name: p.Name, Once: p.Spec.Once != nil}
		if p.Database != nil {
			part.Engine, part.Version = p.Database.Engine, p.Database.Version
		} else {
			part.Image = p.Spec.Image
		}
		if p.Git != nil {
			part.Repository = p.Git.Repository
		}
		for _, v := range p.Spec.Volumes {
			part.Volumes = append(part.Volumes, v.Path)
		}
		if len(p.Domains) > 0 {
			part.Port = cmp.Or(p.Domains[0].Port, state.DefaultDomainPort)
		}
		var texts []string
		for _, k := range slices.Sorted(maps.Keys(p.Spec.Env)) {
			// A database may be called what its app is: only a host's
			// variable names a part with nothing around it.
			if v := p.Spec.Env[k]; hostKeyRe.MatchString(k) || strings.ContainsAny(v, ":/@{") {
				texts = append(texts, v)
			}
		}
		text := strings.Join(append(texts, p.Spec.Command...), "\n")
		for _, q := range plans {
			if q.Name != p.Name && (refersTo(text, q.Name) || slices.Contains(p.Spec.WaitFor, q.Name) || leadsTo(p, q.Name)) {
				part.Uses = append(part.Uses, q.Name)
			}
		}
		out = append(out, part)
	}
	return out
}

// leadsTo reports whether a path of one of a service's domains leads to
// another.
func leadsTo(p compose.Plan, name string) bool {
	return slices.ContainsFunc(p.Domains, func(d state.Domain) bool {
		return d.Rules != nil && slices.ContainsFunc(d.Rules.Paths, func(x state.PathRoute) bool { return x.Service == name })
	})
}

// ErrWaits is a template whose services each need another one first.
var ErrWaits = errors.New("its services wait for each other")

var hostKeyRe = regexp.MustCompile(`(?i)(host|hostname|server|servers|addr|address|endpoint|url|uri)$`)

var referenceRe = regexp.MustCompile(`\$\{\{\s*([a-z0-9-]+)\.`)

// waits makes sure the services can be deployed one after another: one that
// refers to ${{other.KEY}}, or waits for it, is deployed after the other.
func waits(plans []compose.Plan) error {
	needs := map[string][]string{}
	for _, p := range plans {
		needs[p.Name] = append(needs[p.Name], p.Spec.WaitFor...)
		for _, v := range p.Spec.Env {
			for _, m := range referenceRe.FindAllStringSubmatch(v, -1) {
				if m[1] != p.Name {
					needs[p.Name] = append(needs[p.Name], m[1])
				}
			}
		}
	}
	const visiting, done = 1, 2
	at := map[string]int{}
	var visit func(string) error
	visit = func(name string) error {
		at[name] = visiting
		for _, n := range needs[name] {
			if at[n] == visiting {
				return fmt.Errorf("%w: %s and %s", ErrWaits, n, name)
			}
			if at[n] == 0 {
				if err := visit(n); err != nil {
					return err
				}
			}
		}
		at[name] = done
		return nil
	}
	for _, p := range plans {
		if at[p.Name] == 0 {
			if err := visit(p.Name); err != nil {
				return err
			}
		}
	}
	return nil
}

// refersTo reports whether a text has the name of a part, not as a piece of
// a longer name.
func refersTo(text, name string) bool {
	inName := func(c byte) bool { return c == '-' || c == '_' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' }
	for at := 0; ; {
		i := strings.Index(text[at:], name)
		if i < 0 {
			return false
		}
		start, end := at+i, at+i+len(name)
		if (start == 0 || !inName(text[start-1])) && (end == len(text) || !inName(text[end])) {
			return true
		}
		at = start + 1
	}
}

func (t Template) validate(own bool) error {
	switch {
	case !state.ValidStackName(t.Name):
		return fmt.Errorf("folder name %q is not a stack name", t.Name)
	case t.Title == "" || t.Description == "" || t.Category == "":
		return errors.New("template.toml needs a title, description and category")
	case !strings.HasPrefix(t.Website, "https://") && !(own && t.Website == ""):
		return errors.New("template.toml needs a website, https://")
	case !strings.HasPrefix(t.Check.Path, "/") && !(own && t.Check.Path == ""):
		return errors.New("template.toml needs [check] with a path to test it at")
	case t.Needs != "" && !needsRe.MatchString(t.Needs):
		return errors.New("template.toml: needs is a version of DokForge, such as v0.6.0")
	case len(t.Title) > 60 || len(t.Description) > 400 || len(t.Category) > 30 || len(t.Source) > 200 || len(t.Tags) > 12:
		return errors.New("template.toml: title, description, category, source or tags are too long")
	}
	for _, tag := range t.Tags {
		if !tagRe.MatchString(tag) {
			return fmt.Errorf("tag %q must be lowercase letters, digits and dashes", tag)
		}
	}
	seen := map[string]bool{}
	for _, in := range t.Inputs {
		switch {
		case !inputKeyRe.MatchString(in.Key):
			return fmt.Errorf("input key %q must be lowercase letters, digits and _", in.Key)
		case seen[in.Key]:
			return fmt.Errorf("input %s is given twice (domain is always there)", in.Key)
		case in.Kind != "domain" && in.Kind != "email" && in.Kind != "text" && in.Kind != KindSecret:
			return fmt.Errorf("input %s: kind %q is not domain, email, text or secret", in.Key, in.Kind)
		case in.Kind == KindSecret && in.Default != "":
			return fmt.Errorf("input %s is secret, and a template has no secrets of its own: leave out its default", in.Key)
		case in.Label == "":
			return fmt.Errorf("input %s needs a label", in.Key)
		}
		seen[in.Key] = true
	}
	for _, text := range []string{t.File, t.Notes} {
		if emptyRe.MatchString(text) {
			return errors.New("{{}} names no input")
		}
		for _, m := range placeholderRe.FindAllStringSubmatch(text, -1) {
			if !seen[m[1]] {
				return fmt.Errorf("{{%s}} is not one of its inputs", m[1])
			}
			if slices.ContainsFunc(t.Inputs, func(in Input) bool { return in.Key == m[1] && in.Kind == KindSecret }) {
				return fmt.Errorf("{{%s}} is secret, so it cannot be in the file: give it to a secret in [generate], as input:%s", m[1], m[1])
			}
		}
	}
	for svc, keys := range t.Generate {
		for k, spec := range keys {
			if err := t.checkGenerate(svc, k, spec); err != nil {
				return err
			}
		}
	}
	for _, s := range t.Show {
		svc, k, _ := strings.Cut(s, ".")
		if _, ok := t.Generate[svc][k]; !ok {
			return fmt.Errorf("show %q is not service.KEY of a secret it generates", s)
		}
	}
	return nil
}

// pinned checks an image names a version: a tag other than latest, or a
// digest, so a template deploys what its tests deployed.
func pinned(image string) error {
	if strings.Contains(image, "@sha256:") {
		return nil
	}
	tag := ""
	if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") {
		tag = image[i+1:]
	}
	if tag == "" || tag == "latest" || strings.HasSuffix(tag, "-latest") {
		return fmt.Errorf("image %s must name a version, or be pinned to a digest", image)
	}
	return nil
}

func exampleOf(kind string) string {
	switch kind {
	case "domain":
		return "app.example.com"
	case "email":
		return "admin@example.com"
	}
	return "example"
}

// Placeholder stands for a value nobody has given yet, where what the
// template would do is shown before it is asked for.
func (in Input) Placeholder() string {
	switch in.Kind {
	case "domain":
		return "what-you-enter.example.com"
	case "email":
		return "what-you-enter@example.com"
	}
	return "(what you enter)"
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// Rendered is a template made ready to deploy.
type Rendered struct {
	// Content is its dokforge.toml with the inputs filled in.
	Content string
	// Secrets are the secrets made for it, by service; they are set when
	// the services are made, and are not in Content.
	Secrets map[string]map[string]string
	// Notes are its notes with the inputs filled in.
	Notes string
	// Shown are the secrets its Show names, to show once.
	Shown []Credential
}

// Credential is a generated secret shown once, when it is deployed.
type Credential struct {
	Service string `json:"service"`
	Key     string `json:"key"`
	Value   string `json:"value"`
}

// Render fills a template's inputs into its file and notes, and makes its
// secrets. Inputs are checked by their kind.
func (t Template) Render(inputs map[string]string) (Rendered, error) {
	values := map[string]string{}
	var errs []error
	for _, in := range t.Inputs {
		v := strings.TrimSpace(inputs[in.Key])
		if v == "" {
			v = in.Default
		}
		if err := checkInput(in, v); err != nil {
			errs = append(errs, err)
		}
		values[in.Key] = v
	}
	for k := range inputs {
		if !slices.ContainsFunc(t.Inputs, func(in Input) bool { return in.Key == k }) {
			errs = append(errs, fmt.Errorf("%s has no input %s", t.Name, k))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return Rendered{}, err
	}
	fill := func(s string) string {
		return placeholderRe.ReplaceAllStringFunc(s, func(m string) string {
			return values[placeholderRe.FindStringSubmatch(m)[1]]
		})
	}
	r := Rendered{Content: fill(t.File), Notes: strings.TrimSpace(fill(t.Notes))}
	secrets, err := t.generateAll(time.Now(), values)
	if err != nil {
		return Rendered{}, err
	}
	r.Secrets = secrets
	for _, s := range t.Show {
		svc, k, _ := strings.Cut(s, ".")
		r.Shown = append(r.Shown, Credential{Service: svc, Key: k, Value: r.Secrets[svc][k]})
	}
	return r, nil
}

// checkInput checks a value by its input's kind. Values go into TOML
// strings, so none may hold a quote, backslash or line break.
func checkInput(in Input, v string) error {
	if v == "" {
		if in.Optional {
			return nil
		}
		return fmt.Errorf("give %s (%s)", strings.ToLower(in.Label), in.Key)
	}
	switch in.Kind {
	case "domain":
		if err := state.ValidateDomain(v); err != nil {
			return fmt.Errorf("%s: %w", in.Key, err)
		}
	case "email":
		if !emailRe.MatchString(v) {
			return fmt.Errorf("%s: %q is not an email address", in.Key, v)
		}
	case KindSecret:
		if len(v) > 8192 || strings.ContainsRune(v, 0) {
			return fmt.Errorf("%s: at most 8192 characters", in.Key)
		}
	default:
		if len(v) > 200 || strings.ContainsAny(v, "\"\\\r\n\t{}") {
			return fmt.Errorf("%s: at most 200 characters, without quotes, backslashes, braces or line breaks", in.Key)
		}
	}
	return nil
}
