package state

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// InboxRead is what a member has read of their inbox; see
// docs/adr/0068-inbox.md.
type InboxRead struct {
	// To is the time everything before was read.
	To time.Time
	// Items are the ones read by themselves.
	Items map[string]bool
}

// InboxRead implements Store.
func (s *PostgresStore) InboxRead(ctx context.Context, userID string) (InboxRead, error) {
	r := InboxRead{Items: map[string]bool{}}
	err := s.pool.QueryRow(ctx, "SELECT inbox_read_to FROM users WHERE id = $1", userID).Scan(&r.To)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, kindError(ErrNotFound, fmt.Errorf("no such member"))
	}
	if err != nil {
		return r, err
	}
	rows, err := s.pool.Query(ctx, "SELECT item FROM inbox_read WHERE user_id = $1", userID)
	if err != nil {
		return r, err
	}
	items, err := pgx.CollectRows(rows, pgx.RowTo[string])
	for _, id := range items {
		r.Items[id] = true
	}
	return r, err
}

// MarkInboxRead implements Store.
func (s *PostgresStore) MarkInboxRead(ctx context.Context, userID string, items []string, to, now time.Time) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if !to.IsZero() {
			if _, err := tx.Exec(ctx, "UPDATE users SET inbox_read_to = greatest(inbox_read_to, $2) WHERE id = $1", userID, to); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `INSERT INTO inbox_read (user_id, item, read_at) SELECT $1, unnest($2::text[]), $3
			ON CONFLICT (user_id, item) DO NOTHING`, userID, items, now)
		return err
	})
}
