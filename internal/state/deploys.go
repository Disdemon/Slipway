package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/DokForge/internal/workload"
)

// DeployStatus is where a deploy stands. See
// docs/adr/0006-health-gated-deploys-and-rollback.md.
type DeployStatus string

const (
	DeployPending    DeployStatus = "pending"
	DeploySucceeded  DeployStatus = "succeeded"
	DeployFailed     DeployStatus = "failed"
	DeploySuperseded DeployStatus = "superseded"
)

// DeploySummary is a deploy without its spec.
type DeploySummary struct {
	Number  int          `json:"number"`
	Status  DeployStatus `json:"status"`
	Message string       `json:"message,omitempty"`
	// RollbackOf is the deploy whose spec a rollback restores.
	RollbackOf int `json:"rollback_of,omitempty"`
	// Automatic marks a rollback dokd made because a deploy failed.
	Automatic bool `json:"automatic,omitempty"`
	// PreDeploy says how the pre-deploy command went, once it finished.
	PreDeploy PreDeployStatus `json:"pre_deploy_status,omitempty"`
	// Scan says whether the deploy waits for a look at its image, and what
	// that came to. Empty when it had not to wait.
	Scan ScanGate `json:"scan,omitempty"`
	// PreDeployNode and PreDeployReplica are the server and replica handed
	// the pre-deploy command, once one has been. Only a Service's latest
	// deploy says.
	PreDeployNode    string `json:"-"`
	PreDeployReplica int    `json:"-"`
	// MadeAt is when the deploy was made. Only a Service's latest deploy says.
	MadeAt time.Time `json:"-"`
}

// Deploy is one change to a service's workload spec.
type Deploy struct {
	DeploySummary
	Spec       workload.Spec `json:"spec"`
	CreatedAt  time.Time     `json:"created_at"`
	FinishedAt *time.Time    `json:"finished_at,omitempty"`
	// Changes says what the deploy changed, by name; never a value.
	Changes []string `json:"changes,omitempty"`
	// HasOutput is true when what the container of a failed deploy wrote was
	// kept.
	HasOutput bool `json:"has_output,omitempty"`
}

// DeployOutput is the end of what the container of a failed deploy wrote.
type DeployOutput struct {
	Deploy  int    `json:"deploy"`
	Message string `json:"message,omitempty"`
	Output  string `json:"output"`
}

// DeployOutcome is what FinishDeploy did.
type DeployOutcome struct {
	// Settled is false if the deploy was no longer pending.
	Settled bool
	// RolledBackTo is the deploy an automatic rollback restored, or 0.
	RolledBackTo int
	// RollbackError says why a failed deploy could not be rolled back.
	RollbackError string
	// Service and Change describe the service after a rollback.
	Service Service
	Change  Change
}

// insertDeploy records a new deploy of a service, superseding any that are
// still pending.
func insertDeploy(ctx context.Context, tx pgx.Tx, serviceID string, spec []byte, meta deployMeta, now time.Time) (DeploySummary, error) {
	// A newer deploy's command is run where an unfinished older one may
	// still be running, which makes it wait there rather than run beside it.
	var runner string
	var replica int
	if !meta.automatic {
		err := tx.QueryRow(ctx,
			`SELECT pre_deploy_node, pre_deploy_replica FROM deploys
			 WHERE service_id = $1 AND status = 'pending' AND pre_deploy = '' AND pre_deploy_node <> ''
			   AND $2::jsonb ? 'pre_deploy'
			 ORDER BY number DESC LIMIT 1`, serviceID, spec).Scan(&runner, &replica)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return DeploySummary{}, err
		}
	}
	if _, err := tx.Exec(ctx,
		`UPDATE deploys SET status = 'superseded', finished_at = $2 WHERE service_id = $1 AND status = 'pending'`,
		serviceID, now); err != nil {
		return DeploySummary{}, err
	}
	d := DeploySummary{Status: DeployPending, Message: meta.message, RollbackOf: meta.rollbackOf, Automatic: meta.automatic,
		PreDeployNode: runner, PreDeployReplica: replica}
	changes, err := json.Marshal(nonNilStrings(meta.changes))
	if err != nil {
		return d, err
	}
	a := ActorFrom(ctx)
	if meta.automatic {
		a = Actor{} // DokForge rolled it back, whoever's request found the failure
	}
	err = tx.QueryRow(ctx,
		`INSERT INTO deploys (service_id, number, spec, status, message, rollback_of, automatic, created_at, changes, actor, actor_address,
		                      pre_deploy_node, pre_deploy_replica, scan)
		 SELECT $1, coalesce(max(number), 0) + 1, $2, 'pending', $3, nullif($4, 0), $5, $6, $7, $8, $9, $10, $11,
		        `+scanGateColumn("$5")+`
		 FROM deploys WHERE service_id = $1
		 RETURNING number, scan`,
		serviceID, spec, meta.message, meta.rollbackOf, meta.automatic, now, changes, a.Name, a.Address, runner, replica).Scan(&d.Number, &d.Scan)
	return d, err
}

