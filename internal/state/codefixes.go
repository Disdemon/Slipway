package state

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Fixes of an app's code: see docs/adr/0118-code-fixes.md.

// CodeChange is what a fix changes, as people read it before they approve.
type CodeChange struct {
	Repository string `json:"repository"`
	// Branch is the branch the pull request asks to change, and Commit the
	// commit of it the AI read.
	Branch string        `json:"branch"`
	Commit string        `json:"commit"`
	Title  string        `json:"title"`
	Body   string        `json:"body"`
	Files  []ChangedFile `json:"files"`
	// Read are the files the AI saw, or saw lines of.
	Read []string `json:"read,omitempty"`
}

// ChangedFile is one file of a CodeChange.
type ChangedFile struct {
	Path    string `json:"path"`
	Created bool   `json:"created,omitempty"`
	Added   int    `json:"added"`
	Removed int    `json:"removed"`
	// Diff is the change as a unified diff.
	Diff string `json:"diff"`
}

// PlanFile is a changed file, whole, as the pull request will have it.
type PlanFile struct {
	Path, Content       string
	Created, Executable bool
}

// FinishWriting implements Store: a fix the AI was writing becomes a plan
// that waits for approval, or one with nothing to approve. It fails with
// ErrConflict if someone stopped it.
func (s *PostgresStore) FinishWriting(ctx context.Context, p Plan, files []PlanFile, now time.Time) (Plan, error) {
	steps, err := json.Marshal(p.Steps)
	if err != nil {
		return p, err
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx,
			`UPDATE ai_plans SET status = $2, summary = $3, steps = $4, message = $5,
			   finished_at = CASE WHEN $2 = 'proposed' THEN NULL ELSE $6::timestamptz END
			 WHERE id = $1 AND status = 'writing'`, p.ID, p.Status, clip(p.Summary, 1000), steps, clip(p.Message, 2000), now)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return kindError(ErrConflict, fmt.Errorf("plan #%d is no longer being written", p.ID))
		}
		for _, f := range files {
			if _, err := tx.Exec(ctx, `INSERT INTO ai_plan_files (plan_id, path, content, created, executable) VALUES ($1, $2, $3, $4, $5)`,
				p.ID, f.Path, f.Content, f.Created, f.Executable); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return p, err
	}
	return s.GetPlan(ctx, p.ID)
}

// PlanFiles implements Store.
func (s *PostgresStore) PlanFiles(ctx context.Context, id int64) ([]PlanFile, error) {
	rows, err := s.pool.Query(ctx, `SELECT path, content, created, executable FROM ai_plan_files WHERE plan_id = $1 ORDER BY path`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (PlanFile, error) {
		var f PlanFile
		err := row.Scan(&f.Path, &f.Content, &f.Created, &f.Executable)
		return f, err
	})
}
