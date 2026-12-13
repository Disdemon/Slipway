package state

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// Settings of which pushes build a service, and the record of those that did
// not. See docs/adr/0050-watch-paths.md.

// keptSkips bounds the skipped pushes kept for a service.
const keptSkips = 200

// SkippedPush is a push that did not build a service.
type SkippedPush struct {
	Commit string
	Branch string
	// Title is the first line of the commit's message.
	Title string
	// Reason says why, such as "no watched files changed".
	Reason string
}

// RecordSkip implements Store. A commit delivered twice is recorded once.
func (s *PostgresStore) RecordSkip(ctx context.Context, serviceID string, p SkippedPush, now time.Time) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx,
			`INSERT INTO skipped_pushes (service_id, commit, branch, title, reason, skipped_at)
			 VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT (service_id, commit) DO NOTHING`,
			serviceID, p.Commit, p.Branch, clip(p.Title, 200), clip(p.Reason, 200), now); err != nil {
			return err
		}
		_, err := tx.Exec(ctx,
			`DELETE FROM skipped_pushes WHERE service_id = $1 AND commit IN
			 (SELECT commit FROM skipped_pushes WHERE service_id = $1 ORDER BY skipped_at DESC OFFSET $2)`,
			serviceID, keptSkips)
		return err
	})
}

// SetWatch implements Store: it changes the paths a service built from git
// watches. Nothing is built or deployed by it.
func (s *PostgresStore) SetWatch(ctx context.Context, project, env, name string, watch []string, now time.Time) (Service, error) {
	var svc Service
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		old, err := s.getService(ctx, tx, project, env, name, true)
		if err != nil {
			return err
		}
		if old.Git == nil || old.Git.Uploaded() {
			return kindError(ErrInvalid, fmt.Errorf("%s is not built from a git repository, so no push builds it", old.Label()))
		}
		g := *old.Git
		g.Watch = watch
		if g, err = g.Normalized(); err != nil {
			return kindError(ErrInvalid, err)
		}
		svc = old
		if slices.Equal(old.Git.Watch, g.Watch) {
			return nil
		}
		svc.Git, svc.UpdatedAt = &g, now
		source, err := json.Marshal(g)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE services SET git = $2, updated_at = $3 WHERE id = $1", svc.ID, source, now); err != nil {
			return err
		}
		return recordConfigChange(ctx, tx, svc.ID, describeChange(old, true, svc), now)
	})
	return svc, err
}

func (s *PostgresStore) timelineSkips(ctx context.Context, f TimelineFilter) ([]TimelineEvent, error) {
	q := serviceScope(f)
	sql := q.sql(`SELECT x.skipped_at, p.name, e.name, s.name, coalesce(s.node_id, ''), x.commit, x.title, x.reason
		FROM skipped_pushes x`+serviceJoin, "x.skipped_at", f)
	rows, err := s.pool.Query(ctx, sql, q.args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TimelineEvent, error) {
		ev := TimelineEvent{Kind: EventSkip, Status: "skipped"}
		var commit, title, reason string
		if err := row.Scan(&ev.At, &ev.Project, &ev.Environment, &ev.Service, &ev.NodeID, &commit, &title, &reason); err != nil {
			return ev, err
		}
		ev.Title = "Push " + clip(commit, 7) + " not built"
		ev.Message = reason
		if title != "" {
			ev.Message += ": " + title
		}
		return ev, nil
	})
}