// ListDeploys implements Store.
func (s *PostgresStore) ListDeploys(ctx context.Context, project, env, name string, limit int) ([]Deploy, error) {
	serviceID, err := serviceID(ctx, s.pool, project, env, name)
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx,
		`SELECT `+deployCols+`
		 FROM deploys WHERE service_id = $1 ORDER BY number DESC LIMIT $2`, serviceID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanDeploy)
}

// deployCols are the columns scanDeploy reads.
const deployCols = `number, spec, status, message, coalesce(rollback_of, 0), automatic, created_at, finished_at, changes, pre_deploy, scan, output <> ''`

func scanDeploy(row pgx.CollectableRow) (Deploy, error) {
	var d Deploy
	var status, pre string
	var spec, changes []byte
	if err := row.Scan(&d.Number, &spec, &status, &d.Message, &d.RollbackOf, &d.Automatic, &d.CreatedAt, &d.FinishedAt, &changes, &pre, &d.Scan, &d.HasOutput); err != nil {
		return d, err
	}
	_ = json.Unmarshal(changes, &d.Changes)
	d.Status = DeployStatus(status)
	d.PreDeploy = PreDeployStatus(pre)
	if err := json.Unmarshal(spec, &d.Spec); err != nil {
		return d, fmt.Errorf("deploy #%d spec: %w", d.Number, err)
	}
	return d, nil
}

// deployToRestore finds the deploy a rollback goes to: number to, which must
// have succeeded, or the newest succeeded deploy before the latest one.
func deployToRestore(ctx context.Context, tx pgx.Tx, svc Service, to int) (Deploy, error) {
	sql := `SELECT ` + deployCols + `
		FROM deploys WHERE service_id = $1 `
	var rows pgx.Rows
	var err error
	if to > 0 {
		rows, err = tx.Query(ctx, sql+"AND number = $2", svc.ID, to)
	} else {
		rows, err = tx.Query(ctx, sql+"AND status = 'succeeded' AND number < $2 ORDER BY number DESC LIMIT 1", svc.ID, svc.Deploy.Number)
	}
	if err != nil {
		return Deploy{}, err
	}
	d, err := pgx.CollectExactlyOneRow(rows, scanDeploy)
	switch {
	case errors.Is(err, pgx.ErrNoRows) && to > 0:
		return d, kindError(ErrNotFound, fmt.Errorf("%s has no deploy #%d", svc.Label(), to))
	case errors.Is(err, pgx.ErrNoRows):
		return d, kindError(ErrInvalid, fmt.Errorf("%s has no earlier deploy that succeeded", svc.Label()))
	case err != nil:
		return d, err
	case d.Scan == ScanStopped:
		// Nothing was wrong with running it: whoever deploys it again has
		// accepted the holes, or it is stopped again.
		return d, nil
	case d.Status != DeploySucceeded:
		return d, kindError(ErrInvalid, fmt.Errorf("deploy #%d is %s; only a deploy that succeeded can be rolled back to", d.Number, d.Status))
	}
	return d, nil
}

