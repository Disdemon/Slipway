package state

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// KeepDeploys is how many of each service's last deploys that succeeded keep
// their images on the service's node, so a rollback to one starts at once.
// See docs/adr/0025-image-cleanup.md.
const KeepDeploys = 3

// RecentDeployImages implements Store.
func (s *PostgresStore) RecentDeployImages(ctx context.Context, serviceIDs []string) ([]string, error) {
	if len(serviceIDs) == 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT DISTINCT image FROM (
		     SELECT spec->>'image' || CASE WHEN coalesce(spec->>'digest', '') = '' OR spec->>'image' LIKE '%@%' THEN '' ELSE '@' || (spec->>'digest') END AS image,
		            row_number() OVER (PARTITION BY service_id ORDER BY number DESC) AS newest,
		            row_number() OVER (PARTITION BY service_id, status = 'succeeded' ORDER BY number DESC) AS rank,
		            status
		     FROM deploys WHERE service_id = ANY($1)
		 ) d
		 WHERE coalesce(image, '') <> '' AND (newest = 1 OR (status = 'succeeded' AND rank <= $2))
		 ORDER BY 1`, serviceIDs, KeepDeploys)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// DeployedImages implements Store.
func (s *PostgresStore) DeployedImages(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT image FROM deployed_images ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
