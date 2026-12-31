package state

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Sharing a server with another platform. See
// docs/adr/0120-beside-another-platform.md.

// Origin is what a service was at the other platform on its server.
type Origin struct {
	NodeID   string
	Platform string
	// Name is the platform's own for it, and Part the service of its Compose
	// file, if it is one.
	Name, Part string
}

// SwitchDomain implements Store.
func (s *PostgresStore) SwitchDomain(ctx context.Context, nodeID, host string, here bool) (Change, error) {
	if err := ValidateDomain(host); err != nil {
		return Change{}, kindError(ErrInvalid, err)
	}
	sql := "UPDATE nodes SET switched = array_remove(switched, $2), generation = generation + 1 WHERE id = $1"
	if here {
		sql = "UPDATE nodes SET switched = array_append(array_remove(switched, $2), $2), generation = generation + 1 WHERE id = $1"
	}
	tag, err := s.pool.Exec(ctx, sql, nodeID, host)
	if err != nil {
		return Change{}, err
	}
	if tag.RowsAffected() == 0 {
		return Change{}, kindError(ErrNotFound, fmt.Errorf("server %s does not exist", nodeID))
	}
	return Change{Nodes: []string{nodeID}}, nil
}

// SetOrigin implements Store.
func (s *PostgresStore) SetOrigin(ctx context.Context, serviceID string, o Origin, now time.Time) error {
	_, err := s.pool.Exec(ctx,
		`INSERT INTO service_origins (service_id, node_id, platform, name, part, created_at) VALUES ($1, $2, $3, $4, $5, $6)
		 ON CONFLICT (service_id) DO UPDATE SET node_id = $2, platform = $3, name = $4, part = $5`,
		serviceID, o.NodeID, o.Platform, o.Name, o.Part, now)
	return err
}

// OriginOf implements Store.
func (s *PostgresStore) OriginOf(ctx context.Context, serviceID string) (Origin, error) {
	var o Origin
	err := s.pool.QueryRow(ctx, "SELECT node_id, platform, name, part FROM service_origins WHERE service_id = $1", serviceID).
		Scan(&o.NodeID, &o.Platform, &o.Name, &o.Part)
	if errors.Is(err, pgx.ErrNoRows) {
		return Origin{}, ErrNotFound
	}
	return o, err
}