// restore puts a service back to the spec of an earlier deploy, keeping its
// domains, its pin and whether its old version stops first, as a new deploy.
func (s *PostgresStore) restore(ctx context.Context, tx pgx.Tx, svc Service, target Deploy, meta deployMeta, now time.Time) (Service, Change, error) {
	spec := target.Spec
	spec.Name = svc.Name
	// How versions replace each other is the service's, not the version's:
	// going back must not have two of it run at once.
	spec.StopFirst = svc.Spec.StopFirst
	meta.force = true
	if target.Scan == ScanStopped {
		// It never ran, so this goes forward.
		meta.exactImage, meta.fromBuild = true, true
		meta.message = fmt.Sprintf("deploy #%d again, which the image scan stopped", target.Number)
	} else {
		meta.rollbackOf = target.Number
	}
	return s.putServiceTx(ctx, tx, svc.Project, svc.Environment, spec, settingsOf(svc), now, meta)
}

// Rollback implements Store.
func (s *PostgresStore) Rollback(ctx context.Context, project, env, name string, to int, now time.Time) (Service, Change, error) {
	var svc Service
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		cur, err := s.getService(ctx, tx, project, env, name, true)
		if err != nil {
			return err
		}
		target, err := deployToRestore(ctx, tx, cur, to)
		if err != nil {
			return err
		}
		// A commit still waiting for CI would undo the rollback when it
		// passed, maybe hours later.
		var ended Change
		if err := cancelBuilds(ctx, tx, cur, []string{string(BuildWaiting)}, 0,
			fmt.Sprintf("not deployed: rolled back to deploy #%d while it waited for CI", target.Number), now, &ended); err != nil {
			return err
		}
		if svc, change, err = s.restore(ctx, tx, cur, target, deployMeta{}, now); err != nil {
			return err
		}
		change.merge(ended)
		return nil
	})
	return svc, change, err
}

// PendingDeploys implements Store.
func (s *PostgresStore) PendingDeploys(ctx context.Context, nodeID string) ([]Service, error) {
	return s.listServices(ctx, s.pool,
		"s.id IN (SELECT service_id FROM placements WHERE node_id = $1) AND dl.status = 'pending'", nodeID)
}

// FinishDeploy implements Store.
func (s *PostgresStore) FinishDeploy(ctx context.Context, serviceID string, number int, status DeployStatus, message string, now time.Time) (DeployOutcome, error) {
	if status != DeploySucceeded && status != DeployFailed {
		return DeployOutcome{}, fmt.Errorf("state: a deploy cannot finish as %q", status)
	}
	var out DeployOutcome
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx,
			`UPDATE deploys SET status = $3, message = CASE WHEN $4 = '' THEN message ELSE $4 END, finished_at = $5
			 WHERE service_id = $1 AND number = $2 AND status = 'pending'`,
			serviceID, number, string(status), message, now)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		out.Settled = true
		if status != DeployFailed {
			_, err := tx.Exec(ctx, "UPDATE services SET needs_data = false WHERE id = $1 AND needs_data", serviceID)
			return err
		}

		svc, err := s.scanService(tx.QueryRow(ctx, serviceSelect+" WHERE s.id = $1 FOR UPDATE OF s", serviceID))
		if err != nil {
			return err
		}
		if svc.Deploy.Number != number {
			return nil // a newer deploy came meanwhile
		}
		if svc.Deploy.Automatic {
			// It went back to the last version that worked, which does not work
			// now. Going back to the same one again would never end.
			return nil
		}
		if svc.Spec.Once != nil {
			return nil // nothing serves, and running an old version again helps nobody
		}
		if svc.ActiveUpgrade() != nil {
			return nil // the older version goes with the older data, which the upgrade brings back
		}
		target, err := deployToRestore(ctx, tx, svc, 0)
		if errors.Is(err, ErrInvalid) {
			return nil // nothing to roll back to
		}
		if err != nil {
			return err
		}
		// A rollback that cannot be placed must not undo marking the deploy
		// failed.
		sp, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		why := fmt.Sprintf("deploy #%d failed", number)
		if svc.StoppedByScan() {
			why = fmt.Sprintf("deploy #%d was stopped by the image scan", number)
		}
		rolled, change, err := s.restore(ctx, sp, svc, target, deployMeta{automatic: true, message: why}, now)
		if err != nil {
			_ = sp.Rollback(ctx)
			if errors.Is(err, ErrInvalid) {
				out.RollbackError = err.Error()
				return nil
			}
			return err
		}
		if err := sp.Commit(ctx); err != nil {
			return err
		}
		out.RolledBackTo, out.Service, out.Change = target.Number, rolled, change
		return nil
	})
	return out, err
}

