package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Templates people save from their projects: see
// docs/adr/0084-own-templates.md.

// OwnTemplates is what they go by where a catalogue is named, so no catalogue
// can have that name.
const OwnTemplates = "own"

// MaxOwnTemplates bounds how many there are.
const MaxOwnTemplates = 200

// OwnTemplate is one, as it is kept.
type OwnTemplate struct {
	Name string
	// Files are its template.toml and dokforge.toml.
	Files map[string]string
	// Choices are what was chosen for variables and secrets, as service.KEY.
	Choices map[string]string
	// Project and Environment are what it was saved from.
	Project     string
	Environment string
	SavedBy     string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

const ownTemplateCols = `name, files, choices, project, environment, saved_by, created_at, updated_at`

func scanOwnTemplate(row pgx.Row) (OwnTemplate, error) {
	var t OwnTemplate
	var files, choices []byte
	if err := row.Scan(&t.Name, &files, &choices, &t.Project, &t.Environment, &t.SavedBy, &t.CreatedAt, &t.UpdatedAt); err != nil {
		return t, err
	}
	if err := json.Unmarshal(files, &t.Files); err != nil {
		return t, err
	}
	return t, json.Unmarshal(choices, &t.Choices)
}

// OwnTemplates implements Store.
func (s *PostgresStore) OwnTemplates(ctx context.Context) ([]OwnTemplate, error) {
	rows, err := s.pool.Query(ctx, "SELECT "+ownTemplateCols+" FROM own_templates ORDER BY name")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (OwnTemplate, error) { return scanOwnTemplate(row) })
}

// OwnTemplate implements Store.
func (s *PostgresStore) OwnTemplate(ctx context.Context, name string) (OwnTemplate, error) {
	t, err := scanOwnTemplate(s.pool.QueryRow(ctx, "SELECT "+ownTemplateCols+" FROM own_templates WHERE name = $1", name))
	if errors.Is(err, pgx.ErrNoRows) {
		return t, kindError(ErrNotFound, fmt.Errorf("no template %q", name))
	}
	return t, err
}

// SaveOwnTemplate implements Store.
func (s *PostgresStore) SaveOwnTemplate(ctx context.Context, t OwnTemplate, now time.Time) (OwnTemplate, error) {
	if !ValidStackName(t.Name) {
		return t, kindError(ErrInvalid, errors.New("a template's name is lowercase letters, digits and dashes, starts with a letter and has at most 32 characters"))
	}
	files, err := json.Marshal(t.Files)
	if err != nil {
		return t, err
	}
	if t.Choices == nil {
		t.Choices = map[string]string{}
	}
	choices, err := json.Marshal(t.Choices)
	if err != nil {
		return t, err
	}
	var n int
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM own_templates WHERE name <> $1", t.Name).Scan(&n); err != nil {
		return t, err
	}
	if n >= MaxOwnTemplates {
		return t, kindError(ErrInvalid, fmt.Errorf("there are %d templates of your own already: remove one first", n))
	}
	// Apps deployed from a template are offered what replaces it, so only
	// whoever may change what it was saved from can replace it.
	tag, err := s.pool.Exec(ctx,
		`INSERT INTO own_templates (name, files, choices, project, environment, saved_by, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $7)
		 ON CONFLICT (name) DO UPDATE SET files = excluded.files, choices = excluded.choices, saved_by = excluded.saved_by, updated_at = excluded.updated_at
		 WHERE own_templates.project = excluded.project AND own_templates.environment = excluded.environment`,
		t.Name, files, choices, t.Project, t.Environment, t.SavedBy, now)
	if err != nil {
		return t, err
	}
	if tag.RowsAffected() == 0 {
		return t, kindError(ErrConflict, fmt.Errorf("there is already a template %s, saved from another project or environment: give this one another name", t.Name))
	}
	return s.OwnTemplate(ctx, t.Name)
}

// DeleteOwnTemplate implements Store. Apps deployed from it stay as they are.
func (s *PostgresStore) DeleteOwnTemplate(ctx context.Context, name string) error {
	tag, err := s.pool.Exec(ctx, "DELETE FROM own_templates WHERE name = $1", name)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return kindError(ErrNotFound, fmt.Errorf("no template %q", name))
	}
	return nil
}
