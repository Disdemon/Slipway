package state

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/Slipway/internal/workload"
)

// Build variables: which of a service's variables and secrets its builds
// get. See docs/adr/0048-build-variables.md.

// BuildScope says where a variable reaches.
type BuildScope string

const (
	// ScopeRuntime is a variable only the running container gets. It is
	// the default, and is never stored.
	ScopeRuntime BuildScope = "runtime"
	// ScopeBuild is a variable both the build and the container get.
	ScopeBuild BuildScope = "build"
	// ScopeBuildOnly is a variable only the build gets.
	ScopeBuildOnly BuildScope = "build-only"
)

// ParseBuildScope reads a scope as the API and CLI write it.
func ParseBuildScope(s string) (BuildScope, error) {
	switch scope := BuildScope(strings.ToLower(strings.TrimSpace(s))); scope {
	case ScopeRuntime, ScopeBuild, ScopeBuildOnly:
		return scope, nil
	}
	return "", kindError(ErrInvalid, fmt.Errorf("%q is not a scope: use runtime, build or build-only", s))
}

// buildNameRe is a name a build can take: an argument name, a secret ID and
// an environment variable all at once.
var buildNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ValidBuildName checks the name of a variable a build is to get.
func ValidBuildName(name string) error {
	switch {
	case !buildNameRe.MatchString(name):
		return fmt.Errorf("%q cannot reach a build: a build variable's name is letters, digits and underscores, not starting with a digit", name)
	case strings.HasPrefix(name, "SLIPWAY_"):
		return fmt.Errorf("%s: names starting with SLIPWAY_ are Slipway's", name)
	case name == "GIT_AUTH_TOKEN" || name == "GIT_AUTH_HEADER":
		// BuildKit would send it to the git server.
		return fmt.Errorf("%s is BuildKit's own secret for fetching repositories", name)
	}
	return nil
}

// validateBuildVars checks a service's scopes.
func validateBuildVars(vars map[string]BuildScope) error {
	for _, name := range slices.Sorted(maps.Keys(vars)) {
		if s := vars[name]; s != ScopeBuild && s != ScopeBuildOnly {
			return fmt.Errorf("%s: %q is not a scope: use runtime, build or build-only", name, s)
		}
		if err := ValidBuildName(name); err != nil {
			return err
		}
	}
	return nil
}

// RuntimeEnv is env without the variables that only builds get.
func RuntimeEnv(env map[string]string, vars map[string]BuildScope) map[string]string {
	out := env
	cloned := false
	for name, scope := range vars {
		if scope != ScopeBuildOnly {
			continue
		}
		if _, ok := out[name]; !ok {
			continue
		}
		if !cloned {
			out, cloned = maps.Clone(env), true
		}
		delete(out, name)
	}
	return out
}

// runtimeSpec is spec as the container sees it.
func runtimeSpec(spec workload.Spec, vars map[string]BuildScope) workload.Spec {
	spec.Env = RuntimeEnv(spec.Env, vars)
	return spec
}

// BuildVariable is one variable a build gets.
type BuildVariable struct {
	Name  string
	Value string
	// Secret is true for a secret, and for a variable that refers to one:
	// the build gets it as a secret mount, never as an argument.
	Secret bool
}

// BuildInputs are the variables svc's builds get, by name, with references
// resolved, and the names marked for the build that have no value. env are
// the services of its environment, which say what refers to a secret.
func BuildInputs(svc Service, env []Service) (vars []BuildVariable, missing []string) {
	if len(svc.BuildVars) == 0 {
		return nil, nil
	}
	values := svc.Resolved
	if values == nil {
		values = rawVars(svc)
	}
	byName := make(map[string]Service, len(env)+1)
	for _, s := range env {
		byName[s.Name] = s
	}
	byName[svc.Name] = svc
	for _, name := range slices.Sorted(maps.Keys(svc.BuildVars)) {
		v, ok := values[name]
		if !ok {
			missing = append(missing, name)
			continue
		}
		vars = append(vars, BuildVariable{Name: name, Value: v,
			Secret: fromSecret(byName, svc.Name, name, map[string]bool{})})
	}
	return vars, missing
}

// fromSecret reports whether a variable is a secret or refers to one,
// however far.
func fromSecret(byName map[string]Service, service, name string, seen map[string]bool) bool {
	id := service + "." + name
	if seen[id] {
		return false
	}
	seen[id] = true
	svc, ok := byName[service]
	if !ok {
		return false
	}
	if _, ok := svc.Secrets[name]; ok {
		return true
	}
	for _, m := range referenceRe.FindAllStringSubmatch(rawVars(svc)[name], -1) {
		if fromSecret(byName, m[1], m[2], seen) {
			return true
		}
	}
	return false
}

// buildInputsChanged reports whether a change to a service built from git
// changes what its builds get, so the image it runs is out of date.
func buildInputsChanged(before Service, beforeEnv []Service, after Service, afterEnv []Service) bool {
	a, _ := BuildInputs(before, beforeEnv)
	b, _ := BuildInputs(after, afterEnv)
	return !slices.Equal(a, b)
}

// BuildValues are what a builder fetches to run one build.
type BuildValues struct {
	Variables []BuildVariable
	// Missing names the variables marked for the build that have no value.
	Missing []string
	// VariablesKey changes when any variable does, SecretsKey when a
	// secret one does; each is empty without them. They are MACs under the
	// project's key, so they reveal nothing about the values, and go into
	// BuildKit's cache key.
	VariablesKey string
	SecretsKey   string
}

// BuildValues implements Store.
func (s *PostgresStore) BuildValues(ctx context.Context, nodeID, workloadName string, number int) (BuildValues, error) {
	var out BuildValues
	var serviceID, envID, projectID string
	err := s.pool.QueryRow(ctx,
		`SELECT s.id, s.environment_id, s.project_id FROM builds b JOIN services s ON s.id = b.service_id
		 WHERE b.node_id = $1 AND s.workload = $2 AND b.number = $3 AND b.status IN ('queued', 'running')`,
		nodeID, workloadName, number).Scan(&serviceID, &envID, &projectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, ErrNotFound
	}
	if err != nil {
		return out, err
	}
	env, err := s.listServices(ctx, s.pool, "s.environment_id = $1", envID)
	if err != nil {
		return out, err
	}
	i := slices.IndexFunc(env, func(x Service) bool { return x.ID == serviceID })
	if i < 0 {
		return out, ErrNotFound
	}
	out.Variables, out.Missing = BuildInputs(env[i], env)
	if out.VariablesKey, err = s.buildKey(projectID, "variables", out.Variables); err != nil {
		return out, err
	}
	secrets := slices.DeleteFunc(slices.Clone(out.Variables), func(v BuildVariable) bool { return !v.Secret })
	out.SecretsKey, err = s.buildKey(projectID, "secrets", secrets)
	return out, err
}

// buildKey identifies a set of build variables without revealing them.
func (s *PostgresStore) buildKey(projectID, what string, vars []BuildVariable) (string, error) {
	if len(vars) == 0 {
		return "", nil
	}
	box, err := s.keys.box(projectScope(projectID))
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(vars)
	if err != nil {
		return "", err
	}
	mac := box.MAC(append([]byte("build-"+what+"\x00"), data...))
	// Half is plenty to tell values apart, and fits in a host name.
	return hex.EncodeToString(mac[:16]), nil
}
