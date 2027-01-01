package state

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// KeepDeploys is how many of each service's last deploys that succeeded keep
// their images on the service's node, so a rollback to one starts at once.
// See docs/adr/0025-image-cleanup.md.
const KeepDeploys = 3

// MaxKnownImages bounds the images a server is told it may delete, and
// ForgetImages is how long after no service uses an image any more it is
// forgotten: a server has deleted it by then, as it looks daily.
const (
	MaxKnownImages = 5000
	ForgetImages   = 90 * 24 * time.Hour
)

// recentImages selects the images of the newest deploy of each service that
// matches, and of its last ones that succeeded.
func recentImages(services, keep string) string {
	return `SELECT DISTINCT image FROM (
		     SELECT spec->>'image' || CASE WHEN coalesce(spec->>'digest', '') = '' OR spec->>'image' LIKE '%@%' THEN '' ELSE '@' || (spec->>'digest') END AS image,
		            row_number() OVER (PARTITION BY service_id ORDER BY number DESC) AS newest,
		            row_number() OVER (PARTITION BY service_id, status = 'succeeded' ORDER BY number DESC) AS rank,
		            status
		     FROM deploys WHERE ` + services + `
		 ) d
		 WHERE coalesce(image, '') <> '' AND (newest = 1 OR (status = 'succeeded' AND rank <= ` + keep + `))`
}

// RecentDeployImages implements Store.
func (s *PostgresStore) RecentDeployImages(ctx context.Context, serviceIDs []string) ([]string, error) {
	if len(serviceIDs) == 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, recentImages("service_id = ANY($1)", "$2")+" ORDER BY 1", serviceIDs, KeepDeploys)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// DeployedImages implements Store.
func (s *PostgresStore) DeployedImages(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT image FROM (SELECT image FROM deployed_images ORDER BY last_deployed_at DESC, image LIMIT $1) newest ORDER BY 1`, MaxKnownImages)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// PruneDeployedImages implements Store. An image counts as deployed for as
// long as a server keeps it for a service.
func (s *PostgresStore) PruneDeployedImages(ctx context.Context, now time.Time) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx,
			`UPDATE deployed_images SET last_deployed_at = $1
			 WHERE last_deployed_at < $2 AND image IN (`+recentImages("true", "$3")+`)`,
			now, now.Add(-24*time.Hour), KeepDeploys); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "DELETE FROM deployed_images WHERE last_deployed_at < $1", now.Add(-ForgetImages))
		return err
	})
}
