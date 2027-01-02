package controlplane

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/BurntSushi/toml"

	"github.com/Disdemon/DokForge/internal/manifest"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/templates"
)

// Templates people save from their projects: see
// docs/adr/0084-own-templates.md.

// What becomes of a variable or a secret in a template.
const (
	// ChoiceKeep writes a variable's value into the template.
	ChoiceKeep = "keep"
	// ChoiceNew makes a new value whenever the template is deployed.
	ChoiceNew = "new"
	// ChoiceAsk asks whoever deploys it.
	ChoiceAsk = "ask"
)

// OwnTemplateValue is a variable or secret of an environment, and what a
// template made of the environment does with it.
type OwnTemplateValue struct {
	Service string `json:"service"`
	Key     string `json:"key"`
	// Secret is one whose value never goes into a template. Value is a
	// variable's.
	Secret bool   `json:"secret,omitempty"`
	Value  string `json:"value,omitempty"`
	// Sensitive is a variable that looks like it should have been a secret.
	Sensitive bool   `json:"sensitive,omitempty"`
	Choice    string `json:"choice"`

	// make is how a new value is made: like the one there is.
	make string
}

// OwnTemplateDraft is what saving an environment as a template would do.
type OwnTemplateDraft struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Category    string `json:"category"`
	// Replaces is set when the environment was saved before.
	Replaces bool `json:"replaces,omitempty"`
	// Services are what the template deploys, and Domains what it asks a
	// domain for each of.
	Services []string           `json:"services"`
	Domains  []string           `json:"domains"`
	Values   []OwnTemplateValue `json:"values"`
	// Notes are what is not part of the template.
	Notes []string `json:"notes"`
}

// OwnTemplateRequest saves an environment as a template. Values nobody chose
// for are done with as the draft suggests.
type OwnTemplateRequest struct {
	Name        string            `json:"name"`
	Title       string            `json:"title"`
	Description string            `json:"description"`
	Category    string            `json:"category,omitempty"`
	Choices     map[string]string `json:"choices"`
}

// ownTemplate is an environment on its way to a template.
type ownTemplate struct {
	services []state.Service
	values   []OwnTemplateValue
	hosts    []ownHost
	notes    []string
	// secrets are the secret values, each with the first that has it, as
	// service.KEY.
	secrets map[string]string
}

// ownHost is a domain of a service, which a template asks for.
type ownHost struct{ host, service string }

var (
	oneReferenceRe = regexp.MustCompile(`^\$\{\{[^{}]+\}\}$`)
	// referencedURLRe is an address whose password, if it has one, is a
	// reference: nothing in it is secret.
	referencedURLRe = regexp.MustCompile(`^[a-z][a-z0-9+.-]*://(?:(?:[\w.-]*|\$\{\{[^{}]+\}\}):\$\{\{[^{}]+\}\}@)?(?:[\w.-]+|\$\{\{[^{}]+\}\})(?::(?:[0-9]+|\$\{\{[^{}]+\}\}))?(?:/(?:[\w-]*|\$\{\{[^{}]+\}\}))?(?:\?sslmode=[a-z-]+)?$`)
	sharedRe        = regexp.MustCompile(`\$\{\{\s*` + state.SharedName + `\.([A-Za-z_][A-Za-z0-9_]*)\s*\}\}`)
	inputInTextRe   = regexp.MustCompile(`\{\{\s*[a-z][a-z0-9_]*\s*\}\}`)
	sensitiveKeyRe  = regexp.MustCompile(`(?i)(password|passwd|pwd|secret|token|apikey|(^|_)(key|pass|auth|salt|credentials?|dsn)$|(api|private|access|encryption|signing|app|license)_?key)`)
	publicKeyRe     = regexp.MustCompile(`(?i)(public|publishable|site)_?key`)
	passwordInURLRe = regexp.MustCompile(`://[^/\s:@]*:[^/\s@$]+@`)
	// madeKeyRe is a secret an app makes up for itself, rather than one of
	// somebody else's service.
	madeKeyRe   = regexp.MustCompile(`(?i)(password|passwd|(^|_)pass$|secret|salt|encryption|jwt|session|cookie|signing|hash|nonce|pepper|(^|_)app_key$)`)
	othersKeyRe = regexp.MustCompile(`(?i)(smtp|mail|stripe|openai|anthropic|github|gitlab|google|aws|s3|azure|slack|discord|telegram|twilio|sendgrid|resend|postmark|oauth|client|api_?key|webhook|sentry|license)`)
	hexRe       = regexp.MustCompile(`^[0-9a-f]{16,}$`)
	uuidRe      = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	alnumRe     = regexp.MustCompile(`^[A-Za-z0-9_.!-]+$`)
	base64Re    = regexp.MustCompile(`^[A-Za-z0-9+/]{20,}={0,2}$`)
	notKeyRe    = regexp.MustCompile(`[^a-z0-9]+`)
)

