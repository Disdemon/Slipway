package compose

import (
	"errors"
	"maps"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/Disdemon/Slipway/internal/state"
)

// build.args and build.secrets, as Slipway's build variables. See
// docs/adr/0048-build-variables.md.

// loadBuildArgs reads build.args, a mapping or a list of NAME=value; a name
// without a value takes it from the shell that runs Compose.
func loadBuildArgs(n *yaml.Node, b *Build) error {
	b.Args = map[string]*string{}
	switch n.Kind {
	case yaml.MappingNode:
		for k, v := range pairs(n) {
			if v.Kind != yaml.ScalarNode {
				return errors.New("args." + k + " must be a single value")
			}
			if v.Tag == "!!null" {
				b.Args[k] = nil
				continue
			}
			value := v.Value
			b.Args[k] = &value
		}
	case yaml.SequenceNode:
		for _, v := range n.Content {
			k, value, ok := strings.Cut(v.Value, "=")
			if !ok {
				b.Args[k] = nil
				continue
			}
			b.Args[k] = &value
		}
	default:
		return errors.New("args must be a mapping or a list")
	}
	return nil
}

// loadBuildSecrets reads build.secrets: names of top-level secrets, each
// with the ID the Dockerfile mounts it by.
func loadBuildSecrets(n *yaml.Node, b *Build) error {
	if n.Kind != yaml.SequenceNode {
		return errors.New("secrets must be a list")
	}
	for _, v := range n.Content {
		var ref SecretRef
		switch v.Kind {
		case yaml.ScalarNode:
			ref = SecretRef{Source: v.Value}
		case yaml.MappingNode:
			for k, v := range pairs(v) {
				switch k {
				case "source":
					ref.Source = v.Value
				case "target":
					ref.ID = v.Value
				}
			}
		default:
			return errors.New("secrets must be names or mappings")
		}
		if ref.ID == "" {
			ref.ID = ref.Source
		}
		b.Secrets = append(b.Secrets, ref)
	}
	return nil
}

// loadTopSecrets reads the top-level secrets: whether each comes from an
// environment variable.
func loadTopSecrets(n *yaml.Node, f *File) {
	f.Secrets = map[string]bool{}
	for name, spec := range pairs(n) {
		fromEnv := false
		if spec.Kind == yaml.MappingNode {
			for k := range pairs(spec) {
				fromEnv = fromEnv || k == "environment"
			}
		}
		f.Secrets[name] = fromEnv
	}
}

// buildVars turns a built service's arguments and secrets into build
// variables of p: arguments are plain variables only the build gets, and a
// secret from the environment is one to set with slip env set --secret.
func buildVars(f *File, s Service, p *Plan, env map[string]string, warn func(format string, args ...any)) {
	vars := map[string]state.BuildScope{}
	for _, name := range slices.Sorted(maps.Keys(s.Build.Args)) {
		if err := state.ValidBuildName(name); err != nil {
			warn("build.args left out: %v", err)
			continue
		}
		value := s.Build.Args[name]
		current, set := env[name]
		switch {
		case value == nil && set:
			vars[name] = state.ScopeBuild
		case value == nil:
			warn("build.args %s has no value in the file: set it with slip env set --build-only %s %s=...", name, p.Name, name)
			vars[name] = state.ScopeBuildOnly
		case set:
			if current != *value {
				warn("build.args %s differs from the environment's: Slipway has one value per variable, the environment's is used", name)
			}
			vars[name] = state.ScopeBuild
		default:
			env[name] = *value
			vars[name] = state.ScopeBuildOnly
		}
	}
	for _, ref := range s.Build.Secrets {
		if !f.Secrets[ref.Source] {
			warn("build.secrets %s is left out: only secrets from an environment variable are imported; set it with slip env set --secret --build-only", ref.Source)
			continue
		}
		if err := state.ValidBuildName(ref.ID); err != nil {
			warn("build.secrets left out: %v", err)
			continue
		}
		if _, ok := env[ref.ID]; ok {
			warn("build.secrets %s is also a variable in the environment: the variable is used", ref.ID)
			vars[ref.ID] = state.ScopeBuild
			continue
		}
		vars[ref.ID] = state.ScopeBuildOnly
		p.NeedsSecrets = append(p.NeedsSecrets, ref.ID)
	}
	if len(vars) > 0 {
		p.BuildVars = vars
	}
}