// SaveDeployOutput implements Store.
func (s *PostgresStore) SaveDeployOutput(ctx context.Context, serviceID string, number int, output string) error {
	_, err := s.pool.Exec(ctx, "UPDATE deploys SET output = $3 WHERE service_id = $1 AND number = $2", serviceID, number, forText(output))
	return err
}

// GetDeployOutput implements Store.
func (s *PostgresStore) GetDeployOutput(ctx context.Context, project, env, name string, number int) (DeployOutput, error) {
	id, err := serviceID(ctx, s.pool, project, env, name)
	if err != nil {
		return DeployOutput{}, err
	}
	out := DeployOutput{Deploy: number}
	err = s.pool.QueryRow(ctx, "SELECT message, output FROM deploys WHERE service_id = $1 AND number = $2", id, number).Scan(&out.Message, &out.Output)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, kindError(ErrNotFound, fmt.Errorf("%s has no deploy #%d", serviceLabel(project, env, name), number))
	}
	return out, err
}

// changeService locks a service, lets edit change its spec, and saves it
// with its other settings kept. When the context says so, the change is held
// for review instead.
func (s *PostgresStore) changeService(ctx context.Context, project, env, name string, now time.Time, meta deployMeta,
	edit func(cur Service, spec *workload.Spec, settings *serviceSettings) error) (Service, Change, error) {
	var svc Service
	var change Change
	err := s.placementTx(ctx, func(tx pgx.Tx) error {
		cur, err := s.getService(ctx, tx, project, env, name, true)
		if err != nil {
			return err
		}
		live, hold := cur, Holding(ctx, cur.ReviewChanges)
		if hold {
			// The change is made to what people see: the settings with the
			// changes that wait already.
			if cur, err = cur.held.on(cur); err != nil {
				return err
			}
		}
		spec := cur.Spec
		settings := settingsOf(cur)
		if err := edit(cur, &spec, &settings); err != nil {
			return err
		}
		if err := keepsFiles(cur, spec, settings); err != nil {
			return kindError(ErrInvalid, err)
		}
		if hold {
			carryDigest(cur.Spec, &spec)
			want := cur
			want.Spec, want.Secrets, want.BuildVars = spec, settings.secrets, settings.buildVars
			svc, err = s.holdService(ctx, tx, project, live, want, now)
			return err
		}
		svc, change, err = s.putServiceTx(ctx, tx, project, cur.Environment, spec, settings, now, meta)
		return err
	})
	return svc, change, err
}

// Redeploy implements Store.
func (s *PostgresStore) Redeploy(ctx context.Context, project, env, name string, now time.Time) (Service, Change, error) {
	return s.changeService(ctx, project, env, name, now, deployMeta{force: true, restart: true, message: "redeploy"},
		func(cur Service, _ *workload.Spec, _ *serviceSettings) error {
			if cur.Spec.Image == "" {
				return kindError(ErrInvalid, fmt.Errorf("%s has no image yet; build it first", cur.Label()))
			}
			return nil
		})
}

// ImageVersion is a version of a service's image to deploy.
type ImageVersion struct {
	// From is the image the service had when the version was looked up.
	From string
	// Image is the image, and Digest its version, if known.
	Image, Digest string
}

