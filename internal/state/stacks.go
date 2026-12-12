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

// Stack is a Compose file deployed into an environment: each of its
// services is a Slipway service the stack made. See docs/adr/0019-compose.md.
type Stack struct {
	ID          string    `json:"id"`
	Project     string    `json:"project"`
	Environment string    `json:"environment"`
	Name        string    `json:"name"`
	Git         *StackGit `json:"git,omitempty"`
	// Content is the file as last applied; Commit is where it came from.
	Content string `json:"content"`
	Commit  string `json:"commit,omitempty"`
	// Services are the Slipway services the file makes.
	Services []string `json:"services"`
	// Warnings name what the file has that Slipway left out; Error is why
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
	// Path is the file in the repository; empty means the first of
	// ComposeFileNames at the root.
	Path string `json:"path,omitempty"`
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

const stackSelect = `SELECT st.id, p.name, e.name, st.name, st.git, st.content, st.commit, st.services,
	st.warnings, st.error, st.created_at, st.applied_at
	FROM stacks st JOIN environments e ON e.id = st.environment_id JOIN projects p ON p.id = e.project_id`

func scanStack(row pgx.Row) (Stack, error) {
	var st Stack
	var git, services, warnings []byte
	if err := row.Scan(&st.ID, &st.Project, &st.Environment, &st.Name, &git, &st.Content, &st.Commit, &services,
		&warnings, &st.Error, &st.CreatedAt, &st.AppliedAt); err != nil {
		return st, err
	}
	if git != nil {
		st.Git = &StackGit{}
		if err := json.Unmarshal(git, st.Git); err != nil {
			return st, fmt.Errorf("stack %s source: %w", st.ID, err)
		}
	}
	if err := json.Unmarshal(services, &st.Services); err != nil {
		return st, fmt.Errorf("stack %s services: %w", st.ID, err)
	}
	if err := json.Unmarshal(warnings, &st.Warnings); err != nil {
		return st, fmt.Errorf("stack %s warnings: %w", st.ID, err)
	}
	return st, nil
}

func listStacks(ctx context.Context, q querier, where string, args ...any) ([]Stack, error) {
	rows, err := q.Query(ctx, stackSelect+" WHERE "+where+" ORDER BY p.name, e.name <> 'production', e.name, st.name", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Stack{}
	for rows.Next() {
		st, err := scanStack(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// GetStack implements Store.
func (s *PostgresStore) GetStack(ctx context.Context, project, env, name string) (Stack, error) {
	st, err := scanStack(s.pool.QueryRow(ctx, stackSelect+" WHERE p.name = $1 AND e.name = $2 AND st.name = $3",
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
		return listStacks(ctx, s.pool, "p.name = $1", project)
	}
	e, err := lookupEnvironment(ctx, s.pool, project, env)
	if err != nil {
		return nil, err
	}
	return listStacks(ctx, s.pool, "st.environment_id = $1", e.id)
}

// StacksForPush implements Store.
func (s *PostgresStore) StacksForPush(ctx context.Context, project, repository, branch string) ([]Stack, error) {
	return listStacks(ctx, s.pool,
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
	if st.Services == nil {
		st.Services = []string{}
	}
	if st.Warnings == nil {
		st.Warnings = []string{}
	}
	services, _ := json.Marshal(st.Services)
	warnings, _ := json.Marshal(st.Warnings)
	err = s.pool.QueryRow(ctx,
		`INSERT INTO stacks (id, environment_id, name, git, content, commit, services, warnings, error, created_at, applied_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $10)
		 ON CONFLICT (environment_id, name) DO UPDATE SET git = $4, content = $5, commit = $6, services = $7,
		   warnings = $8, error = $9, applied_at = $10
		 RETURNING id, created_at, applied_at`,
		newID("stk"), e.id, st.Name, git, st.Content, st.Commit, services, warnings, st.Error, now).
		Scan(&st.ID, &st.CreatedAt, &st.AppliedAt)
	st.Environment = environmentName(st.Environment)
	return st, err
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
