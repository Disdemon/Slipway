// Command import-coolify converts Coolify's Compose templates
// (https://github.com/coollabsio/coolify/tree/main/templates/compose,
// Apache-2.0) into DokForge community templates: a template.toml and a
// dokforge.toml per app, in catalogue/templates. Each one it writes loads
// as DokForge checks every template; the rest are listed in a report with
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

	"go.yaml.in/yaml/v3"

	"github.com/Disdemon/DokForge/catalogue/internal/convert"
	"github.com/Disdemon/DokForge/internal/compose"
	"github.com/Disdemon/DokForge/internal/state"
	"github.com/Disdemon/DokForge/templates"
)

// Source is the credit every converted template carries.
const Source = "Converted from Coolify's templates (Apache-2.0), github.com/coollabsio/coolify"

func main() {
	from := flag.String("from", "", "Coolify's templates/compose folder")
	out := flag.String("out", "catalogue/templates", "where to write the templates")
	digests := flag.String("digests", "catalogue/digests.json", "the versions that images without one were pinned to; those not in it are looked up")
	report := flag.String("report", "catalogue/import-report.md", "where to write what was left out and why")
	versions := flag.String("versions", "catalogue/versions.json", "the images that update-images replaced by newer ones since")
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
	newer, err := convert.ReadVersions(*versions)
	if err != nil {
		fail(err)
	}
	pins, err := convert.ReadPins(*digests)
	if err != nil {
		fail(err)
	}
	var skipped []string
	written := 0
	kept := map[string]bool{}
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
		files, err := Convert(name, src, func(image string) (string, error) {
			pins.Look([]string{image})
			return pins.Pin(image)
		})
		if slices.Contains(better, files.Name) {
			err = errors.New("the template from Dokploy's catalogue is the more complete one")
		}
		if err == nil && slices.ContainsFunc(verified, func(t templates.Template) bool { return t.Name == files.Name }) {
			err = errors.New("DokForge has a verified template of it")
		}
		if err != nil {
			skipped = append(skipped, fmt.Sprintf("- %s: %v", name, err))
			continue
		}
		dir := filepath.Join(*out, files.Name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fail(err)
		}
		files.Files["dokforge.toml"] = newer.Lay(files.Name, files.Files["dokforge.toml"])
		for f, content := range files.Files {
			if err := os.WriteFile(filepath.Join(dir, f), []byte(content), 0o644); err != nil {
				fail(err)
			}
		}
		// Its logo, unless import-dokploy found one.
		has := slices.ContainsFunc(templates.LogoFiles, func(f string) bool {
			_, err := os.Stat(filepath.Join(dir, f))
			return err == nil
		})
		if ext, logo := convert.ReadLogo(filepath.Join(*from, "../../public", readHeader(src).logo)); logo != nil && !has && !strings.Contains(readHeader(src).logo, "default.") {
			if err := os.WriteFile(filepath.Join(dir, "logo"+ext), logo, 0o644); err != nil {
				fail(err)
			}
		}
		kept[files.Name] = true
		written++
	}
	// One it wrote before and cannot now goes.
	old, _ := filepath.Glob(filepath.Join(*out, "*", "template.toml"))
	for _, p := range old {
		dir := filepath.Dir(p)
		raw, err := os.ReadFile(p)
		if err != nil {
			fail(err)
		}
		if bytes.Contains(raw, []byte(Source)) && !kept[filepath.Base(dir)] {
			if err := os.RemoveAll(dir); err != nil {
				fail(err)
			}
		}
	}
	var r bytes.Buffer
	fmt.Fprintf(&r, "# Coolify import report\n\nWritten by `go run ./catalogue/cmd/import-coolify`. %d templates converted, %d left out:\n\n",
		written, len(skipped))
	r.WriteString(strings.Join(skipped, "\n"))
	r.WriteString("\n")
	if err := os.WriteFile(*report, r.Bytes(), 0o644); err != nil {
		fail(err)
	}
	if err := pins.Write(*digests); err != nil {
		fail(err)
	}
	fmt.Printf("%d converted, %d left out (see %s)\n", written, len(skipped), *report)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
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

