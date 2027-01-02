package build

import (
	"cmp"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	agentv1 "github.com/Disdemon/DokForge/gen/go/dokforge/agent/v1"
)

// Build variables and build secrets. See docs/adr/0049-build-variables.md.
//
// A plain variable is a Dockerfile build argument. A secret, or a variable
// that refers to one, is a BuildKit secret mount: it is in no layer, no
// cache entry and no image history. Railpack takes both as secrets. Values
// reach buildctl in its environment, never on a command line, except plain
// Dockerfile arguments, which the image's history shows anyway.

// varEnvPrefix names the environment variables that carry values to
// buildctl, so no variable's own name can change how buildctl runs.
const varEnvPrefix = "DOKFORGE_BUILD_VAR_"

// minMasked is the shortest secret, or line of one, masked in a build log:
// shorter ones would blank out ordinary text.
const minMasked = 4

var varNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// buildVars are the variables of one build. The zero value is none.
type buildVars struct {
	all []*agentv1.BuildVariable
	// key and secretsKey change with the variables, and with the secret
	// ones.
	key, secretsKey string
	missing         []string
	// mask are secret values the variables are made of, which the log hides.
	mask []string
	// auth is the directory in the BuildKit container with the build's
	// registry sign-ins; "" without any.
	auth string
}

func varsOf(r *agentv1.GetBuildSecretsResponse) (buildVars, error) {
	v := buildVars{all: r.GetVariables(), key: r.GetVariablesKey(), secretsKey: r.GetSecretsKey(), missing: r.GetMissing(),
		mask: r.GetMask()}
	for _, x := range v.all {
		// Names go into command lines and a Dockerfile.
		if !varNameRe.MatchString(x.GetName()) {
			return buildVars{}, fmt.Errorf("%q cannot be a build variable's name", x.GetName())
		}
	}
	return v, nil
}

// describe writes what the build gets to its log: names, never values.
func (v buildVars) describe(log io.Writer) {
	var args, secrets []string
	for _, x := range v.all {
		if x.GetSecret() {
			secrets = append(secrets, x.GetName())
		} else {
			args = append(args, x.GetName())
		}
	}
	if len(args) > 0 {
		fmt.Fprintf(log, "Build variables: %s\n", strings.Join(args, ", "))
	}
	if len(secrets) > 0 {
		fmt.Fprintf(log, "Build secrets: %s\n", strings.Join(secrets, ", "))
	}
	if len(v.missing) > 0 {
		fmt.Fprintf(log, "Marked for the build but not set: %s\n", strings.Join(v.missing, ", "))
	}
}

// env is buildctl's environment for the variables.
func (v buildVars) env() []string {
	var env []string
	for i, x := range v.all {
		env = append(env, varEnvPrefix+strconv.Itoa(i)+"="+x.GetValue())
	}
	if v.auth != "" {
		env = append(env, "DOCKER_CONFIG="+v.auth)
	}
	return env
}

func (v buildVars) secretFlag(i int) []string {
	return []string{"--secret", "id=" + v.all[i].GetName() + ",env=" + varEnvPrefix + strconv.Itoa(i)}
}

// dockerfileFlags are the buildctl flags for a Dockerfile build.
func (v buildVars) dockerfileFlags() []string {
	var out []string
	for i, x := range v.all {
		if x.GetSecret() {
			out = append(out, v.secretFlag(i)...)
		} else {
			out = append(out, "--opt", "build-arg:"+x.GetName()+"="+x.GetValue())
		}
	}
	// BuildKit does not key its cache on a secret's value: without this, a
	// step that read the old value, or another service's, would be reused.
	// An extra host name is part of every RUN step's key.
	if v.secretsKey != "" {
		out = append(out, "--opt", "add-hosts=dokforge-"+v.secretsKey+".invalid=127.0.0.1")
	}
	return out
}

// secretFlags pass every variable as a secret, as Railpack's steps and the
// plan step take them.
func (v buildVars) secretFlags() []string {
	var out []string
	for i := range v.all {
		out = append(out, v.secretFlag(i)...)
	}
	return out
}

// masked lists what a build log must not show: each secret value, those the
// variables are made of, and each line of one, longest first.
func (v buildVars) masked() []string {
	secrets := slices.Clone(v.mask)
	for _, x := range v.all {
		if x.GetSecret() {
			secrets = append(secrets, x.GetValue())
		}
	}
	var out []string
	for _, value := range secrets {
		parts := []string{strings.TrimSpace(value)}
		if strings.ContainsAny(value, "\r\n") {
			parts = strings.FieldsFunc(value, func(r rune) bool { return r == '\r' || r == '\n' })
		}
		for _, p := range parts {
			if p = strings.TrimSpace(p); len(p) >= minMasked {
				out = append(out, p)
			}
		}
	}
	slices.SortFunc(out, func(a, b string) int { return cmp.Or(cmp.Compare(len(b), len(a)), cmp.Compare(a, b)) })
	return slices.Compact(out)
}
