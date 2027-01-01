package state

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// Variable references and secrets. See
// docs/adr/0010-environments-and-variables.md.

// The variables DokForge sets on every service.
const (
	VarProject     = "DOKFORGE_PROJECT"
	VarEnvironment = "DOKFORGE_ENVIRONMENT"
	VarService     = "DOKFORGE_SERVICE"
	VarPrivateHost = "DOKFORGE_PRIVATE_HOST"
	VarPublicURL   = "DOKFORGE_PUBLIC_URL"
)

// referenceRe matches ${{ service.VARIABLE }}.
var referenceRe = regexp.MustCompile(`\$\{\{\s*([a-z0-9](?:[a-z0-9-]*[a-z0-9])?)\.([A-Za-z_][A-Za-z0-9_]*)\s*\}\}`)

// HasReference reports whether s refers to a variable.
func HasReference(s string) bool { return referenceRe.MatchString(s) }

// builtinVars are the variables DokForge sets on a service.
func builtinVars(svc Service) map[string]string {
	vars := map[string]string{
		VarProject:     svc.Project,
		VarEnvironment: environmentName(svc.Environment),
		VarService:     svc.Name,
		VarPrivateHost: svc.PrivateHost(),
	}
	if len(svc.Domains) > 0 {
		vars[VarPublicURL] = "https://" + svc.Domains[0].Host
	}
	return vars
}

// rawVars are a service's variables before resolving: its own, its secrets,
// and DokForge's, which win.
func rawVars(svc Service) map[string]string {
	vars := make(map[string]string, len(svc.Spec.Env)+len(svc.Secrets)+5)
	maps.Copy(vars, svc.Spec.Env)
	maps.Copy(vars, svc.Secrets)
	if !svc.shared {
		maps.Copy(vars, builtinVars(svc))
	}
	return vars
}

// resolver resolves the variables of the services of one environment.
type resolver struct {
	scope  string // project/environment, for messages
	raw    map[string]map[string]string
	done   map[string]map[string]string
	active map[string]bool
	strict bool
	// only, when set, makes failures strict only while resolving that
	// service's own variables: root is the service being resolved.
	only  string
	root  string
	notes []string
	err   error
}

// resolveVariables resolves the variables of every service of an
// environment, by service name. With strict, a reference that does not
// resolve is an error; otherwise it becomes empty and notes say so.
func resolveVariables(scope string, services []Service, strict bool) (map[string]map[string]string, []string, error) {
	return resolve(&resolver{scope: scope, strict: strict}, services)
}

// resolveStrictFor is resolveVariables, strict about the references of the
// service named only and lenient about the rest: a service being saved must
// resolve, but another service's broken reference, such as to a secret not
// yet set in a copied environment, is not its problem.
func resolveStrictFor(scope string, services []Service, only string) (map[string]map[string]string, []string, error) {
	// The service named goes first, so nothing it needs was cached leniently.
	sorted := slices.Clone(services)
	slices.SortStableFunc(sorted, func(a, b Service) int {
		switch {
		case a.Name == only && b.Name != only:
			return -1
		case b.Name == only && a.Name != only:
			return 1
		}
		return 0
	})
	return resolve(&resolver{scope: scope, only: only}, sorted)
}

func resolve(r *resolver, services []Service) (map[string]map[string]string, []string, error) {
	r.raw, r.done, r.active = map[string]map[string]string{}, map[string]map[string]string{}, map[string]bool{}
	for _, svc := range services {
		r.raw[svc.Name] = rawVars(svc)
		r.done[svc.Name] = map[string]string{}
	}
	out := make(map[string]map[string]string, len(services))
	for _, svc := range services {
		r.root = svc.Name
		vars := make(map[string]string, len(r.raw[svc.Name]))
		for _, k := range slices.Sorted(maps.Keys(r.raw[svc.Name])) {
			vars[k] = r.value(svc.Name, k)
			if r.err != nil {
				return nil, nil, r.err
			}
		}
		out[svc.Name] = vars
	}
	return out, r.notes, nil
}

// value resolves one variable, which exists.
func (r *resolver) value(service, key string) string {
	if v, ok := r.done[service][key]; ok {
		return v
	}
	id := service + "." + key
	if r.active[id] {
		r.fail(service, fmt.Sprintf("${{%s}} refers back to itself", id))
		return ""
	}
	r.active[id] = true
	v := referenceRe.ReplaceAllStringFunc(r.raw[service][key], func(ref string) string {
		m := referenceRe.FindStringSubmatch(ref)
		target, name := m[1], m[2]
		vars, ok := r.raw[target]
		switch {
		case !ok && target == SharedName:
			r.fail(target, fmt.Sprintf("%s's %s refers to %s, but %s has no shared variable %s", service, key, ref, r.scope, name))
			return ""
		case !ok:
			r.fail(target, fmt.Sprintf("%s's %s refers to %s, but %s has no service %s", service, key, ref, r.scope, target))
			return ""
		case !hasKey(vars, name) && target == SharedName:
			r.fail(target, fmt.Sprintf("%s's %s refers to the shared variable %s, which %s does not have", service, key, name, r.scope))
			return ""
		case !hasKey(vars, name):
			r.fail(target, fmt.Sprintf("%s's %s refers to %s, but %s has no variable %s", service, key, ref, target, name))
			return ""
		}
		return r.value(target, name)
	})
	delete(r.active, id)
	r.done[service][key] = v
	return v
}

func hasKey(m map[string]string, k string) bool {
	_, ok := m[k]
	return ok
}

// fail records a reference that does not resolve; target is the service it
// points into. With only, it is an error for the service named only and for
// references into it: saving a service must not break those who use it.
func (r *resolver) fail(target, msg string) {
	if r.strict || (r.only != "" && (r.root == r.only || target == r.only)) {
		if r.err == nil {
			r.err = kindError(ErrInvalid, fmt.Errorf("%s", msg))
		}
		return
	}
	if note := msg + "; it is empty here"; !slices.Contains(r.notes, note) {
		r.notes = append(r.notes, note)
	}
}

// validateSecrets checks secret variables, and that none is also a plain
// variable of spec.
func validateSecrets(secrets, env map[string]string) error {
	for _, k := range slices.Sorted(maps.Keys(secrets)) {
		if k == "" || strings.ContainsAny(k, "=\x00") || strings.ContainsRune(secrets[k], 0) {
			return fmt.Errorf("secret %q is not a valid variable", k)
		}
		if strings.HasPrefix(k, "DOKFORGE_") {
			return fmt.Errorf("secret %s: names starting with DOKFORGE_ are DokForge's", k)
		}
		if _, ok := env[k]; ok {
			return fmt.Errorf("%s is both a variable and a secret; a name is one or the other", k)
		}
	}
	return nil
}

// sortedKeys returns m's keys in order, or nil if it has none.
func sortedKeys(m map[string]string) []string {
	if len(m) == 0 {
		return nil
	}
	return slices.Sorted(maps.Keys(m))
}

// referrers names the services, among services, whose variables or secrets
// refer to the service named target.
func referrers(services []Service, target string) []string {
	var out []string
	for _, svc := range services {
		for _, v := range rawVars(svc) {
			if slices.ContainsFunc(referenceRe.FindAllStringSubmatch(v, -1), func(m []string) bool { return m[1] == target }) {
				out = append(out, svc.Name)
				break
			}
		}
	}
	return out
}
