package state

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Disdemon/DokForge/internal/workload"
)

// Config files: see docs/adr/0056-config-files.md.

// FileChange is a config file to write.
type FileChange struct {
	Path    string
	Content string
	// Secret keeps the content as a secret rather than a variable.
	Secret bool
}

// SetFile implements Store.
func (s *PostgresStore) SetFile(ctx context.Context, project, env, name string, f FileChange, now time.Time) (Service, Change, error) {
	return s.changeService(ctx, project, env, name, now, deployMeta{}, func(cur Service, spec *workload.Spec, settings *serviceSettings) error {
		if cur.Database != nil {
			return kindError(ErrInvalid, fmt.Errorf("%s is a database: DokForge writes its configuration", cur.Label()))
		}
		if strings.ContainsRune(f.Content, 0) {
			return kindError(ErrInvalid, errors.New("only text files can be added"))
		}
		if len(f.Content) > workload.MaxFileBytes {
			return kindError(ErrInvalid, fmt.Errorf("a file can hold at most %d KiB", workload.MaxFileBytes>>10))
		}
		plain, secrets := maps.Clone(spec.Env), maps.Clone(settings.secrets)
		if plain == nil {
			plain = map[string]string{}
		}
		if secrets == nil {
			secrets = map[string]string{}
		}
		files := slices.Clone(spec.Files)
		var variable string
		if i := slices.IndexFunc(files, func(have workload.File) bool { return have.Path == f.Path }); i >= 0 {
			variable = files[i].Variable
		} else {
			variable = freeVariable(workload.FileVariable(f.Path), plain, secrets)
			files = append(files, workload.File{Path: f.Path, Variable: variable})
		}
		delete(plain, variable)
		delete(secrets, variable)
		if f.Secret {
			secrets[variable] = f.Content
		} else {
			plain[variable] = f.Content
		}
		spec.Files, spec.Env, settings.secrets = files, plain, secrets
		return nil
	})
}

// RemoveFile implements Store.
func (s *PostgresStore) RemoveFile(ctx context.Context, project, env, name, path string, now time.Time) (Service, Change, error) {
	return s.changeService(ctx, project, env, name, now, deployMeta{}, func(cur Service, spec *workload.Spec, settings *serviceSettings) error {
		i := slices.IndexFunc(spec.Files, func(f workload.File) bool { return f.Path == path })
		if i < 0 {
			return kindError(ErrNotFound, fmt.Errorf("%s has no file %s", cur.Label(), path))
		}
		variable := spec.Files[i].Variable
		spec.Files = slices.Delete(slices.Clone(spec.Files), i, i+1)
		// Left behind, the content would become a variable of the app.
		if !slices.ContainsFunc(spec.Files, func(f workload.File) bool { return f.Variable == variable }) {
			plain, secrets := maps.Clone(spec.Env), maps.Clone(settings.secrets)
			delete(plain, variable)
			delete(secrets, variable)
			spec.Env, settings.secrets = plain, secrets
		}
		return nil
	})
}

// freeVariable is name, or name with a number when it is taken.
func freeVariable(name string, taken ...map[string]string) string {
	try := name
	for i := 2; slices.ContainsFunc(taken, func(m map[string]string) bool { _, ok := m[try]; return ok }); i++ {
		try = name + "_" + strconv.Itoa(i)
	}
	return try
}

// keepsFiles refuses a change that takes away the variable a file's content
// is in. One that is missing already, as a secret is in a copied
// environment, does not get in the way of other changes.
func keepsFiles(cur Service, spec workload.Spec, settings serviceSettings) error {
	has := func(k string, env, secrets map[string]string, scopes map[string]BuildScope) bool {
		_, plain := env[k]
		_, secret := secrets[k]
		return (plain || secret) && scopes[k] != ScopeBuildOnly
	}
	scopes := settings.buildVars
	if scopes == nil {
		scopes = cur.BuildVars
	}
	for _, f := range spec.Files {
		if has(f.Variable, cur.Spec.Env, cur.Secrets, cur.BuildVars) && !has(f.Variable, spec.Env, settings.secrets, scopes) {
			return fmt.Errorf("%s holds the content of the file %s; remove the file instead", f.Variable, f.Path)
		}
	}
	return nil
}

func filePaths(files []workload.File) []string {
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = f.Path
	}
	return out
}
