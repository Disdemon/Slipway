package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Disdemon/DokForge/internal/workload"
)

// Ending builds that do not end: a time limit, canceling by hand, and builds
// whose builder went away. See docs/adr/0128-ending-builds.md.

// How long a build may take, unless the service says otherwise, and the
// bounds of what it may say.
const (
	DefaultBuildTimeout = time.Hour
	MinBuildTimeout     = time.Minute
	MaxBuildTimeout     = 24 * time.Hour
)

// BuildOverdue is how long after its time limit a build is given up. The
// builder ends it at the limit itself: this is for one that cannot, or whose
// agent is from before there was a limit.
const BuildOverdue = 10 * time.Minute

// BuildGiveUp is how long a build waits for a server that is offline, when no
// other builds.
const BuildGiveUp = 24 * time.Hour

// BuildTimeout is how long a build of the source may take.
func (g GitSource) BuildTimeout() time.Duration {
	if g.TimeoutSeconds == 0 {
		return DefaultBuildTimeout
	}
	return time.Duration(g.TimeoutSeconds) * time.Second
}

// KeepBuildTimeout fills in the time limit from what the service had, when g
// does not say.
func (g GitSource) KeepBuildTimeout(old *GitSource) GitSource {
	if g.TimeoutSeconds == 0 && old != nil {
		g.TimeoutSeconds = old.TimeoutSeconds
	}
	return g
}

func (g GitSource) normalizedBuildTimeout() (GitSource, error) {
	t := g.BuildTimeout()
	if t < MinBuildTimeout || t > MaxBuildTimeout {
		return g, fmt.Errorf("the time limit for a build, %s, must be between 1m and 24h", workload.ShortDuration(t))
	}
	if t == DefaultBuildTimeout {
		g.TimeoutSeconds = 0
	}
	return g, nil
}

// SetBuildTimeout implements Store.
func (s *PostgresStore) SetBuildTimeout(ctx context.Context, project, env, name string, timeout time.Duration, now time.Time) (Service, error) {
	var svc Service
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		old, err := s.getService(ctx, tx, project, env, name, true)
		if err != nil {
			return err
		}
		if old.Git == nil {
			return kindError(ErrInvalid, fmt.Errorf("%s is not built here: it runs an image", old.Label()))
		}
		g := *old.Git
		g.TimeoutSeconds = int(timeout / time.Second)
		if g, err = g.Normalized(); err != nil {
			return kindError(ErrInvalid, err)
		}
		svc = old
		if g.TimeoutSeconds == old.Git.TimeoutSeconds {
			return nil
		}
		svc.Git, svc.UpdatedAt = &g, now
		source, err := json.Marshal(g)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE services SET git = $2, updated_at = $3 WHERE id = $1", svc.ID, source, now); err != nil {
			return err
		}
		return recordConfigChange(ctx, tx, svc.ID, describeChange(old, true, svc), now)
	})
	return svc, err
}

// CancelBuild implements Store.
func (s *PostgresStore) CancelBuild(ctx context.Context, project, env, name string, number int, now time.Time) (Service, Build, Change, error) {
	var svc Service
	var b Build
	var change Change
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		if svc, err = s.getService(ctx, tx, project, env, name, true); err != nil {
			return err
		}
		var node *string
		b, node, err = lockBuild(ctx, tx, svc.ID, number)
		if errors.Is(err, pgx.ErrNoRows) {
			return kindError(ErrNotFound, fmt.Errorf("%s has no build #%d", svc.Label(), number))
		}
		if err != nil {
			return err
		}
		if !b.Status.Active() {
			return kindError(ErrConflict, fmt.Errorf("build #%d of %s is over already, so there is nothing to cancel", number, svc.Label()))
		}
		message := "canceled"
		if by := ActorFrom(ctx).Name; by != "" {
			message = "canceled by " + by
		}
		if err := endBuild(ctx, tx, svc.ID, &b, BuildCanceled, message, now); err != nil {
			return err
		}
		if svc.Build.Number == number {
			svc.Build = b.BuildSummary
		}
		if node != nil {
			change.Nodes = []string{*node}
		}
		return bumpNodes(ctx, tx, change.Nodes)
	})
	return svc, b, change, err
}

// lockBuild reads a build, and the builder that has it, for a change. The
// service is locked first, as everywhere.
func lockBuild(ctx context.Context, tx pgx.Tx, serviceID string, number int) (Build, *string, error) {
	var node *string
	if err := tx.QueryRow(ctx, "SELECT node_id FROM builds WHERE service_id = $1 AND number = $2 FOR UPDATE", serviceID, number).Scan(&node); err != nil {
		return Build{}, nil, err
	}
	b, err := scanBuild(tx.QueryRow(ctx, "SELECT "+buildCols+" FROM builds b WHERE b.service_id = $1 AND b.number = $2", serviceID, number), false)
	return b, node, err
}

func endBuild(ctx context.Context, tx pgx.Tx, serviceID string, b *Build, status BuildStatus, message string, now time.Time) error {
	b.Status, b.Message, b.FinishedAt = status, message, &now
	_, err := tx.Exec(ctx, "UPDATE builds SET status = $3, message = $4, finished_at = $5, ci_next_at = NULL WHERE service_id = $1 AND number = $2",
		serviceID, b.Number, string(status), message, now)
	return err
}

// OfflineBuilders are the servers that cannot build now.
type OfflineBuilders struct {
	// Offline are those not connected for a while, and Gone those of them
	// that builds wait for no longer.
	Offline, Gone []string
}

