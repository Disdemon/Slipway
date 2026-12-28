package state

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// A queued cron run waits while its service's pre-deploy command is due, so
// that it does not run the new version before, say, its migration. See
// docs/adr/0048-pre-deploy-command.md.

// AwaitsPreDeploy reports whether the service's latest deploy is still
// waiting for its pre-deploy command to end.
func (s Service) AwaitsPreDeploy() bool {
	return s.NeedsPreDeploy() && s.Deploy.Status == DeployPending && s.Deploy.PreDeploy != PreDeployFailed
}

// PreDeployDidNotSucceed reports whether the service's latest deploy was
// stopped by its pre-deploy command, or waits for a look at its image or was
// stopped by that: in each case its image may not run.
func (s Service) PreDeployDidNotSucceed() bool {
	return s.NeedsPreDeploy() && !s.AwaitsPreDeploy() || s.AwaitsScan() || s.StoppedByScan()
}

// PendingCronRun is a queued run that is next in line to start, with the
// job and service it is of.
type PendingCronRun struct {
	Service Service
	Job     CronJob
	Run     CronRun
}

// PendingCronRuns implements Store: the queued runs that may be held or let
// go: each job's first active run, if it is due or held already.
func (s *PostgresStore) PendingCronRuns(ctx context.Context, now time.Time) ([]PendingCronRun, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+cronRunCols+` FROM cron_runs r
		 WHERE r.status = 'queued' AND (r.not_before <= $1 OR r.held_at IS NOT NULL)
		   AND NOT EXISTS (SELECT 1 FROM cron_runs o
		         WHERE o.job_id = r.job_id AND o.number < r.number AND o.status IN ('queued', 'running'))
		 ORDER BY r.job_id`, now)
	if err != nil {
		return nil, err
	}
	runs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (CronRun, error) { return scanCronRun(row) })
	if err != nil {
		return nil, err
	}
	out := make([]PendingCronRun, 0, len(runs))
	for _, r := range runs {
		j, err := scanCronJob(s.pool.QueryRow(ctx, "SELECT "+cronJobCols+" FROM cron_jobs j WHERE j.id = $1", r.JobID))
		if errors.Is(err, pgx.ErrNoRows) {
			continue // deleted meanwhile
		}
		if err != nil {
			return nil, err
		}
		svc, err := s.scanService(s.pool.QueryRow(ctx, serviceSelect+" WHERE s.id = $1", j.ServiceID))
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, PendingCronRun{Service: svc, Job: j, Run: r})
	}
	return out, nil
}

func waitingNote(deploy int) string {
	return fmt.Sprintf("waiting for the pre-deploy command of deploy #%d", deploy)
}

// HoldCronRun implements Store: it records that a queued run waits for the
// pre-deploy command of a deploy. A run held since earlier keeps that time,
// so a chain of deploys cannot hold it for ever; one that was let go and has
// not started is held afresh. A run that waited as long as it may is not
// held again. It reports whether the record changed.
func (s *PostgresStore) HoldCronRun(ctx context.Context, jobID string, number, deploy int, now time.Time) (bool, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE cron_runs SET
		   held_at = CASE WHEN released_at IS NULL THEN coalesce(held_at, $4) ELSE $4 END,
		   released_at = NULL, held_deploy = $3, hold_note = $5
		 WHERE job_id = $1 AND number = $2 AND status = 'queued' AND NOT hold_expired
		   AND (held_at IS NULL OR released_at IS NOT NULL OR held_deploy <> $3)`,
		jobID, number, deploy, now, waitingNote(deploy))
	return err == nil && tag.RowsAffected() == 1, err
}

// CronWait implements Store: since when runs of a job have waited for the
// pre-deploy command of a deploy, or nil if none has, and whether one waited
// as long as it may. The limit on a wait counts from there, so that a run
// that replaces or follows a waiting one does not start it again.
func (s *PostgresStore) CronWait(ctx context.Context, jobID string, deploy int) (since *time.Time, expired bool, err error) {
	err = s.pool.QueryRow(ctx,
		`SELECT min(held_at), coalesce(bool_or(hold_expired), false) FROM cron_runs
		 WHERE job_id = $1 AND held_deploy = $2 AND held_at IS NOT NULL`, jobID, deploy).Scan(&since, &expired)
	return since, expired, err
}

// ReleaseCronRun implements Store: it lets a held run go, saying what it
// waited for and how that ended; expired says it waited as long as it may.
// The generation of the run's server goes up with it, so that a release is
// never recorded without the server being due a new state. It reports whether
// the run was held.
func (s *PostgresStore) ReleaseCronRun(ctx context.Context, jobID string, number int, expired bool, now time.Time) (Change, bool, error) {
	var released bool
	var change Change
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		ok, node, err := releaseCronHold(ctx, tx, jobID, number, expired, now)
		if err != nil || !ok {
			return err
		}
		released, change.Nodes = true, appendNode(nil, node)
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return change, released, err
}

// releaseCronHold lets a held run go and returns its service's server.
func releaseCronHold(ctx context.Context, tx pgx.Tx, jobID string, number int, expired bool, now time.Time) (bool, string, error) {
	var held time.Time
	var deploy int
	var serviceID, nodeID string
	err := tx.QueryRow(ctx,
		`SELECT r.held_at, r.held_deploy, j.service_id, coalesce(s.node_id, '')
		 FROM cron_runs r JOIN cron_jobs j ON j.id = r.job_id JOIN services s ON s.id = j.service_id
		 WHERE r.job_id = $1 AND r.number = $2 AND r.held_at IS NOT NULL AND r.released_at IS NULL
		 FOR UPDATE OF r`, jobID, number).Scan(&held, &deploy, &serviceID, &nodeID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	outcome := "which had not ended after as long as it may run, so it runs the version still serving"
	if !expired {
		var pre, status string
		err := tx.QueryRow(ctx, "SELECT pre_deploy, status FROM deploys WHERE service_id = $1 AND number = $2",
			serviceID, deploy).Scan(&pre, &status)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return false, "", err
		}
		switch {
		case PreDeployStatus(pre) == PreDeploySucceeded:
			outcome = "which succeeded"
		case PreDeployStatus(pre) == PreDeployFailed || DeployStatus(status) == DeployFailed:
			outcome = "which did not succeed, so it runs the version still serving"
		case DeployStatus(status) == DeployPending:
			// Its server started it anyway, as an old agent does.
			outcome = "which had not ended when it started"
		default:
			outcome = "which a newer deploy replaced"
		}
	}
	note := fmt.Sprintf("waited %s for the pre-deploy command of deploy #%d, %s",
		now.Sub(held).Round(time.Second), deploy, outcome)
	if expired && now.Sub(held) < time.Second {
		// The job had waited for this deploy's command before.
		note = fmt.Sprintf("did not wait again for the pre-deploy command of deploy #%d, which has had as long as it may run, "+
			"so it runs the version still serving", deploy)
	}
	// The time it has to start in counts from now.
	_, err = tx.Exec(ctx,
		`UPDATE cron_runs SET released_at = $3, hold_expired = $4, hold_note = $5, not_before = greatest(not_before, $3)
		 WHERE job_id = $1 AND number = $2`, jobID, number, now, expired, note)
	return err == nil, nodeID, err
}