// howToMake says how to make a value like v, or nothing when v has a form
// DokForge cannot make.
func howToMake(v string) string {
	switch {
	case uuidRe.MatchString(v):
		return "uuid"
	case hexRe.MatchString(v) && len(v)%2 == 0 && len(v) <= 512:
		return "hex:" + strconv.Itoa(len(v)/2)
	case alnumRe.MatchString(v) && !strings.HasPrefix(v, "sk-"):
		return "alnum:" + strconv.Itoa(min(max(len(v), 24), 256))
	case base64Re.MatchString(v) && len(v)%4 == 0:
		return "base64:" + strconv.Itoa(min(len(v)/4*3-strings.Count(v, "="), 256))
	}
	return ""
}

// isSecretText tells a value worth hiding from one that is a word, such as a
// secret somebody set to true or production.
func isSecretText(v string) bool {
	return len(v) >= 16 || len(v) >= 8 && strings.ContainsAny(v, "0123456789")
}

func valueID(service, key string) string { return service + "." + key }

// drafted copies an environment's services as a template deploys them, with
// nothing that belongs to this environment alone, and lists the values there
// are to decide about.
func drafted(services []state.Service, shared state.Service) (*ownTemplate, error) {
	d := &ownTemplate{secrets: map[string]string{}}
	if len(services) == 0 {
		return nil, invalidArg("there is nothing here to make a template of yet")
	}
	services = slices.Clone(services)
	slices.SortFunc(services, func(a, b state.Service) int { return strings.Compare(a.Name, b.Name) })
	volumes := map[string]string{}
	for _, s := range services {
		if s.Git != nil && s.Git.Uploaded() {
			return nil, invalidArg("%s was uploaded with dok up, and a template needs an image or a Git repository: connect %s to its repository first", s.Name, s.Name)
		}
		for _, v := range s.Spec.Volumes {
			if _, ok := volumes[v.Name]; ok {
				continue
			}
			// Volumes are shared by name: named after a service of the
			// template, nothing else has one of its name.
			volumes[v.Name] = v.Name
			if !slices.ContainsFunc(services, func(o state.Service) bool { return strings.HasPrefix(v.Name, o.Name+"-") }) {
				volumes[v.Name] = s.Name + "-" + v.Name
			}
		}
	}
	pinned := false
	// Databases first: their passwords are what the others may have copies of.
	for _, s := range services {
		if s.Database != nil {
			for _, k := range slices.Sorted(maps.Keys(s.Secrets)) {
				d.secrets[s.Secrets[k]] = valueID(s.Name, k)
			}
		}
	}
	for _, s := range services {
		s.Spec.Env = maps.Clone(s.Spec.Env)
		if s.Spec.Env == nil {
			s.Spec.Env = map[string]string{}
		}
		pinned = pinned || s.PinnedNode != ""
		s.PinnedNode, s.Replicas = "", max(s.Replicas, 1)
		s.Spec.Volumes = slices.Clone(s.Spec.Volumes)
		for i, v := range s.Spec.Volumes {
			s.Spec.Volumes[i].Name = volumes[v.Name]
		}
		s.Domains = slices.Clone(s.Domains)
		for i, dom := range s.Domains {
			d.hosts = append(d.hosts, ownHost{dom.Host, s.Name})
			if dom.Rules != nil && len(dom.Rules.BasicAuth) > 0 {
				rules := *dom.Rules
				rules.BasicAuth = nil
				s.Domains[i].Rules = &rules
				d.notes = append(d.notes, fmt.Sprintf("The passwords that visitors of %s need. Set them again in its Domains tab.", dom.Host))
			}
		}
		if s.Public != nil {
			d.notes = append(d.notes, fmt.Sprintf("The public address of %s.", s.Name))
		}
		if s.Database != nil {
			// Its user, password and name are made with it.
			s.SecretKeys, s.Secrets = nil, nil
		}
		secrets := map[string]string{}
		for k, v := range s.Secrets {
			secrets[k] = v
		}
		// What everything here shares goes where it is used.
		for _, k := range slices.Sorted(maps.Keys(s.Spec.Env)) {
			v := s.Spec.Env[k]
			if m := sharedRe.FindStringSubmatch(v); m != nil && oneReferenceRe.MatchString(v) {
				if secret, ok := shared.Secrets[m[1]]; ok {
					delete(s.Spec.Env, k)
					secrets[k] = secret
					continue
				}
			}
			for _, m := range sharedRe.FindAllStringSubmatch(v, -1) {
				value, ok := shared.Spec.Env[m[1]]
				if !ok {
					return nil, invalidArg("%s of %s has the shared secret %s inside a longer text, which a template cannot have: set it as a secret of %s", k, s.Name, m[1], s.Name)
				}
				v = strings.ReplaceAll(v, m[0], value)
			}
			s.Spec.Env[k] = v
		}
		for _, k := range slices.Sorted(maps.Keys(secrets)) {
			v := secrets[k]
			if m := sharedRe.FindStringSubmatch(v); m != nil && oneReferenceRe.MatchString(v) {
				if secret, ok := shared.Secrets[m[1]]; ok {
					v = secret
				} else {
					v = shared.Spec.Env[m[1]]
				}
				secrets[k] = v
			}
			if oneReferenceRe.MatchString(v) || state.HasReference(v) && referencedURLRe.MatchString(v) {
				s.Spec.Env[k] = v
				delete(secrets, k)
				continue
			}
			// Another secret with the same value follows the first, or the two
			// would no longer be the same.
			if first, ok := d.secrets[v]; ok && isSecretText(v) {
				s.Spec.Env[k] = "${{" + first + "}}"
				delete(secrets, k)
				continue
			}
			d.secrets[v] = valueID(s.Name, k)
			x := OwnTemplateValue{Service: s.Name, Key: k, Secret: true, Choice: ChoiceAsk, make: howToMake(v)}
			if x.make != "" && madeKeyRe.MatchString(k) && !othersKeyRe.MatchString(k) {
				x.Choice = ChoiceNew
			}
			d.values = append(d.values, x)
		}
		s.SecretKeys, s.Secrets = slices.Sorted(maps.Keys(secrets)), nil
		d.services = append(d.services, s)
	}
	for _, s := range d.services {
		if s.Database == nil {
			for _, k := range slices.Sorted(maps.Keys(s.Spec.Env)) {
				v := s.Spec.Env[k]
				if first, ok := d.secrets[v]; ok && isSecretText(v) {
					s.Spec.Env[k] = "${{" + first + "}}"
					continue
				}
				if inputInTextRe.MatchString(v) {
					return nil, invalidArg("%s of %s has a word in {{ }}, which a template takes for something to fill in", k, s.Name)
				}
				if state.HasReference(v) && !passwordInURLRe.MatchString(v) {
					continue // it follows what it refers to
				}
				x := OwnTemplateValue{Service: s.Name, Key: k, Value: v, Choice: ChoiceKeep, make: howToMake(v)}
				if len(v) >= 6 && sensitiveKeyRe.MatchString(k) && !publicKeyRe.MatchString(k) || passwordInURLRe.MatchString(v) {
					x.Sensitive, x.Choice = true, ChoiceAsk
				}
				d.values = append(d.values, x)
			}
		}
	}
	slices.SortStableFunc(d.values, func(a, b OwnTemplateValue) int { return strings.Compare(a.Service, b.Service) })
	if pinned {
		d.notes = append(d.notes, "Which server each service runs on.")
	}
	return d, nil
}

