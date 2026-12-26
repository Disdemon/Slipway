package state

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// HomePanel is one panel of the dashboard's Home, on a grid of 12 columns;
// see docs/adr/0097-home-panels.md. Which of its names count depends on Kind.
type HomePanel struct {
	Kind        string `json:"kind"`
	Project     string `json:"project,omitempty"`
	Environment string `json:"environment,omitempty"`
	Service     string `json:"service,omitempty"`
	Node        string `json:"node,omitempty"`
	Chart       string `json:"chart,omitempty"`
	Range       string `json:"range,omitempty"`
	// Search is of a panel with a search of the logs: the query of the
	// address that opens it.
	Search string `json:"search,omitempty"`
	X      int    `json:"x"`
	Y      int    `json:"y"`
	W      int    `json:"w"`
	// Tall is a height someone chose; without it a panel is as tall as what is
	// in it.
	Tall int `json:"tall,omitempty"`
}

// HomePanels implements Store.
func (s *PostgresStore) HomePanels(ctx context.Context) ([]HomePanel, error) {
	var raw []byte
	err := s.pool.QueryRow(ctx, "SELECT panels FROM home_panels").Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var p []HomePanel
	return p, json.Unmarshal(raw, &p)
}

// SetHomePanels implements Store.
func (s *PostgresStore) SetHomePanels(ctx context.Context, p []HomePanel, now time.Time) error {
	if len(p) == 0 {
		_, err := s.pool.Exec(ctx, "DELETE FROM home_panels")
		return err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, "INSERT INTO home_panels (panels, updated_at) VALUES ($1, $2) ON CONFLICT (singleton) DO UPDATE SET panels = $1, updated_at = $2", raw, now)
	return err
}
