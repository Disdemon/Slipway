package state

import (
	"context"
	"fmt"
	"time"
)

// What is kept of the past: see docs/adr/0130-alerts-that-arrive.md.

const (
	// HistoryRetention is how long logs of builds and pre-deploy commands are
	// kept, and everything else PruneHistory removes at the least.
	HistoryRetention = 90 * 24 * time.Hour
	// KeepHistory is how many finished builds, deploys, diagnoses and plans
	// each service keeps, however old.
	KeepHistory = 100
	// keepGoodDeploys is how many deploys that succeeded stay to go back to:
	// as many as a registry keeps images of.
	keepGoodDeploys = 10

	// pruneBatch rows go at a time, and pruneBatches batches of each table in
	// one pass, so that nothing else waits long.
	pruneBatch   = 200
	pruneBatches = 20
)

// logRemoved takes a removed log's place, so that everything that shows logs
// says why there is none.
const logRemoved = "This log was removed after 90 days."

// historyRules remove what is old. Each takes the time from before which
// things may go, $1, and how many rows at most, $2. Deploys go before builds
// and plans before diagnoses, as the first keep the second.
var historyRules = []struct{ table, sql string }{
	{"build logs", `UPDATE builds b SET log = '` + logRemoved + `', log_size = ` + fmt.Sprint(len(logRemoved)) + `
		FROM (SELECT service_id, number FROM builds
			WHERE finished_at < $1 AND log_size > 0 AND log <> '` + logRemoved + `' LIMIT $2) old
		WHERE b.service_id = old.service_id AND b.number = old.number`},
	{"pre-deploy logs", `UPDATE deploys d SET pre_deploy_output = '` + logRemoved + `'
		FROM (SELECT service_id, number FROM deploys
			WHERE finished_at < $1 AND pre_deploy_output NOT IN ('', '` + logRemoved + `') LIMIT $2) old
		WHERE d.service_id = old.service_id AND d.number = old.number`},
	// A deploy stays that is pending, one of the last that succeeded, what a
	// rollback went back to, of a build that stays, or whose image was looked at.
	{"deploys", fmt.Sprintf(`DELETE FROM deploys d USING (
		SELECT o.service_id, o.number FROM services s
		CROSS JOIN LATERAL (SELECT number FROM deploys WHERE service_id = s.id AND status <> 'pending'
			ORDER BY number DESC OFFSET %[1]d LIMIT 1) c
		JOIN deploys o ON o.service_id = s.id AND o.number <= c.number
		WHERE o.status <> 'pending' AND coalesce(o.finished_at, o.created_at) < $1
		  AND NOT (o.status = 'succeeded' AND o.number IN (SELECT number FROM deploys
			WHERE service_id = s.id AND status = 'succeeded' ORDER BY number DESC LIMIT %[2]d))
		  AND NOT EXISTS (SELECT 1 FROM deploys r WHERE r.service_id = s.id AND r.rollback_of = o.number)
		  AND NOT EXISTS (SELECT 1 FROM image_scans i WHERE i.service_id = s.id AND i.deploy = o.number)
		  AND NOT EXISTS (SELECT 1 FROM (SELECT deploy FROM builds WHERE service_id = s.id ORDER BY number DESC LIMIT %[1]d) b
			WHERE b.deploy = o.number)
		LIMIT $2) old
		WHERE d.service_id = old.service_id AND d.number = old.number`, KeepHistory, keepGoodDeploys)},
	// A build stays that is not finished, whose deploy stays, or whose image
	// any service runs or could go back to: a preview can run another
	// environment's, and where it was built and what of is known from here.
	{"builds", fmt.Sprintf(`DELETE FROM builds b USING (
		SELECT o.service_id, o.number FROM services s
		CROSS JOIN LATERAL (SELECT number FROM builds WHERE service_id = s.id AND status NOT IN ('waiting', 'queued', 'running')
			ORDER BY number DESC OFFSET %d LIMIT 1) c
		JOIN builds o ON o.service_id = s.id AND o.number <= c.number
		WHERE o.status NOT IN ('waiting', 'queued', 'running') AND coalesce(o.finished_at, o.created_at) < $1
		  AND NOT EXISTS (SELECT 1 FROM deploys d WHERE d.service_id = s.id AND d.number = o.deploy)
		  AND NOT EXISTS (SELECT 1 FROM services x WHERE x.spec->>'image' = o.image)
		  AND NOT EXISTS (SELECT 1 FROM deploys d WHERE d.spec->>'image' = o.image)
		LIMIT $2) old
		WHERE b.service_id = old.service_id AND b.number = old.number`, KeepHistory)},
	{"plans", fmt.Sprintf(`DELETE FROM ai_plans WHERE id IN (
		SELECT id FROM (SELECT id, coalesce(finished_at, created_at) AS at,
			row_number() OVER (PARTITION BY environment_id, service ORDER BY id DESC) AS n
			FROM ai_plans WHERE status NOT IN ('writing', 'proposed', 'blocked', 'running', 'undoing')) p
		WHERE n > %d AND at < $1 LIMIT $2)`, KeepHistory)},
	{"diagnoses", fmt.Sprintf(`DELETE FROM diagnoses g USING (
		SELECT o.service_id, o.number FROM services s
		CROSS JOIN LATERAL (SELECT number FROM diagnoses WHERE service_id = s.id AND status <> 'running'
			ORDER BY number DESC OFFSET %d LIMIT 1) c
		JOIN diagnoses o ON o.service_id = s.id AND o.number <= c.number
		WHERE o.status <> 'running' AND coalesce(o.finished_at, o.created_at) < $1
		  AND NOT EXISTS (SELECT 1 FROM ai_plans p WHERE p.environment_id = s.environment_id AND p.service = s.name AND p.diagnosis_number = o.number)
		LIMIT $2) old
		WHERE g.service_id = old.service_id AND g.number = old.number`, KeepHistory)},
	// Where an image of a deleted service was built, once nothing runs it.
	{"images of deleted services", `DELETE FROM orphaned_images WHERE image IN (
		SELECT image FROM orphaned_images o WHERE $1::timestamptz IS NOT NULL
		  AND NOT EXISTS (SELECT 1 FROM services s WHERE s.spec->>'image' = o.image)
		  AND NOT EXISTS (SELECT 1 FROM deploys d WHERE d.spec->>'image' = o.image)
		LIMIT $2)`},
}

// PruneHistory implements Store.
func (s *PostgresStore) PruneHistory(ctx context.Context, now time.Time) (map[string]int64, error) {
	gone := map[string]int64{}
	for _, r := range historyRules {
		for range pruneBatches {
			tag, err := s.pool.Exec(ctx, r.sql, now.Add(-HistoryRetention), pruneBatch)
			if err != nil {
				return gone, fmt.Errorf("%s: %w", r.table, err)
			}
			if tag.RowsAffected() > 0 {
				gone[r.table] += tag.RowsAffected()
			}
			if tag.RowsAffected() < pruneBatch {
				break
			}
		}
	}
	return gone, nil
}
