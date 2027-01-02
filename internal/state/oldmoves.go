package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Apps that move over from the other platform on their server with one press.
// See docs/adr/0137-moving-an-app-over.md.

// How an OldMove is doing.
const (
	OldMoveRunning = "running"
	// OldMoveUndoing is that the old apps start again.
	OldMoveUndoing = "undoing"
	// OldMoveDone is that the apps are here, and the old ones stopped.
	OldMoveDone = "done"
	// OldMoveFailed and OldMoveUndone are that everything is as it was before:
	// because something went wrong, or because somebody wanted it.
	OldMoveFailed = "failed"
	OldMoveUndone = "undone"
)

// OldMove is a move of apps that belong together.
type OldMove struct {
	ID          string `json:"id"`
	NodeID      string `json:"-"`
	Project     string `json:"-"`
	Environment string `json:"-"`
	// Status is running, undoing, done, failed or undone.
	Status string `json:"status"`
	// Step is what it does now, or did when it failed: check, try, stop, copy,
	// start, switch or end.
	Step string `json:"step,omitempty"`
	// Services are those that move, by name.
	Services []string `json:"services"`
	// Apps are the old ones it stops.
	Apps []OldMoveApp `json:"-"`
	// Hosts are the domains it switches, and Jobs the cron jobs it turned on,
	// each as service/name.
	Hosts []string `json:"hosts"`
	Jobs  []string `json:"jobs,omitempty"`
	// Notes say what did not come along, and Message why it failed.
	Notes     []string  `json:"notes,omitempty"`
	Message   string    `json:"message,omitempty"`
	StartedAt time.Time `json:"started_at"`
	// StoppedAt is since when the old apps are stopped.
	StoppedAt  *time.Time `json:"stopped_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// OldMoveApp is an old app, and the service here it became.
type OldMoveApp struct {
	Service string `json:"service"`
	Name    string `json:"name"`
	Part    string `json:"part,omitempty"`
}

// AddOldMove implements Store.
func (s *PostgresStore) AddOldMove(ctx context.Context, m OldMove) (OldMove, error) {
	e, err := lookupEnvironment(ctx, s.pool, m.Project, m.Environment)
	if err != nil {
		return OldMove{}, err
	}
	apps, err := json.Marshal(m.Apps)
	if err != nil {
		return OldMove{}, err
	}
	m.ID = newID("omv")
	_, err = s.pool.Exec(ctx,
		`INSERT INTO old_moves (id, node_id, environment_id, status, step, services, apps, hosts, started_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		m.ID, m.NodeID, e.id, m.Status, m.Step, list(m.Services), apps, list(m.Hosts), m.StartedAt)
	if isUniqueViolation(err) {
		return OldMove{}, kindError(ErrConflict, errors.New("another app is moving over on this server right now"))
	}
	return m, err
}

// SaveOldMove implements Store.
func (s *PostgresStore) SaveOldMove(ctx context.Context, m OldMove) error {
	tag, err := s.pool.Exec(ctx,
		`UPDATE old_moves SET status = $2, step = $3, hosts = $4, jobs = $5, notes = $6, message = $7, stopped_at = $8, finished_at = $9 WHERE id = $1`,
		m.ID, m.Status, m.Step, list(m.Hosts), list(m.Jobs), list(m.Notes), m.Message, m.StoppedAt, m.FinishedAt)
	switch {
	case isUniqueViolation(err):
		return kindError(ErrConflict, errors.New("another app is moving over on this server right now"))
	case err == nil && tag.RowsAffected() == 0:
		return kindError(ErrNotFound, fmt.Errorf("the move %s is gone", m.ID))
	}
	return err
}

// list is never NULL.
func list(l []string) []string { return append([]string{}, l...) }

// OldMoves implements Store.
func (s *PostgresStore) OldMoves(ctx context.Context, nodeID string) ([]OldMove, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT m.id, m.node_id, p.name, e.name, m.status, m.step, m.services, m.apps, m.hosts, m.jobs, m.notes, m.message, m.started_at, m.stopped_at, m.finished_at
		 FROM old_moves m JOIN environments e ON e.id = m.environment_id JOIN projects p ON p.id = e.project_id
		 WHERE m.node_id = $1 OR $1 = '' AND m.finished_at IS NULL ORDER BY m.started_at DESC, m.id`, nodeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OldMove
	for rows.Next() {
		var m OldMove
		var apps []byte
		if err := rows.Scan(&m.ID, &m.NodeID, &m.Project, &m.Environment, &m.Status, &m.Step, &m.Services, &apps, &m.Hosts, &m.Jobs, &m.Notes,
			&m.Message, &m.StartedAt, &m.StoppedAt, &m.FinishedAt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(apps, &m.Apps); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