// inputName makes the key of an input that no other has.
func inputName(taken map[string]bool, names ...string) string {
	for _, n := range names {
		n = strings.Trim(notKeyRe.ReplaceAllString(strings.ToLower(n), "_"), "_")
		if n == "" || n[0] < 'a' || n[0] > 'z' {
			n = "v_" + n
		}
		n = strings.TrimRight(n[:min(len(n), 28)], "_")
		if !taken[n] {
			taken[n] = true
			return n
		}
	}
	for i := 2; ; i++ {
		n := fmt.Sprintf("%s_%d", strings.Trim(notKeyRe.ReplaceAllString(strings.ToLower(names[0]), "_"), "_"), i)
		if len(n) > 32 {
			n = fmt.Sprintf("value_%d", i)
		}
		if !taken[n] {
			taken[n] = true
			return n
		}
	}
}

// files writes the template, with the choices made.
func (d *ownTemplate) files(req OwnTemplateRequest) (map[string]string, map[string]string, error) {
	type input struct {
		Key     string `toml:"key"`
		Label   string `toml:"label"`
		Hint    string `toml:"hint,omitempty"`
		Kind    string `toml:"kind"`
		Default string `toml:"default,omitempty"`
	}
	meta := struct {
		Title       string                       `toml:"title"`
		Description string                       `toml:"description"`
		Category    string                       `toml:"category"`
		Inputs      []input                      `toml:"inputs,omitempty"`
		Generate    map[string]map[string]string `toml:"generate,omitempty"`
	}{Title: req.Title, Description: req.Description, Category: req.Category, Generate: map[string]map[string]string{}}
	taken := map[string]bool{templates.DomainInput.Key: true}
	services := slices.Clone(d.services)
	byName := map[string]*state.Service{}
	for i := range services {
		services[i].Spec.Env = maps.Clone(services[i].Spec.Env)
		services[i].SecretKeys = slices.Clone(services[i].SecretKeys)
		byName[services[i].Name] = &services[i]
	}
	// Domains first, as whoever deploys it thinks of them first.
	type swap struct{ from, to string }
	var hosts []swap
	seen := map[string]bool{}
	for _, h := range d.hosts {
		if seen[h.host] {
			continue
		}
		seen[h.host] = true
		key := templates.DomainInput.Key
		if len(hosts) > 0 {
			key = inputName(taken, h.service+"_domain")
			meta.Inputs = append(meta.Inputs, input{Key: key, Label: "Domain of " + h.service, Kind: "domain"})
		}
		hosts = append(hosts, swap{h.host, "{{" + key + "}}"})
	}
	many := map[string]int{}
	for _, v := range d.values {
		many[v.Key]++
	}
	choices := map[string]string{}
	for _, v := range d.values {
		id := valueID(v.Service, v.Key)
		choice := v.Choice
		if c := req.Choices[id]; c != "" {
			choice = c
			choices[id] = c
		}
		svc := byName[v.Service]
		give := func(spec string) {
			if meta.Generate[v.Service] == nil {
				meta.Generate[v.Service] = map[string]string{}
			}
			meta.Generate[v.Service][v.Key] = spec
			if !v.Secret {
				delete(svc.Spec.Env, v.Key)
				svc.SecretKeys = append(svc.SecretKeys, v.Key)
			}
		}
		label, hint := v.Key, "Used by "+v.Service+"."
		if many[v.Key] > 1 {
			label += " of " + v.Service
		}
		switch {
		case choice == ChoiceKeep && v.Secret:
			return nil, nil, invalidArg("%s of %s is a secret, so its value cannot be in a template: make a new one, or ask for it", v.Key, v.Service)
		case choice == ChoiceKeep:
		case choice == ChoiceNew:
			give(cmp.Or(v.make, "alnum:32"))
		case choice == ChoiceAsk && (v.Secret || v.Sensitive):
			key := inputName(taken, v.Key, v.Service+"_"+v.Key)
			meta.Inputs = append(meta.Inputs, input{Key: key, Label: label, Kind: templates.KindSecret, Hint: hint + " Kept as a secret."})
			give("input:" + key)
		case choice == ChoiceAsk:
			key := inputName(taken, v.Key, v.Service+"_"+v.Key)
			in := input{Key: key, Label: label, Kind: "text", Default: v.Value, Hint: hint}
			if len(v.Value) > 200 || strings.ContainsAny(v.Value, "\"\\\r\n\t{}") {
				return nil, nil, invalidArg("%s of %s is too long to ask for, or has quotes, backslashes, braces or line breaks: keep it as it is", v.Key, v.Service)
			}
			meta.Inputs = append(meta.Inputs, in)
			svc.Spec.Env[v.Key] = "{{" + key + "}}"
		default:
			return nil, nil, invalidArg("%s: %q is not keep, new or ask", id, choice)
		}
	}
	for id := range req.Choices {
		if _, ok := choices[id]; !ok {
			return nil, nil, invalidArg("there is no variable %s any more: load the page again", id)
		}
	}
	file := string(manifest.ExportServices(services))
	for i := range meta.Inputs {
		for _, h := range hosts {
			// An address people are asked for starts out empty.
			if meta.Inputs[i].Kind == "text" && holdsHost(meta.Inputs[i].Default, h.from) {
				meta.Inputs[i].Default = ""
			}
		}
	}
	for _, h := range hosts {
		file = replaceHost(file, h.from, h.to)
	}
	// A secret may have been typed a second time, such as in a command.
	escape := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`)
	for v, id := range d.secrets {
		if isSecretText(v) && (strings.Contains(file, v) || strings.Contains(file, escape.Replace(v)) || slices.ContainsFunc(meta.Inputs, func(in input) bool { return strings.Contains(in.Default, v) })) {
			return nil, nil, invalidArg("the value of the secret %s is also written in a variable, a command or another setting here, so the template would give it away: use ${{%s}} there instead, or ask for that variable", id, id)
		}
	}
	var b bytes.Buffer
	if err := toml.NewEncoder(&b).Encode(meta); err != nil {
		return nil, nil, err
	}
	return map[string]string{
		"template.toml":   b.String(),
		manifest.FileName: "# " + req.Title + ", saved from a project.\n" + file,
	}, choices, nil
}

func inHost(c byte) bool {
	return c == '-' || c == '.' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// replaceHost puts to where text has a host, and not where it is a piece of a
// longer one.
func replaceHost(text, host, to string) string {
	var b strings.Builder
	for {
		i := strings.Index(text, host)
		if i < 0 {
			b.WriteString(text)
			return b.String()
		}
		end := i + len(host)
		b.WriteString(text[:i])
		// A sentence may end with a host.
		after := end < len(text) && inHost(text[end]) && !(text[end] == '.' && (end+1 == len(text) || !inHost(text[end+1])))
		if i > 0 && inHost(text[i-1]) || after {
			b.WriteString(host)
		} else {
			b.WriteString(to)
		}
		text = text[end:]
	}
}

func holdsHost(text, host string) bool { return replaceHost(text, host, "") != text }

// ownDraft reads an environment as a template.
func (cp *ControlPlane) ownDraft(ctx context.Context, project, env string) (*ownTemplate, error) {
	services, err := cp.environmentServices(ctx, project, env)
	if err != nil {
		return nil, storeErr(err)
	}
	shared, err := cp.store.SharedService(ctx, project, env)
	if err != nil {
		return nil, storeErr(err)
	}
	d, err := drafted(services, shared)
	if err != nil {
		return nil, err
	}
	for _, s := range services {
		if s.Database != nil {
			continue
		}
		jobs, err := cp.store.ListCronJobs(ctx, project, env, s.Name)
		if err != nil {
			return nil, storeErr(err)
		}
		if len(jobs) > 0 {
			d.notes = append(d.notes, fmt.Sprintf("The cron jobs of %s.", s.Name))
		}
	}
	return d, nil
}

// DraftOwnTemplate says what saving an environment as a template would do.
func (cp *ControlPlane) DraftOwnTemplate(ctx context.Context, project, env string) (OwnTemplateDraft, error) {
	env = cmp.Or(env, state.DefaultEnvironment)
	d, err := cp.ownDraft(ctx, project, env)
	if err != nil {
		return OwnTemplateDraft{}, err
	}
	out := OwnTemplateDraft{Name: project, Title: titleOfName(project), Category: "Other",
		Services: []string{}, Domains: []string{}, Values: d.values, Notes: append([]string{}, d.notes...)}
	if out.Values == nil {
		out.Values = []OwnTemplateValue{}
	}
	for _, s := range d.services {
		out.Services = append(out.Services, s.Name)
	}
	for _, h := range d.hosts {
		if !slices.Contains(out.Domains, h.host) {
			out.Domains = append(out.Domains, h.host)
		}
	}
	saved, err := cp.store.OwnTemplates(ctx)
	if err != nil {
		return out, storeErr(err)
	}
	for _, t := range saved {
		if t.Project != project || t.Environment != env {
			continue
		}
		out.Replaces, out.Name = true, t.Name
		if was, err := templates.LoadOwn(t.Name, t.Files); err == nil {
			out.Title, out.Description, out.Category = was.Title, was.Description, was.Category
			if was.Description == d.describe() {
				out.Description = ""
			}
		}
		for i, v := range out.Values {
			if c := t.Choices[valueID(v.Service, v.Key)]; c != "" && !(c == ChoiceKeep && v.Secret) {
				out.Values[i].Choice = c
			}
		}
		break
	}
	return out, nil
}

// describe says what it deploys, where nobody said what it is for.
func (d *ownTemplate) describe() string {
	var names []string
	for _, s := range d.services {
		names = append(names, s.Name)
	}
	if len(names) > 6 {
		names = append(names[:5], fmt.Sprintf("%d more", len(names)-5))
	}
	if n := len(names); n > 1 {
		return "Deploys " + strings.Join(names[:n-1], ", ") + " and " + names[n-1] + "."
	}
	return "Deploys " + names[0] + "."
}

// titleOfName makes a title of a project's name.
func titleOfName(name string) string {
	words := strings.ReplaceAll(name, "-", " ")
	r, n := utf8.DecodeRuneInString(words)
	if n == 0 {
		return name
	}
	return strings.ToUpper(string(r)) + words[n:]
}

// SaveOwnTemplate saves an environment as a template, or saves it again.
func (cp *ControlPlane) SaveOwnTemplate(ctx context.Context, project, env string, req OwnTemplateRequest) (templates.Template, error) {
	env = cmp.Or(env, state.DefaultEnvironment)
	req.Name, req.Title, req.Description = strings.TrimSpace(req.Name), strings.TrimSpace(req.Title), strings.TrimSpace(req.Description)
	req.Category = cmp.Or(strings.TrimSpace(req.Category), "Other")
	if req.Title == "" || strings.ContainsAny(req.Title, "\r\n") {
		return templates.Template{}, invalidArg("give the template a title")
	}
	d, err := cp.ownDraft(ctx, project, env)
	if err != nil {
		return templates.Template{}, err
	}
	if req.Description == "" {
		req.Description = d.describe()
	}
	files, choices, err := d.files(req)
	if err != nil {
		return templates.Template{}, err
	}
	if !state.ValidStackName(req.Name) {
		return templates.Template{}, invalidArg("a template's name is lowercase letters, digits and dashes, starts with a letter and has at most 32 characters")
	}
	if _, err := templates.LoadOwn(req.Name, files); err != nil {
		return templates.Template{}, &invalidArgError{fmt.Errorf("this cannot be a template: %w", err)}
	}
	saved, err := cp.store.SaveOwnTemplate(ctx, state.OwnTemplate{Name: req.Name, Files: files, Choices: choices,
		Project: project, Environment: env, SavedBy: state.ActorFrom(ctx).Name}, cp.now())
	if err != nil {
		return templates.Template{}, storeErr(err)
	}
	cp.log.Info("template saved", "template", saved.Name, "from", envLabel(project, env))
	cp.events.Publish(Event{Kind: EventTemplates})
	return ownTemplateView(saved)
}

// DeleteOwnTemplate removes one. Apps deployed from it stay as they are.
func (cp *ControlPlane) DeleteOwnTemplate(ctx context.Context, name string) error {
	if err := cp.store.DeleteOwnTemplate(ctx, name); err != nil {
		return storeErr(err)
	}
	cp.log.Info("template removed", "template", name)
	cp.events.Publish(Event{Kind: EventTemplates})
	return nil
}

func ownTemplateView(saved state.OwnTemplate) (templates.Template, error) {
	t, err := templates.LoadOwn(saved.Name, saved.Files)
	if err != nil {
		return t, fmt.Errorf("template %s: %w", saved.Name, err)
	}
	t.Saved = &templates.Saved{Project: saved.Project, Environment: saved.Environment, By: saved.SavedBy, At: saved.UpdatedAt}
	return t, nil
}

// ownTemplates are all of them; one a newer DokForge does not read is left out.
func (cp *ControlPlane) ownTemplates(ctx context.Context) ([]templates.Template, error) {
	saved, err := cp.store.OwnTemplates(ctx)
	if err != nil {
		return nil, storeErr(err)
	}
	var out []templates.Template
	for _, s := range saved {
		t, err := ownTemplateView(s)
		if err != nil {
			cp.log.Warn("saved template does not load", "err", err)
			continue
		}
		out = append(out, t)
	}
	return out, nil
}
