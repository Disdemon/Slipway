package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Stack is a Compose file or a dokforge.toml deployed into an environment:
// each of its services is a DokForge service the stack made. See
// docs/adr/0019-compose.md and docs/adr/0020-dokforge-toml.md.
type Stack struct {
	ID          string `json:"id"`
	Project     string `json:"project"`
	Environment string `json:"environment"`
	Name        string `json:"name"`
	// Kind is the file's format: StackCompose or StackDokForge.
	Kind string    `json:"kind"`
	Git  *StackGit `json:"git,omitempty"`
	// Uploads name, for a dokforge.toml applied with dok up, the source
	// uploaded for each service it builds from a folder.
	Uploads map[string]string `json:"uploads,omitempty"`
	// Content is the file as last applied; Commit is where it came from.
	Content string `json:"content"`
	Commit  string `json:"commit,omitempty"`
	// Variables are those a Compose file takes as ${NAME}, before its own .env
	// file; VariableNames are their names. The values are not shown.
	Variables     map[string]string `json:"-"`
	VariableNames []string          `json:"variable_names,omitempty"`
	// Template is what the file was made from, for an app deployed from a
	// template whose file nobody replaced since.
	Template *StackTemplate `json:"template,omitempty"`
	// Services are the DokForge services the file makes.
	Services []string `json:"services"`
	// Warnings name what the file has that DokForge left out; Error is why
	// the last apply failed, if it did.
	Warnings  []string  `json:"warnings"`
	Error     string    `json:"error,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	AppliedAt time.Time `json:"applied_at"`
}

// StackGit is where a stack's file is: a path in a repository's branch.
type StackGit struct {
	Repository string `json:"repository"`
	Branch     string `json:"branch,omitempty"`
	// Path is the file in the repository; empty means, at the root, the
	// first of ComposeFileNames, or dokforge.toml for a dokforge.toml.
	Path string `json:"path,omitempty"`
}

// Stack kinds.
const (
	StackCompose  = "compose"
	StackDokForge = "dokforge"
)

// StackKindOf is the kind of a stack's file, by its name: a .toml file is
// a dokforge.toml.
func StackKindOf(file string) string {
	if strings.HasSuffix(strings.ToLower(file), ".toml") {
		return StackDokForge
	}
	return StackCompose
}

// ComposeFileNames are the names Compose looks for, in its order.
var ComposeFileNames = []string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"}

// Normalized checks where a stack's file is and fills in the defaults.
func (g StackGit) Normalized() (StackGit, error) {
	src, err := GitSource{Repository: g.Repository, Branch: g.Branch}.Normalized()
	if err != nil {
		return g, err
	}
	g.Repository, g.Branch = src.Repository, src.Branch
	if g.Path != "" {
		p, err := repoPath(g.Path, "path")
		if err != nil {
			return g, err
		}
		if p == "" || strings.HasSuffix(g.Path, "/") {
			return g, errors.New("path must be a file, such as deploy/compose.yaml")
		}
		g.Path = p
	}
	return g, nil
}

// Dir is the directory the file is in; "" is the root.
func (g StackGit) Dir() string {
	if d := path.Dir(g.Path); d != "." {
		return d
	}
	return ""
}

// ValidStackName reports whether name can name a stack: as a service.
func ValidStackName(name string) bool { return ValidServiceName(name) }

const labelStackVariables = "stacks.variables"

const stackSelect = `SELECT st.id, p.name, e.name, st.name, st.kind, st.git, st.uploads, st.content, st.commit, st.services,
	st.warnings, st.error, st.created_at, st.applied_at, st.template, st.variables, p.id
	FROM stacks st JOIN environments e ON e.id = st.environment_id JOIN projects p ON p.id = e.project_id`

func (s *PostgresStore) scanStack(row pgx.Row) (Stack, error) {
	var st Stack
	var git, uploads, services, warnings, template, variables []byte
	var projectID string
	if err := row.Scan(&st.ID, &st.Project, &st.Environment, &st.Name, &st.Kind, &git, &uploads, &st.Content, &st.Commit, &services,
		&warnings, &st.Error, &st.CreatedAt, &st.AppliedAt, &template, &variables, &projectID); err != nil {
		return st, err
	}
	if err := json.Unmarshal(uploads, &st.Uploads); err != nil {
		return st, fmt.Errorf("stack %s uploads: %w", st.ID, err)
	}
	if len(st.Uploads) == 0 {
		st.Uploads = nil
	}
	if git != nil {
		st.Git = &StackGit{}
		if err := json.Unmarshal(git, st.Git); err != nil {
			return st, fmt.Errorf("stack %s source: %w", st.ID, err)
		}
	}
	if template != nil {
		st.Template = &StackTemplate{}
		if err := json.Unmarshal(template, st.Template); err != nil {
			return st, fmt.Errorf("stack %s template: %w", st.ID, err)
		}
	}
	if variables != nil {
		if err := s.keys.openJSON(projectScope(projectID), labelStackVariables, variables, &st.Variables); err != nil {
			return st, fmt.Errorf("stack %s variables: %w", st.ID, err)
		}
		st.VariableNames = sortedKeys(st.Variables)
	}
	if err := json.Unmarshal(services, &st.Services); err != nil {
		return st, fmt.Errorf("stack %s services: %w", st.ID, err)
	}
	if err := json.Unmarshal(warnings, &st.Warnings); err != nil {
		return st, fmt.Errorf("stack %s warnings: %w", st.ID, err)
	}
	return st, nil
}

func (s *PostgresStore) listStacks(ctx context.Context, q querier, where string, args ...any) ([]Stack, error) {
	rows, err := q.Query(ctx, stackSelect+" WHERE "+where+" ORDER BY p.name, e.name <> 'production', e.name, st.name", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Stack{}
	for rows.Next() {
		st, err := s.scanStack(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// GetStack implements Store.
func (s *PostgresStore) GetStack(ctx context.Context, project, env, name string) (Stack, error) {
	st, err := s.scanStack(s.pool.QueryRow(ctx, stackSelect+" WHERE p.name = $1 AND e.name = $2 AND st.name = $3",
		project, environmentName(env), name))
	if errors.Is(err, pgx.ErrNoRows) {
		return st, kindError(ErrNotFound, fmt.Errorf("stack %s does not exist", serviceLabel(project, env, name)))
	}
	return st, err
}

// ListStacks implements Store.
func (s *PostgresStore) ListStacks(ctx context.Context, project, env string) ([]Stack, error) {
	if env == "" {
		if _, err := projectIDOf(ctx, s.pool, project); err != nil {
			return nil, err
		}
		return s.listStacks(ctx, s.pool, "p.name = $1", project)
	}
	e, err := lookupEnvironment(ctx, s.pool, project, env)
	if err != nil {
		return nil, err
	}
	return s.listStacks(ctx, s.pool, "st.environment_id = $1", e.id)
}

// StacksForPush implements Store.
func (s *PostgresStore) StacksForPush(ctx context.Context, project, repository, branch string) ([]Stack, error) {
	return s.listStacks(ctx, s.pool,
		`($1 = '' OR p.name = $1) AND st.git IS NOT NULL AND lower(st.git->>'repository') = lower($2)
		 AND st.git->>'branch' = $3
		 AND NOT EXISTS (SELECT 1 FROM previews pv WHERE pv.environment_id = st.environment_id)`,
		project, repository, branch)
}

// PutStack implements Store.
func (s *PostgresStore) PutStack(ctx context.Context, st Stack, now time.Time) (Stack, error) {
	if !ValidStackName(st.Name) {
		return st, kindError(ErrInvalid, fmt.Errorf("stack name %q must be lowercase letters, digits and dashes, at most 32 characters", st.Name))
	}
	e, err := lookupEnvironment(ctx, s.pool, st.Project, st.Environment)
	if err != nil {
		return st, err
	}
	if e.preview {
		return st, kindError(ErrInvalid, errors.New("a preview environment copies its stacks' services; deploy the file to the environment it copies"))
	}
	var git []byte
	if st.Git != nil {
		if git, err = json.Marshal(st.Git); err != nil {
			return st, err
		}
	}
	var template []byte
	if st.Template != nil {
		if template, err = json.Marshal(st.Template); err != nil {
			return st, err
		}
	}
	if st.Kind == "" {
		st.Kind = StackCompose
	}
	if st.Kind != StackCompose && st.Kind != StackDokForge {
		return st, kindError(ErrInvalid, fmt.Errorf("stack kind %q is not %s or %s", st.Kind, StackCompose, StackDokForge))
	}
	if st.Uploads == nil {
		st.Uploads = map[string]string{}
	}
	var variables []byte
	st.VariableNames = nil
	if len(st.Variables) > 0 {
		projectID, err := projectIDOf(ctx, s.pool, st.Project)
		if err != nil {
			return st, err
		}
		if variables, err = s.keys.sealJSON(projectScope(projectID), labelStackVariables, st.Variables); err != nil {
			return st, err
		}
		st.VariableNames = sortedKeys(st.Variables)
	}
	uploads, _ := json.Marshal(st.Uploads)
	if len(st.Uploads) == 0 {
		st.Uploads = nil
	}
	if st.Services == nil {
		st.Services = []string{}
	}
	if st.Warnings == nil {
		st.Warnings = []string{}
	}
	services, _ := json.Marshal(st.Services)
	warnings, _ := json.Marshal(st.Warnings)
	err = s.pool.QueryRow(ctx,
		`INSERT INTO stacks (id, environment_id, name, git, content, commit, services, warnings, error, created_at, applied_at,
		   kind, uploads, template, variables)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $10, $11, $12, $13, $14)
		 ON CONFLICT (environment_id, name) DO UPDATE SET git = $4, content = $5, commit = $6, services = $7,
		   warnings = $8, error = $9, applied_at = $10, kind = $11, uploads = $12, template = $13, variables = $14
		 RETURNING id, created_at, applied_at`,
		newID("stk"), e.id, st.Name, git, st.Content, st.Commit, services, warnings, st.Error, now, st.Kind, uploads, template, variables).
		Scan(&st.ID, &st.CreatedAt, &st.AppliedAt)
	st.Environment = environmentName(st.Environment)
	return st, err
}

// UploadsInUse implements Store.
func (s *PostgresStore) UploadsInUse(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT u.value FROM stacks st, jsonb_each_text(st.uploads) u
		UNION
		SELECT b.commit FROM builds b JOIN services s ON s.id = b.service_id
		WHERE s.git->>'repository' = $1
		  AND (b.status IN ('queued', 'running')
		       OR b.number = (SELECT max(number) FROM builds WHERE service_id = s.id))
		UNION
		-- What running images were built from, which a change to build
		-- variables builds again. A copy may run another service's.
		SELECT b.commit FROM builds b JOIN services s ON s.spec->>'image' = b.image
		WHERE b.source->>'repository' = $1`, UploadRepository)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// DeleteStack implements Store.
func (s *PostgresStore) DeleteStack(ctx context.Context, project, env, name string) error {
	st, err := s.GetStack(ctx, project, env, name)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, "DELETE FROM stacks WHERE id = $1", st.ID)
	return err
}