// DeployImage implements Store.
func (s *PostgresStore) DeployImage(ctx context.Context, project, env, name string, v ImageVersion, now time.Time) (Service, Change, error) {
	return s.changeService(ctx, project, env, name, now, deployMeta{force: true, message: "redeploy", exactImage: true},
		func(cur Service, spec *workload.Spec, _ *serviceSettings) error {
			if cur.Spec.Image != v.From || cur.Git != nil || cur.Database != nil {
				return kindError(ErrConflict, fmt.Errorf("the image of %s was changed meanwhile; try again", cur.Label()))
			}
			spec.Image, spec.Digest = v.Image, v.Digest
			return nil
		})
}

// SetEnv implements Store.
func (s *PostgresStore) SetEnv(ctx context.Context, project, env, name string, ch EnvChange, now time.Time) (Service, Change, error) {
	return s.changeService(ctx, project, env, name, now, deployMeta{}, func(cur Service, spec *workload.Spec, settings *serviceSettings) error {
		if ch.Env != nil {
			spec.Env = ch.Env
		}
		if len(ch.ChangeEnv) > 0 {
			spec.Env = patch(spec.Env, ch.ChangeEnv)
		}
		if len(ch.Secrets) > 0 {
			secrets := maps.Clone(settings.secrets)
			if secrets == nil {
				secrets = map[string]string{}
			}
			for k, v := range ch.Secrets {
				if v == nil {
					delete(secrets, k)
				} else {
					secrets[k] = *v
				}
			}
			settings.secrets = secrets
		}
		buildVars, err := changeBuildVars(cur, spec.Env, settings.secrets, ch)
		settings.buildVars = buildVars
		return err
	})
}

// changeBuildVars applies a change to a service's variables to which of
// them its builds get: removing a variable removes its scope, so that a new
// one of the same name starts as runtime only.
func changeBuildVars(cur Service, env, secrets map[string]string, ch EnvChange) (map[string]BuildScope, error) {
	vars := maps.Clone(cur.BuildVars)
	if vars == nil {
		vars = map[string]BuildScope{}
	}
	gone := func(k string) bool {
		_, plain := env[k]
		_, secret := secrets[k]
		return !plain && !secret
	}
	for k := range vars {
		_, wasPlain := cur.Spec.Env[k]
		_, wasSecret := cur.Secrets[k]
		if (wasPlain || wasSecret) && gone(k) {
			delete(vars, k)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(ch.Scopes)) {
		scope := ch.Scopes[k]
		if scope == ScopeRuntime {
			delete(vars, k)
			continue
		}
		switch {
		case cur.Git == nil:
			return nil, kindError(ErrInvalid, fmt.Errorf("%s is not built from git or uploaded source, so it has no build variables", cur.Label()))
		case gone(k):
			return nil, kindError(ErrInvalid, fmt.Errorf("%s has no variable %s", cur.Label(), k))
		}
		vars[k] = scope
	}
	return vars, nil
}

// GetDeploy implements Store.
func (s *PostgresStore) GetDeploy(ctx context.Context, project, env, name string, number int) (Deploy, error) {
	return s.oneDeploy(ctx, project, env, name, "number = $2", number)
}

// LastGoodDeploy implements Store.
func (s *PostgresStore) LastGoodDeploy(ctx context.Context, project, env, name string, before int) (Deploy, error) {
	return s.oneDeploy(ctx, project, env, name, "number < $2 AND status = 'succeeded' ORDER BY number DESC LIMIT 1", before)
}

func (s *PostgresStore) oneDeploy(ctx context.Context, project, env, name, where string, n int) (Deploy, error) {
	serviceID, err := serviceID(ctx, s.pool, project, env, name)
	if err != nil {
		return Deploy{}, err
	}
	rows, err := s.pool.Query(ctx,
		`SELECT `+deployCols+`
		 FROM deploys WHERE service_id = $1 AND `+where, serviceID, n)
	if err != nil {
		return Deploy{}, err
	}
	d, err := pgx.CollectExactlyOneRow(rows, scanDeploy)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, kindError(ErrNotFound, fmt.Errorf("no such deploy"))
	}
	return d, err
}
