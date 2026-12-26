package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// MaxPrefs is the most a member's preferences may take, in bytes.
const MaxPrefs = 64 << 10

// Prefs is how a member likes the dashboard; see docs/adr/0095-themes.md.
// What the names mean is the dashboard's business.
type Prefs map[string]json.RawMessage

// Prefs implements Store.
func (s *PostgresStore) Prefs(ctx context.Context, userID string) (Prefs, error) {
	return readPrefs(ctx, s.pool, userID, "")
}

func readPrefs(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, userID, lock string) (Prefs, error) {
	var raw []byte
	err := q.QueryRow(ctx, "SELECT prefs FROM users WHERE id = $1"+lock, userID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, kindError(ErrNotFound, fmt.Errorf("no such member"))
	}
	if err != nil {
		return nil, err
	}
	p := Prefs{}
	return p, json.Unmarshal(raw, &p)
}

// ChangePrefs implements Store.
func (s *PostgresStore) ChangePrefs(ctx context.Context, userID string, change Prefs) (Prefs, error) {
	var p Prefs
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		if p, err = readPrefs(ctx, tx, userID, " FOR UPDATE"); err != nil {
			return err
		}
		for name, v := range change {
			if len(v) == 0 || string(v) == "null" {
				delete(p, name)
			} else {
				p[name] = v
			}
		}
		raw, err := json.Marshal(p)
		if err != nil {
			return kindError(ErrInvalid, err)
		}
		if len(raw) > MaxPrefs {
			return kindError(ErrInvalid, fmt.Errorf("preferences take at most %d KiB", MaxPrefs>>10))
		}
		_, err = tx.Exec(ctx, "UPDATE users SET prefs = $2 WHERE id = $1", userID, raw)
		return err
	})
	return p, err
}