// SweptBuild is a build that SweepBuilds changed: one that failed, or that
// still waits.
type SweptBuild struct {
	Service Service
	Build   Build
	// MovedTo is the server that builds it now, if it is another.
	MovedTo string
	Change  Change
}

// SweepBuilds implements Store. Builds that wait go to a builder that is
// connected, those that ran longer than they may fail, and so do those that
// nothing can build any more.
func (s *PostgresStore) SweepBuilds(ctx context.Context, offline OfflineBuilders, now time.Time) ([]SweptBuild, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT service_id, number FROM builds
		 WHERE status IN ('queued', 'running') AND (node_id IS NULL
		   OR status = 'queued' AND (node_id = ANY($1) OR message <> '')
		   OR status = 'running' AND started_at < $2::timestamptz - make_interval(secs => coalesce((source->>'timeout_seconds')::int, $3)))
		 ORDER BY created_at, service_id, number`,
		append([]string{}, offline.Offline...), now.Add(-BuildOverdue), int(DefaultBuildTimeout/time.Second))
	if err != nil {
		return nil, err
	}
	type key struct {
		service string
		number  int
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (k key, err error) {
		return k, row.Scan(&k.service, &k.number)
	})
	if err != nil {
		return nil, err
	}
	var out []SweptBuild
	var errs []error
	for _, k := range found {
		swept, err := s.sweepBuild(ctx, k.service, k.number, offline, now)
		if err != nil {
			errs = append(errs, err)
		} else if swept != nil {
			out = append(out, *swept)
		}
	}
	return out, errors.Join(errs...)
}

// sweepBuild does for one build what SweepBuilds does, and returns nil if
// nothing about the build changed.
func (s *PostgresStore) sweepBuild(ctx context.Context, serviceID string, number int, offline OfflineBuilders, now time.Time) (*SweptBuild, error) {
	var out *SweptBuild
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		svc, err := s.scanService(tx.QueryRow(ctx, serviceSelect+" WHERE s.id = $1 FOR UPDATE OF s", serviceID))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // removed meanwhile
		}
		if err != nil {
			return err
		}
		b, node, err := lockBuild(ctx, tx, serviceID, number)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && b.Status != BuildQueued && b.Status != BuildRunning {
			return nil // it ended meanwhile
		}
		if err != nil {
			return err
		}
		fail := func(message string) error {
			if err := endBuild(ctx, tx, serviceID, &b, BuildFailed, message, now); err != nil {
				return err
			}
			out = &SweptBuild{Build: b}
			if node != nil {
				out.Change.Nodes = []string{*node}
			}
			return bumpNodes(ctx, tx, out.Change.Nodes)
		}
		if node != nil && b.Status == BuildRunning {
			limit := b.Source.BuildTimeout()
			if b.StartedAt == nil || now.Before(b.StartedAt.Add(limit+BuildOverdue)) {
				return nil
			}
			return fail(fmt.Sprintf("stopped after %s, the longest this build may take, without a word from its server on how it ended", workload.ShortDuration(limit)))
		}
		// An old build is not what anybody waits for: made now, it could put
		// back code from long ago.
		if node == nil && now.Sub(b.CreatedAt) >= BuildGiveUp {
			return fail("the server that was to build it was removed")
		}
		to, err := chooseBuilder(ctx, tx, svc.NodeID, offline.Offline)
		if errors.Is(err, ErrInvalid) {
			return fail("no server builds images any more; choose one on the Servers page, then build again")
		}
		if err != nil {
			return err
		}
		if node != nil && !slices.Contains(offline.Offline, *node) {
			to = *node // it is back
		}
		message := ""
		if slices.Contains(offline.Offline, to) {
			if node != nil {
				to = *node // no better: it stays
			}
			name, err := hostnameOf(ctx, tx, to)
			if err != nil {
				return err
			}
			if slices.Contains(offline.Gone, to) {
				return fail("the server that was to build it, " + name + ", has been offline for more than a day, and no other could")
			}
			message = "waiting for server " + name + ", which is offline"
		}
		if node != nil && *node == to {
			if b.Message == message {
				return nil
			}
			b.Message = message
			out = &SweptBuild{Build: b}
			_, err := tx.Exec(ctx, "UPDATE builds SET message = $3 WHERE service_id = $1 AND number = $2", serviceID, number, message)
			return err
		}
		if _, err := tx.Exec(ctx,
			`UPDATE builds SET status = 'queued', node_id = $3, message = $4, started_at = NULL, log = '', log_size = 0
			 WHERE service_id = $1 AND number = $2`, serviceID, number, to, message); err != nil {
			return err
		}
		b.Status, b.Message, b.StartedAt, b.LogSize = BuildQueued, message, nil, 0
		out = &SweptBuild{Build: b, MovedTo: to, Change: Change{Nodes: []string{to}}}
		if node != nil {
			out.Change.Nodes = append(out.Change.Nodes, *node)
		}
		return bumpNodes(ctx, tx, out.Change.Nodes)
	})
	if err != nil || out == nil {
		return nil, err
	}
	if out.Service, err = s.scanService(s.pool.QueryRow(ctx, serviceSelect+" WHERE s.id = $1", serviceID)); err != nil {
		return nil, err
	}
	return out, nil
}

// hostnameOf is what people call a server.
func hostnameOf(ctx context.Context, q querier, node string) (string, error) {
	var name string
	err := q.QueryRow(ctx, "SELECT coalesce(nullif(hostname, ''), id) FROM nodes WHERE id = $1", node).Scan(&name)
	return name, err
}