var (
	declRe = regexp.MustCompile(`^SERVICE_(?:URL|FQDN)_([A-Z0-9_]+?)(?:_(\d+))?$`)
	// Coolify's generated values: SERVICE_<KIND>_<ID>.
	magicRe   = regexp.MustCompile(`^SERVICE_(URL|FQDN|USER|PASSWORD_64|PASSWORD|HEX_64|HEX_32|HEX_128|BASE64_64|BASE64_128|BASE64|REALBASE64_64|REALBASE64_128|REALBASE64)_([A-Z0-9_]+)$`)
	portRe    = regexp.MustCompile(`_\d+$`)
	notNameRe = regexp.MustCompile(`[^A-Za-z0-9]`)
	plainVar  = regexp.MustCompile(`^\$\{?([A-Za-z_][A-Za-z0-9_]*)\}?$`)
	// ${VAR:-default} or ${VAR-default}, whose default other uses share.
	defaultRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*):?-([^}$]*)\}`)
)

// Convert turns one Coolify template into a DokForge one. pin gives an image
// that names no version the one to run.
func Convert(file string, src []byte, pin func(string) (string, error)) (convert.Converted, error) {
	h := readHeader(src)
	if h.ignore {
		return convert.Converted{}, errors.New("marked ignore in Coolify")
	}
	tpl := compose.ServiceName(file)
	if !state.ValidStackName(tpl) {
		return convert.Converted{}, fmt.Errorf("%q is not a stack name", tpl)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil || len(doc.Content) == 0 {
		return convert.Converted{}, fmt.Errorf("not valid YAML: %v", err)
	}
	// Coolify's variables belong to the whole template: a default given
	// in one service applies wherever the variable is used.
	defaults := map[string]string{}
	for _, m := range defaultRe.FindAllStringSubmatch(string(src), -1) {
		if _, ok := defaults[m[1]]; !ok && !strings.HasPrefix(m[1], "SERVICE_") {
			defaults[m[1]] = m[2]
		}
	}
	convert.Fix(file, doc.Content[0])
	before, after := convert.Jobs(doc.Content[0])
	decls, optional, err := prepare(doc.Content[0], h.port, defaults)
	if err != nil {
		return convert.Converted{}, err
	}
	if len(decls) == 0 {
		return convert.Converted{}, errors.New("has no web address (SERVICE_URL_...): DokForge templates answer at a domain")
	}
	text, err := yaml.Marshal(doc.Content[0])
	if err != nil {
		return convert.Converted{}, err
	}
	text, inputs, err := sentinels(text, defaults)
	if err != nil {
		return convert.Converted{}, err
	}
	f, err := compose.Load(text, defaults)
	if err != nil {
		return convert.Converted{}, err
	}
	plans, warnings := compose.Translate(f, compose.Source{})
	for _, w := range warnings {
		if !convert.Benign(w) {
			return convert.Converted{}, errors.New(w)
		}
	}
	for i := range plans {
		image := &plans[i].Spec.Image
		if plans[i].Database == nil && *image != "" && convert.Floating(*image) && !strings.Contains(*image, "SERVICE_") {
			if *image, err = pin(*image); err != nil {
				return convert.Converted{}, err
			}
		}
	}
	return convert.Build(convert.App{
		Name: tpl, Description: h.slogan, Category: convert.Category(h.category), Website: h.documentation, Tags: h.tags,
		Source: Source, Origin: "Coolify's catalogue", Port: h.port, Web: decls, Optional: optional, Inputs: inputs, Plans: plans, PreDeploy: before, After: after,
		Value: valueOf,
	})
}

// valueOf says what one of Coolify's generated values is.
func valueOf(name string) (convert.Kind, string, error) {
	m := magicRe.FindStringSubmatch(name)
	if m == nil {
		return 0, "", fmt.Errorf("uses %s, which DokForge does not make", name)
	}
	kind, id := m[1], m[2]
	switch kind {
	case "URL", "FQDN":
		id = strings.TrimRight(portRe.ReplaceAllString(id, ""), "_")
		if kind == "URL" {
			return convert.Address, id, nil
		}
		return convert.Domain, id, nil
	case "USER":
		u := strings.ToLower(notNameRe.ReplaceAllString(id, ""))
		if u == "" || u == "root" || u[0] >= '0' && u[0] <= '9' {
			u = "app"
		}
		return convert.Literal, u, nil
	}
	return convert.Secret, map[string]string{
		"PASSWORD": "alnum:32", "PASSWORD_64": "alnum:64", "HEX_32": "hex:16", "HEX_64": "hex:32", "HEX_128": "hex:64",
		"BASE64": "base64:24", "BASE64_64": "base64:48", "BASE64_128": "base64:96",
		"REALBASE64": "base64:24", "REALBASE64_64": "base64:48", "REALBASE64_128": "base64:96",
	}[kind], nil
}

// prepare edits a template's YAML before it is translated: it takes out
// the domains it declares and Coolify's own keys, and variables that are
// only an unset ${VAR}, which the person deploying can add later.
func prepare(root *yaml.Node, headerPort int, defaults map[string]string) ([]convert.Web, []string, error) {
	services := convert.MapValue(root, "services")
	if services == nil || services.Kind != yaml.MappingNode {
		return nil, nil, errors.New("has no services")
	}
	var decls []convert.Web
	optional := map[string]bool{}
	for i := 0; i+1 < len(services.Content); i += 2 {
		svc, body := services.Content[i].Value, services.Content[i+1]
		if body.Kind != yaml.MappingNode {
			continue
		}
		convert.DeleteKey(body, "exclude_from_hc")
		convert.Relax(body)
		env := convert.MapValue(body, "environment")
		if env == nil {
			continue
		}
		keep := func(key, value string, hasValue bool) (bool, error) {
			if m := declRe.FindStringSubmatch(key); m != nil && (!hasValue || value == "" || strings.HasPrefix(value, "/") || itself(m[1], value)) {
				port, _ := strconv.Atoi(m[2])
				if port == 0 {
					port = cmp.Or(headerPort, 80)
				}
				decls = append(decls, convert.Web{ID: m[1], Service: svc, Port: port, Path: strings.TrimSuffix(pathOf(value), "/")})
				return false, nil
			} else if m != nil {
				return false, fmt.Errorf("serves %s at %s, which is no path", key, value)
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

// sentinels replaces each use of a Coolify variable ($SERVICE_X, ${SERVICE_X}
// or ${SERVICE_X:-default}) with a sentinel, and each use of a variable with
// no default anywhere, or a required one (${VAR:?}), with an input's
// sentinel. $$ stays a literal $.
func sentinels(text []byte, defaults map[string]string) ([]byte, []convert.Input, error) {
	var inputs []convert.Input
	addInput := func(name string, required bool) {
		for i := range inputs {
			if inputs[i].Name == name {
				inputs[i].Required = inputs[i].Required || required
				return
			}
		}
		inputs = append(inputs, convert.Input{Name: name, Required: required})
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
			out.WriteString(convert.Sentinel(name))
		case strings.HasPrefix(modifier, ":?") || strings.HasPrefix(modifier, "?"):
			addInput(name, true)
			out.WriteString(convert.InputSentinel(name))
		case modifier == "":
			if _, ok := defaults[name]; ok {
				out.WriteString(s[i:end]) // interpolated from the shared default
				break
			}
			addInput(name, false)
			out.WriteString(convert.InputSentinel(name))
		default:
			out.WriteString(s[i:end]) // ${VAR:-default}: interpolated
		}
		i = end - 1
	}
	return out.Bytes(), inputs, nil
}

// better are apps whose template in Dokploy's catalogue is kept: these ask
// for a second domain, or leave out its database, or how the app reaches its
// cache. Checked 2026-12-27.
var better = []string{"argilla", "electricsql", "hatchet", "mindsdb", "paymenter"}

// itself reports whether the value of a domain's variable is only that domain
// again, as SERVICE_URL_APP_3000: ${SERVICE_URL_APP_3000}.
func itself(id, value string) bool {
	m := regexp.MustCompile(`^\$\{?(SERVICE_[A-Z0-9_]+)\}?$`).FindStringSubmatch(value)
	if m == nil {
		return false
	}
	d := declRe.FindStringSubmatch(m[1])
	return d != nil && d[1] == id
}

// pathOf is the path a domain's variable gives, if any.
func pathOf(value string) string {
	if strings.HasPrefix(value, "/") {
		return value
	}
	return ""
}
